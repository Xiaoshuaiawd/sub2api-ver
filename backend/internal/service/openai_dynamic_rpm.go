package service

import (
	"math"
	"sync"
	"time"
)

// openai_dynamic_rpm.go — 429 自适应 RPM：乘法降级 + 加法恢复（AIMD）。
//
// 只处理明确的 RPM 限流（非配额耗尽）：
//   - 收到 RPM 429：DynamicRPM × 0.5，不低于 1
//   - 每 5 分钟观察期内无新限流且有成功样本：DynamicRPM += max(1, ConfiguredRPM × 0.1)
//   - 多实例并发 429：同一拥塞窗口内第一次到达才触发降级，其余合并
//
// 如果账号没有配置 RPM 上限，本模块不介入。

const (
	openAIDynamicRPMRecoveryWindow = 5 * time.Minute
	openAIDynamicRPMRecoveryStep   = 0.1 // 初始 RPM 的 10%
	openAIDynamicRPMDecayFactor    = 0.5
	openAIDynamicRPMMin            = 1
)

type openAIDynamicRPMEntry struct {
	mu             sync.Mutex
	configuredRPM  int
	dynamicRPM     int
	windowStart    time.Time
	windowLimited  bool   // 当前恢复窗口已触发过降级
	successInWindow bool
}

type openAIDynamicRPMStore struct {
	entries sync.Map // key: int64(accountID) → *openAIDynamicRPMEntry
}

func newOpenAIDynamicRPMStore() *openAIDynamicRPMStore {
	return &openAIDynamicRPMStore{}
}

func (s *openAIDynamicRPMStore) ensureEntry(accountID int64, configuredRPM int) *openAIDynamicRPMEntry {
	v, loaded := s.entries.Load(accountID)
	if loaded {
		e := v.(*openAIDynamicRPMEntry)
		e.mu.Lock()
		if configuredRPM > 0 && e.configuredRPM != configuredRPM {
			e.configuredRPM = configuredRPM
			if e.dynamicRPM > configuredRPM {
				e.dynamicRPM = configuredRPM
			}
		}
		e.mu.Unlock()
		return e
	}
	e := &openAIDynamicRPMEntry{
		configuredRPM: configuredRPM,
		dynamicRPM:    configuredRPM,
		windowStart:   time.Now(),
	}
	actual, _ := s.entries.LoadOrStore(accountID, e)
	return actual.(*openAIDynamicRPMEntry)
}

// Record429 记录一次明确的 RPM 限流事件。configuredRPM <= 0 时跳过。
// 返回降级后的 DynamicRPM。
func (s *openAIDynamicRPMStore) Record429(accountID int64, configuredRPM int) int {
	if configuredRPM <= 0 {
		return 0
	}
	e := s.ensureEntry(accountID, configuredRPM)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()

	// 新窗口
	if now.Sub(e.windowStart) >= openAIDynamicRPMRecoveryWindow {
		e.windowStart = now
		e.windowLimited = false
		e.successInWindow = false
	}

	// 同一窗口内只降级一次，防止并发多个 429 重复乘法降级
	if !e.windowLimited {
		e.windowLimited = true
		e.dynamicRPM = int(math.Max(float64(openAIDynamicRPMMin),
			math.Floor(float64(e.dynamicRPM)*openAIDynamicRPMDecayFactor)))
	}
	return e.dynamicRPM
}

// RecordSuccess 记录成功请求，推进恢复。
func (s *openAIDynamicRPMStore) RecordSuccess(accountID int64, configuredRPM int) {
	if configuredRPM <= 0 {
		return
	}
	v, ok := s.entries.Load(accountID)
	if !ok {
		return
	}
	e := v.(*openAIDynamicRPMEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()

	if e.dynamicRPM >= e.configuredRPM {
		return
	}

	// 窗口滑动
	if now.Sub(e.windowStart) >= openAIDynamicRPMRecoveryWindow {
		e.windowStart = now
		e.windowLimited = false
		e.successInWindow = false
	}
	e.successInWindow = true

	// 窗口结束后才恢复（此处在每次成功时检查）
	if !e.windowLimited && e.successInWindow {
		step := int(math.Max(1, math.Floor(float64(e.configuredRPM)*openAIDynamicRPMRecoveryStep)))
		e.dynamicRPM = int(math.Min(float64(e.configuredRPM), float64(e.dynamicRPM+step)))
	}
}

// DynamicRPM 返回当前允许的最大 RPM（0 表示无记录，调用方使用 configured）。
func (s *openAIDynamicRPMStore) DynamicRPM(accountID int64) int {
	v, ok := s.entries.Load(accountID)
	if !ok {
		return 0
	}
	e := v.(*openAIDynamicRPMEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dynamicRPM
}

// RPMUtilization 返回当前 DynamicRPM 相对 configuredRPM 的使用率（0～1，越高越受限）。
// 用于评分调度器的 RPMScore 维度。
func (s *openAIDynamicRPMStore) RPMUtilization(accountID int64, configuredRPM int) float64 {
	if configuredRPM <= 0 {
		return 0
	}
	dynamic := s.DynamicRPM(accountID)
	if dynamic <= 0 {
		return 0
	}
	// utilization = 1 - dynamic/configured：dynamic 越低表示越受限，utilization 越高
	return 1.0 - math.Min(1.0, float64(dynamic)/float64(configuredRPM))
}
