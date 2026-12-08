package service

import (
	"sync"
	"time"
)

// 软隔离系统：账号持续首字过慢时停止接收新会话，已有会话和正在执行的请求不受影响。
// 状态机：Healthy → SoftIsolated → HalfOpen → Recovering → Healthy
// 隔离阶梯：3/5/10/20/30 分钟，连续 30 分钟健康后清零计数。
// 恢复流量系数：HalfOpen=10%，Recovering 阶段 1-3 对应 10%/30%/60%，阶段 4+=100%。

const (
	openAIIsolationSevereTTFTMsDefault      = 30000 // 单次超过此值立即隔离
	openAIIsolationSlidingTTFTMsDefault     = 15000 // 滑窗慢请求阈值
	openAIIsolationSlidingWindowDefault     = 3     // 滑窗大小
	openAIIsolationSlidingCountDefault      = 2     // 窗口内超过阈值次数触发
	openAIIsolationRecoveryMinSecsDefault   = 60    // 每个恢复阶段最少观察秒数
	openAIIsolationRecoverySamplesDefault   = 3     // 每个恢复阶段所需健康样本数
	openAIIsolationHealthyWindowSecs        = 1800  // 连续健康多久后清零隔离计数
)

var openAIIsolationTierDurations = []time.Duration{
	3 * time.Minute,
	5 * time.Minute,
	10 * time.Minute,
	20 * time.Minute,
	30 * time.Minute,
}

var openAIRecoveryStageWeights = []float64{0.1, 0.3, 0.6}

type openAIIsolationStatus uint8

const (
	openAIIsolationHealthy      openAIIsolationStatus = iota
	openAIIsolationSoftIsolated                       // 新会话禁止进入
	openAIIsolationHalfOpen                           // 单并发试探
	openAIIsolationRecovering                         // 分阶段恢复
)

type openAIIsolationState struct {
	mu sync.Mutex

	status        openAIIsolationStatus
	isolationCount int // 累计隔离次数，用于阶梯计算
	isolatedAt    time.Time
	halfOpenAt    time.Time

	// 恢复阶段 (1-based，>=len(openAIRecoveryStageWeights)+1 时为满载)
	recoveryStage        int
	recoveryStageSince   time.Time
	recoveryStageSamples int // 当前阶段已累计的健康样本数

	// 滑窗：记录最近 N 次请求的 TTFT 超阈值情况
	slidingWindow []bool // true=慢
	slidingIdx    int

	// 连续健康计时，用于清零 isolationCount
	healthySince time.Time
}

// openAISoftIsolationStore 进程级存储，账号 ID → 隔离状态。
type openAISoftIsolationStore struct {
	mu             sync.RWMutex
	states         map[int64]*openAIIsolationState
	isolatedCount  int // 当前处于 SoftIsolated 状态的账号数
}

func newOpenAISoftIsolationStore() *openAISoftIsolationStore {
	return &openAISoftIsolationStore{states: make(map[int64]*openAIIsolationState)}
}

func (s *openAISoftIsolationStore) get(accountID int64) *openAIIsolationState {
	s.mu.RLock()
	st := s.states[accountID]
	s.mu.RUnlock()
	if st != nil {
		return st
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st = s.states[accountID]; st != nil {
		return st
	}
	st = &openAIIsolationState{}
	s.states[accountID] = st
	return st
}

// OpenAISoftIsolationConfig 软隔离配置参数。
type OpenAISoftIsolationConfig struct {
	Enabled bool
	// 单次首字超过此值（毫秒）立即隔离
	SevereTTFTMs int
	// 滑窗慢请求阈值（毫秒）
	SlidingTTFTMs int
	// 滑窗大小
	SlidingWindow int
	// 窗口内超过阈值次数触发隔离
	SlidingCount int
	// 每个恢复阶段最少观察秒数
	RecoveryMinSecs int
	// 每个恢复阶段所需健康样本数
	RecoverySamples int
	// OutlierMultiplier > 0 时，只有账号 TTFT > 池中位数 × 倍数 才触发；0=不启用
	OutlierMultiplier float64
	// MaxIsolationRatio: 池中最多同时隔离的账号比例（0=不限制）
	MaxIsolationRatio float64
}

func defaultOpenAISoftIsolationConfig() OpenAISoftIsolationConfig {
	return OpenAISoftIsolationConfig{
		Enabled:         false,
		SevereTTFTMs:    openAIIsolationSevereTTFTMsDefault,
		SlidingTTFTMs:   openAIIsolationSlidingTTFTMsDefault,
		SlidingWindow:   openAIIsolationSlidingWindowDefault,
		SlidingCount:    openAIIsolationSlidingCountDefault,
		RecoveryMinSecs: openAIIsolationRecoveryMinSecsDefault,
		RecoverySamples: openAIIsolationRecoverySamplesDefault,
	}
}

func isolationTierDuration(count int) time.Duration {
	if count <= 0 {
		count = 1
	}
	idx := count - 1
	if idx >= len(openAIIsolationTierDurations) {
		idx = len(openAIIsolationTierDurations) - 1
	}
	return openAIIsolationTierDurations[idx]
}

// NewSessionWeight 新会话调度权重系数（0 = 禁止，0<w<1 = 恢复中，1 = 正常）。
// 用于评分调度器乘进分数，也用于传统路径判断是否跳过此账号。
func (s *openAISoftIsolationStore) NewSessionWeight(accountID int64, cfg OpenAISoftIsolationConfig) float64 {
	if !cfg.Enabled {
		return 1.0
	}
	st := s.get(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now()
	switch st.status {
	case openAIIsolationSoftIsolated:
		dur := isolationTierDuration(st.isolationCount)
		if now.Before(st.isolatedAt.Add(dur)) {
			return 0
		}
		// 隔离到期 → HalfOpen
		st.status = openAIIsolationHalfOpen
		st.halfOpenAt = now
		st.recoveryStage = 0
		st.recoveryStageSince = now
		st.recoveryStageSamples = 0
		s.mu.Lock()
		if s.isolatedCount > 0 {
			s.isolatedCount--
		}
		s.mu.Unlock()
		return openAIRecoveryStageWeights[0]
	case openAIIsolationHalfOpen:
		return openAIRecoveryStageWeights[0]
	case openAIIsolationRecovering:
		idx := st.recoveryStage - 1
		if idx >= len(openAIRecoveryStageWeights) {
			return 1.0
		}
		return openAIRecoveryStageWeights[idx]
	default:
		return 1.0
	}
}

// IsNewSessionBlocked 新会话是否完全禁止（weight==0）。传统路径使用。
func (s *openAISoftIsolationStore) IsNewSessionBlocked(accountID int64, cfg OpenAISoftIsolationConfig) bool {
	return s.NewSessionWeight(accountID, cfg) == 0
}

// RecordResult 上报一次请求结果，驱动状态机转换。
// ttftMs < 0 表示无首字数据。poolMedianTTFTMs <= 0 表示无池中位数（跳过离群保护）。
func (s *openAISoftIsolationStore) RecordResult(accountID int64, success bool, ttftMs int, cfg OpenAISoftIsolationConfig, poolMedianTTFTMs float64, poolSize int) {
	if !cfg.Enabled || accountID <= 0 {
		return
	}
	st := s.get(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now()

	// 失败不用于隔离判断，但要重置健康计时。
	if !success {
		st.healthySince = time.Time{}
		return
	}

	isSlow := ttftMs > 0 && ttftMs > cfg.SlidingTTFTMs
	isSevere := ttftMs > 0 && ttftMs > cfg.SevereTTFTMs

	// 离群保护：只有账号 TTFT 超过池中位数一定倍数时才视为慢/严重慢。
	if cfg.OutlierMultiplier > 0 && poolMedianTTFTMs > 0 {
		threshold := poolMedianTTFTMs * cfg.OutlierMultiplier
		isSlow = isSlow && float64(ttftMs) > threshold
		isSevere = isSevere && float64(ttftMs) > threshold
	}

	// 最大隔离比例检查：如果已达上限，不再新增隔离。
	if cfg.MaxIsolationRatio > 0 && poolSize > 0 && st.status == openAIIsolationHealthy {
		s.mu.RLock()
		isolated := s.isolatedCount
		s.mu.RUnlock()
		maxIsolated := int(float64(poolSize)*cfg.MaxIsolationRatio + 0.5)
		if isolated >= maxIsolated && (isSevere || isSlow) {
			// 仍然推进滑窗但不触发
			s.advanceSlidingWindow(st, isSlow || isSevere, cfg)
			return
		}
	}

	switch st.status {
	case openAIIsolationHealthy:
		if isSevere {
			s.triggerIsolation(st, now)
			return
		}
		if isSlow {
			s.advanceSlidingWindow(st, true, cfg)
			if s.slidingCountExceeded(st, cfg) {
				s.triggerIsolation(st, now)
				return
			}
			st.healthySince = time.Time{}
			return
		}
		s.advanceSlidingWindow(st, false, cfg)
		s.recordHealthySample(st, now, 0, cfg)

	case openAIIsolationHalfOpen:
		if isSevere || isSlow {
			// 恢复阶段失败 → 下一阶梯隔离
			st.isolationCount++
			st.status = openAIIsolationSoftIsolated
			st.isolatedAt = now
			st.healthySince = time.Time{}
			return
		}
		st.recoveryStageSamples++
		minDur := time.Duration(cfg.RecoveryMinSecs) * time.Second
		if st.recoveryStageSamples >= cfg.RecoverySamples && now.Sub(st.halfOpenAt) >= minDur {
			st.status = openAIIsolationRecovering
			st.recoveryStage = 1
			st.recoveryStageSince = now
			st.recoveryStageSamples = 0
		}

	case openAIIsolationRecovering:
		if isSevere || isSlow {
			st.isolationCount++
			st.status = openAIIsolationSoftIsolated
			st.isolatedAt = now
			st.healthySince = time.Time{}
			return
		}
		s.recordHealthySample(st, now, st.recoveryStage, cfg)
	}
}

func (s *openAISoftIsolationStore) triggerIsolation(st *openAIIsolationState, now time.Time) {
	wasHealthy := st.status == openAIIsolationHealthy
	st.isolationCount++
	st.status = openAIIsolationSoftIsolated
	st.isolatedAt = now
	st.healthySince = time.Time{}
	for i := range st.slidingWindow {
		st.slidingWindow[i] = false
	}
	if wasHealthy {
		s.mu.Lock()
		s.isolatedCount++
		s.mu.Unlock()
	}
}

func (s *openAISoftIsolationStore) advanceSlidingWindow(st *openAIIsolationState, slow bool, cfg OpenAISoftIsolationConfig) {
	if cfg.SlidingWindow <= 0 {
		return
	}
	if len(st.slidingWindow) != cfg.SlidingWindow {
		st.slidingWindow = make([]bool, cfg.SlidingWindow)
		st.slidingIdx = 0
	}
	st.slidingWindow[st.slidingIdx%cfg.SlidingWindow] = slow
	st.slidingIdx++
}

func (s *openAISoftIsolationStore) slidingCountExceeded(st *openAIIsolationState, cfg OpenAISoftIsolationConfig) bool {
	if cfg.SlidingWindow <= 0 || cfg.SlidingCount <= 0 {
		return false
	}
	if len(st.slidingWindow) < cfg.SlidingWindow {
		return false
	}
	count := 0
	for _, slow := range st.slidingWindow {
		if slow {
			count++
		}
	}
	return count >= cfg.SlidingCount
}

func (s *openAISoftIsolationStore) recordHealthySample(st *openAIIsolationState, now time.Time, stage int, cfg OpenAISoftIsolationConfig) {
	if st.healthySince.IsZero() {
		st.healthySince = now
	}
	// 连续健康超过阈值后清零隔离计数
	if now.Sub(st.healthySince) >= time.Duration(openAIIsolationHealthyWindowSecs)*time.Second {
		st.isolationCount = 0
	}
	if stage <= 0 {
		return
	}
	// 恢复阶段推进
	st.recoveryStageSamples++
	minDur := time.Duration(cfg.RecoveryMinSecs) * time.Second
	if st.recoveryStageSamples >= cfg.RecoverySamples && now.Sub(st.recoveryStageSince) >= minDur {
		st.recoveryStage++
		st.recoveryStageSince = now
		st.recoveryStageSamples = 0
		if st.recoveryStage > len(openAIRecoveryStageWeights) {
			// 完全恢复
			st.status = openAIIsolationHealthy
			st.recoveryStage = 0
		}
	}
}
