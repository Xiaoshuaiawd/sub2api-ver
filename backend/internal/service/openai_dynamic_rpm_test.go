package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDynamicRPM_HalvesOnFirst429(t *testing.T) {
	store := newOpenAIDynamicRPMStore()
	dynamic := store.Record429(1, 100)
	require.Equal(t, 50, dynamic)
}

func TestDynamicRPM_SameWindowOnlyHalvesOnce(t *testing.T) {
	store := newOpenAIDynamicRPMStore()
	store.Record429(1, 100)
	dynamic := store.Record429(1, 100)
	require.Equal(t, 50, dynamic, "second 429 in same window should not halve again")
}

func TestDynamicRPM_NeverBelowOne(t *testing.T) {
	store := newOpenAIDynamicRPMStore()
	dynamic := store.Record429(1, 1)
	require.Equal(t, 1, dynamic)
}

func TestDynamicRPM_RecoveryOnSuccess(t *testing.T) {
	store := newOpenAIDynamicRPMStore()
	store.Record429(1, 100)
	require.Equal(t, 50, store.DynamicRPM(1))

	// 推进到新窗口后成功上报触发恢复
	e := store.ensureEntry(1, 100)
	e.mu.Lock()
	e.windowStart = time.Now().Add(-openAIDynamicRPMRecoveryWindow - time.Second)
	e.windowLimited = false
	e.successInWindow = false
	e.mu.Unlock()

	store.RecordSuccess(1, 100)
	dynamic := store.DynamicRPM(1)
	require.Greater(t, dynamic, 50)
	require.LessOrEqual(t, dynamic, 100)
}

func TestDynamicRPM_RPMUtilization(t *testing.T) {
	store := newOpenAIDynamicRPMStore()
	// 无记录时使用率为 0
	require.InDelta(t, 0.0, store.RPMUtilization(1, 100), 1e-9)

	store.Record429(1, 100)
	util := store.RPMUtilization(1, 100)
	require.Greater(t, util, 0.0)
	require.LessOrEqual(t, util, 1.0)
}

func TestDynamicRPM_NoConfiguredRPMSkips(t *testing.T) {
	store := newOpenAIDynamicRPMStore()
	dynamic := store.Record429(1, 0)
	require.Equal(t, 0, dynamic)
	require.Equal(t, 0, store.DynamicRPM(1))
}
