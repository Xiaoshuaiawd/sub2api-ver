package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOverloadState_HealthyByDefault(t *testing.T) {
	store := newOpenAIOverloadStore()
	require.InDelta(t, 1.0, store.HealthFactor(1), 1e-9)
	require.False(t, store.IsCooling(1))
}

func TestOverloadState_FirstOverloadReducesHealth(t *testing.T) {
	store := newOpenAIOverloadStore()
	_, cool := store.RecordOverload(1, true)
	require.Equal(t, openAIOverloadCooldownFirst, cool)
	require.InDelta(t, openAIOverloadHealthFirst, store.HealthFactor(1), 1e-9)
	require.True(t, store.IsCooling(1))
}

func TestOverloadState_RepeatedOverloadReducesFurther(t *testing.T) {
	store := newOpenAIOverloadStore()
	store.RecordOverload(1, true)
	_, cool := store.RecordOverload(1, true)
	require.Equal(t, openAIOverloadCooldownRepeated, cool)
	require.InDelta(t, openAIOverloadHealthRepeated, store.HealthFactor(1), 1e-9)
}

func TestOverloadState_SuccessRestoresHealth(t *testing.T) {
	store := newOpenAIOverloadStore()
	store.RecordOverload(1, false)
	hBefore := store.HealthFactor(1)
	store.RecordSuccess(1)
	require.Greater(t, store.HealthFactor(1), hBefore)
}

func TestOverloadState_FullRecovery(t *testing.T) {
	store := newOpenAIOverloadStore()
	store.RecordOverload(1, false)
	for i := 0; i < 10; i++ {
		store.RecordSuccess(1)
	}
	require.InDelta(t, 1.0, store.HealthFactor(1), 1e-9)
}

func TestOverloadState_RetryDelayOnlyWhenSafeAndFirst(t *testing.T) {
	store := newOpenAIOverloadStore()
	delay, _ := store.RecordOverload(1, true)
	require.Equal(t, openAIOverloadRetryDelayMs, delay)

	store2 := newOpenAIOverloadStore()
	delay2, _ := store2.RecordOverload(2, false)
	require.Equal(t, 0, delay2, "not safe to retry → no delay")
}

func TestOverloadState_CooldownExpires(t *testing.T) {
	store := newOpenAIOverloadStore()
	store.RecordOverload(1, false)
	e := store.entry(1)
	e.mu.Lock()
	e.coolUntil = time.Now().Add(-time.Second)
	e.mu.Unlock()
	require.False(t, store.IsCooling(1))
}
