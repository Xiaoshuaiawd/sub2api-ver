package service

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// OverloadGrade 账号过载质量等级（越高代表越差，调度越靠后）。
type OverloadGrade int

const (
	OverloadGradeA OverloadGrade = 0 // 0 次 529 ——健康
	OverloadGradeB OverloadGrade = 1 // 1-2 次
	OverloadGradeC OverloadGrade = 2 // 3-5 次
	OverloadGradeD OverloadGrade = 3 // 6+ 次

	// overloadCountWindow 过载计数滑动窗口：超过该时长自动重置。
	overloadCountWindow = 7 * 24 * time.Hour

	// overloadBaseCooldown 基础冷却时长（Grade A 兜底，Grade B+ 以此为基数翻倍）。
	overloadBaseCooldown = 10 * time.Minute
)

// OverloadGradeLabel 返回等级的可读字符串，供日志/运维展示。
func OverloadGradeLabel(g OverloadGrade) string {
	switch g {
	case OverloadGradeA:
		return "A"
	case OverloadGradeB:
		return "B"
	case OverloadGradeC:
		return "C"
	case OverloadGradeD:
		return "D"
	default:
		return "A"
	}
}

// overloadGradeFromCount 根据 529 累计次数计算等级。
func overloadGradeFromCount(count int) OverloadGrade {
	switch {
	case count <= 0:
		return OverloadGradeA
	case count <= 2:
		return OverloadGradeB
	case count <= 5:
		return OverloadGradeC
	default:
		return OverloadGradeD
	}
}

// overloadCooldownForGrade 根据等级计算冷却时长（指数递增）。
// A: 10m (基础), B: 20m, C: 40m, D: 80m
func overloadCooldownForGrade(g OverloadGrade, base time.Duration) time.Duration {
	if base <= 0 {
		base = overloadBaseCooldown
	}
	shift := int(g)
	if shift < 0 {
		shift = 0
	}
	return base * time.Duration(1<<shift)
}

// AccountOverloadInfo 存储在 account.extra["overload_quality"] 中的结构。
type AccountOverloadInfo struct {
	Count       int   `json:"count"`
	WindowStart int64 `json:"window_start"` // Unix 秒
}

// overloadInfoFromExtra 从 account.Extra 读取过载质量信息，
// 超过窗口期则视为重置。
func overloadInfoFromExtra(extra map[string]any) AccountOverloadInfo {
	if extra == nil {
		return AccountOverloadInfo{}
	}
	raw, ok := extra["overload_quality"]
	if !ok {
		return AccountOverloadInfo{}
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return AccountOverloadInfo{}
	}
	var info AccountOverloadInfo
	if v, ok := m["count"].(float64); ok {
		info.Count = int(v)
	}
	if v, ok := m["window_start"].(float64); ok {
		info.WindowStart = int64(v)
	}
	// 窗口过期重置
	if info.WindowStart > 0 {
		windowStart := time.Unix(info.WindowStart, 0)
		if time.Since(windowStart) > overloadCountWindow {
			return AccountOverloadInfo{}
		}
	}
	return info
}

// liveOverloadGrades 进程内实时等级覆盖层。
// recordAccountOverload 写 DB 的同时写这里；AccountOverloadGrade 优先读取，
// 覆盖 Redis 快照异步重建前的窗口期（failover 重试必然同进程）。
// 快照重建后 extra 里带最新计数，与内存值自然对齐；条目带过期时间，
// 避免进程长期运行后内存漂移。
var liveOverloadGrades struct {
	sync.RWMutex
	entries map[int64]liveOverloadEntry
}

type liveOverloadEntry struct {
	grade     OverloadGrade
	expiresAt time.Time
}

const liveOverloadTTL = 10 * time.Minute

// AccountOverloadGrade 返回账号当前的过载质量等级。
func AccountOverloadGrade(account *Account) OverloadGrade {
	if account == nil {
		return OverloadGradeA
	}
	// 进程内实时覆盖优先：刚发生过载的账号在快照重建前就能被正确降级。
	liveOverloadGrades.RLock()
	entry, ok := liveOverloadGrades.entries[account.ID]
	liveOverloadGrades.RUnlock()
	if ok {
		if time.Now().Before(entry.expiresAt) {
			return entry.grade
		}
		liveOverloadGrades.Lock()
		delete(liveOverloadGrades.entries, account.ID)
		liveOverloadGrades.Unlock()
	}
	info := overloadInfoFromExtra(account.Extra)
	return overloadGradeFromCount(info.Count)
}

// recordAccountOverload 读取账号 extra 中的过载记录，递增次数，
// 返回新次数和等级，并持久化到数据库。
func recordAccountOverload(ctx context.Context, repo AccountRepository, account *Account) (count int, grade OverloadGrade) {
	info := overloadInfoFromExtra(account.Extra)

	now := time.Now()
	if info.WindowStart == 0 {
		info.WindowStart = now.Unix()
	}
	info.Count++

	grade = overloadGradeFromCount(info.Count)

	// 写进程内实时覆盖，让同进程的 failover 重试立即看到降级。
	liveOverloadGrades.Lock()
	if liveOverloadGrades.entries == nil {
		liveOverloadGrades.entries = make(map[int64]liveOverloadEntry)
	}
	liveOverloadGrades.entries[account.ID] = liveOverloadEntry{
		grade:     grade,
		expiresAt: time.Now().Add(liveOverloadTTL),
	}
	liveOverloadGrades.Unlock()

	updates := map[string]any{
		"overload_quality": map[string]any{
			"count":        info.Count,
			"window_start": info.WindowStart,
		},
	}
	if err := repo.UpdateExtra(ctx, account.ID, updates); err != nil {
		slog.Warn("overload_quality_persist_failed",
			"account_id", account.ID,
			"count", info.Count,
			"error", err,
		)
	} else {
		// 乐观更新内存副本，避免下一次请求前需重新加载账号。
		if account.Extra == nil {
			account.Extra = make(map[string]any)
		}
		account.Extra["overload_quality"] = updates["overload_quality"]
	}

	slog.Info("account_overload_quality_updated",
		"account_id", account.ID,
		"overload_count", info.Count,
		"grade", OverloadGradeLabel(grade),
	)
	return info.Count, grade
}
