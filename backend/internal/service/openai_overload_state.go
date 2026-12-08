package service

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// openai_overload_state.go — Overloaded 退避重试与健康系数。
//
// 账号收到 Overloaded 错误时：
//   - 健康系数降低（首次 0.9，连续两次 0.5）
//   - 新会话冷却（首次 60s，5 分钟内多次 180s）
//   - 允许原账号退避一次重试（500ms ± jitter），前提是请求可重放且尚无语义输出
//
// 健康系数乘进评分调度器的候选分数，让过载账号在 Top-K 排名靠后。

const (
	openAIOverloadCooldownFirst    = 60 * time.Second
	openAIOverloadCooldownRepeated = 180 * time.Second
	openAIOverloadWindow           = 5 * time.Minute
	openAIOverloadMaxInWindow      = 2
	openAIOverloadHealthFirst      = 0.9
	openAIOverloadHealthRepeated   = 0.5
	openAIOverloadRetryDelayMs     = 500
	openAIOverloadRetryJitterMs    = 500
)

type openAIOverloadEntry struct {
	mu              sync.Mutex
	windowStart     time.Time
	countInWindow   int
	healthFactor    float64
	coolUntil       time.Time
}

type openAIOverloadStore struct {
	entries sync.Map // key: int64(accountID) → *openAIOverloadEntry
}

func newOpenAIOverloadStore() *openAIOverloadStore {
	return &openAIOverloadStore{}
}

func (s *openAIOverloadStore) entry(accountID int64) *openAIOverloadEntry {
	v, _ := s.entries.LoadOrStore(accountID, &openAIOverloadEntry{healthFactor: 1.0})
	return v.(*openAIOverloadEntry)
}

// RecordOverload 记录一次过载事件，返回应退避等待的毫秒数（0 表示不重试同账号）。
// safeToRetry 表示请求未产生任何语义输出，可以重放。
func (s *openAIOverloadStore) RecordOverload(accountID int64, safeToRetry bool) (retryDelayMs int, cool time.Duration) {
	e := s.entry(accountID)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()

	// 窗口滑动
	if now.Sub(e.windowStart) >= openAIOverloadWindow {
		e.windowStart = now
		e.countInWindow = 0
	}
	e.countInWindow++

	repeated := e.countInWindow >= openAIOverloadMaxInWindow
	if repeated {
		e.healthFactor = openAIOverloadHealthRepeated
		cool = openAIOverloadCooldownRepeated
	} else {
		e.healthFactor = openAIOverloadHealthFirst
		cool = openAIOverloadCooldownFirst
	}
	e.coolUntil = now.Add(cool)

	if safeToRetry && !repeated {
		retryDelayMs = openAIOverloadRetryDelayMs
	}
	return retryDelayMs, cool
}

// RecordSuccess 记录成功，逐步恢复健康系数。
func (s *openAIOverloadStore) RecordSuccess(accountID int64) {
	e := s.entry(accountID)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.healthFactor >= 1.0 {
		return
	}
	// 每次成功恢复 10%，最高 1.0
	e.healthFactor = math.Min(1.0, e.healthFactor+0.1)
}

// HealthFactor 返回账号的过载健康系数（0～1）。
func (s *openAIOverloadStore) HealthFactor(accountID int64) float64 {
	v, ok := s.entries.Load(accountID)
	if !ok {
		return 1.0
	}
	e := v.(*openAIOverloadEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.healthFactor
}

// IsCooling 返回账号是否处于过载冷却期。
func (s *openAIOverloadStore) IsCooling(accountID int64) bool {
	v, ok := s.entries.Load(accountID)
	if !ok {
		return false
	}
	e := v.(*openAIOverloadEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	return time.Now().Before(e.coolUntil)
}

// openAIOverloadRetryJitter 在基础延迟上加随机抖动（使用进程级计数器代替 rand 以免竞争）。
var overloadJitterCounter atomic.Uint64

func openAIOverloadRetryJitter() time.Duration {
	n := overloadJitterCounter.Add(1)
	jitter := int(n%uint64(openAIOverloadRetryJitterMs+1))
	return time.Duration(openAIOverloadRetryDelayMs+jitter) * time.Millisecond
}
