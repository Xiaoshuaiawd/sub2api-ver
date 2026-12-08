package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testIsolationCfg() OpenAISoftIsolationConfig {
	return OpenAISoftIsolationConfig{
		Enabled:         true,
		SevereTTFTMs:    30000,
		SlidingTTFTMs:   15000,
		SlidingWindow:   3,
		SlidingCount:    2,
		RecoveryMinSecs: 0, // 测试时不等待时间
		RecoverySamples: 3,
	}
}

func TestSoftIsolation_HealthyByDefault(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	require.False(t, store.IsNewSessionBlocked(1, cfg))
	require.InDelta(t, 1.0, store.NewSessionWeight(1, cfg), 1e-9)
}

func TestSoftIsolation_SevereTTFTTriggersImmediately(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	store.RecordResult(1, true, 31000, cfg, 0, 0)
	require.True(t, store.IsNewSessionBlocked(1, cfg))
}

func TestSoftIsolation_SlidingWindowTriggers(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	// 一次慢不触发
	store.RecordResult(1, true, 16000, cfg, 0, 0)
	require.False(t, store.IsNewSessionBlocked(1, cfg))
	// 第二次慢在窗口内 → 隔离
	store.RecordResult(1, true, 16000, cfg, 0, 0)
	require.True(t, store.IsNewSessionBlocked(1, cfg))
}

func TestSoftIsolation_SlowThenFastResetsWindow(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	store.RecordResult(1, true, 16000, cfg, 0, 0)
	// 两次快请求填满窗口后，慢计数不再达到阈值
	store.RecordResult(1, true, 1000, cfg, 0, 0)
	store.RecordResult(1, true, 1000, cfg, 0, 0)
	store.RecordResult(1, true, 16000, cfg, 0, 0)
	require.False(t, store.IsNewSessionBlocked(1, cfg))
}

func TestSoftIsolation_HalfOpenAfterExpiry(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	store.RecordResult(1, true, 31000, cfg, 0, 0)
	require.True(t, store.IsNewSessionBlocked(1, cfg))

	// 把隔离时间强制到期
	st := store.get(1)
	st.mu.Lock()
	st.isolatedAt = time.Now().Add(-5 * time.Minute)
	st.mu.Unlock()

	w := store.NewSessionWeight(1, cfg)
	require.Greater(t, w, 0.0)
	require.Less(t, w, 1.0)
	require.Equal(t, openAIIsolationHalfOpen, store.get(1).status)
}

func TestSoftIsolation_RecoveryProgression(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	// 触发隔离
	store.RecordResult(1, true, 31000, cfg, 0, 0)
	// 强制到期进入 HalfOpen
	st := store.get(1)
	st.mu.Lock()
	st.isolatedAt = time.Now().Add(-5 * time.Minute)
	st.mu.Unlock()
	store.NewSessionWeight(1, cfg) // 触发状态转换

	// HalfOpen：上报健康样本推进到 Recovering
	for i := 0; i < cfg.RecoverySamples; i++ {
		store.RecordResult(1, true, 1000, cfg, 0, 0)
	}
	st.mu.Lock()
	status := st.status
	st.mu.Unlock()
	require.Equal(t, openAIIsolationRecovering, status)

	// Recovering 阶段 1 权重应为 10%
	require.InDelta(t, openAIRecoveryStageWeights[0], store.NewSessionWeight(1, cfg), 1e-9)
}

func TestSoftIsolation_RecoveryFailureReIsolates(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	// 触发隔离 → 到期 → HalfOpen
	store.RecordResult(1, true, 31000, cfg, 0, 0)
	st := store.get(1)
	st.mu.Lock()
	st.isolatedAt = time.Now().Add(-5 * time.Minute)
	st.mu.Unlock()
	store.NewSessionWeight(1, cfg)

	// HalfOpen 时又来慢请求 → 下一阶梯重新隔离
	prevCount := store.get(1).isolationCount
	store.RecordResult(1, true, 31000, cfg, 0, 0)
	st.mu.Lock()
	newCount := st.isolationCount
	newStatus := st.status
	st.mu.Unlock()
	require.Equal(t, openAIIsolationSoftIsolated, newStatus)
	require.Equal(t, prevCount+1, newCount)
}

func TestSoftIsolation_IsolationTierEscalates(t *testing.T) {
	for i, expected := range []time.Duration{
		3 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute,
	} {
		require.Equal(t, expected, isolationTierDuration(i+1), "tier %d", i+1)
	}
}

func TestSoftIsolation_DisabledAlwaysAllows(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	cfg.Enabled = false
	store.RecordResult(1, true, 60000, cfg, 0, 0)
	require.False(t, store.IsNewSessionBlocked(1, cfg))
	require.InDelta(t, 1.0, store.NewSessionWeight(1, cfg), 1e-9)
}

func TestSoftIsolation_FullRecoveryRestoresHealthy(t *testing.T) {
	store := newOpenAISoftIsolationStore()
	cfg := testIsolationCfg()
	cfg.RecoverySamples = 1
	// 触发 → 到期 → HalfOpen → Recovering (3 阶段)
	store.RecordResult(1, true, 31000, cfg, 0, 0)
	st := store.get(1)
	st.mu.Lock()
	st.isolatedAt = time.Now().Add(-5 * time.Minute)
	st.mu.Unlock()
	store.NewSessionWeight(1, cfg) // → HalfOpen

	// 推过 HalfOpen
	store.RecordResult(1, true, 1000, cfg, 0, 0)
	// 推过所有 Recovering 阶段
	for i := 0; i < len(openAIRecoveryStageWeights); i++ {
		store.RecordResult(1, true, 1000, cfg, 0, 0)
	}
	st.mu.Lock()
	finalStatus := st.status
	st.mu.Unlock()
	require.Equal(t, openAIIsolationHealthy, finalStatus)
	require.InDelta(t, 1.0, store.NewSessionWeight(1, cfg), 1e-9)
}
