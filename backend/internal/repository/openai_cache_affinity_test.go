package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOpenAICacheAffinityKeepsWarmSessionsAfterOneSlowRequest(t *testing.T) {
	server := miniredis.RunT(t)
	server.SetTime(time.Unix(10000, 0))
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &concurrencyCache{rdb: client}
	ctx := context.Background()
	hard, err := cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "slow-1", true)
	require.NoError(t, err)
	require.False(t, hard)
	warmAvailable, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.True(t, warmAvailable)
	allowed, _, err := cache.AdmitOpenAISchedulerGuardNewSessionAccount(ctx, 7, "new-session")
	require.NoError(t, err)
	require.False(t, allowed)
	cooling, _, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Contains(t, cooling, int64(7))
	allowed, _, err = cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.True(t, allowed)

	// Errors keep the hard account-wide cooldown authoritative for old and new sessions.
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "upstream-429", time.Minute))
	allowed, _, err = cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, allowed)
}

func TestOpenAICacheAffinityRepeatedSlowRequestsBecomeHardCooldown(t *testing.T) {
	server := miniredis.RunT(t)
	base := time.Unix(10000, 0)
	server.SetTime(base)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &concurrencyCache{rdb: client}
	ctx := context.Background()
	for index, owner := range []string{"slow-1", "slow-2", "slow-3"} {
		server.SetTime(base.Add(time.Duration(index) * time.Second))
		hard, err := cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, owner, true)
		require.NoError(t, err)
		require.Equal(t, index == 2, hard)
	}
	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm")
	require.NoError(t, err)
	require.False(t, available)
	server.SetTime(base.Add(10*time.Minute + 3*time.Second))
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "recovery-probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
	_, err = cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "recovery-probe", false)
	require.NoError(t, err)
	allowed, _, err = cache.AdmitOpenAISchedulerGuardNewSessionAccount(ctx, 7, "new-session")
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestOpenAICacheAffinitySlowSamplesExpireAndDeduplicate(t *testing.T) {
	server := miniredis.RunT(t)
	base := time.Unix(10000, 0)
	server.SetTime(base)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &concurrencyCache{rdb: client}
	ctx := context.Background()
	for range 4 {
		hard, err := cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "same-request", true)
		require.NoError(t, err)
		require.False(t, hard)
	}
	_, err := cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "second", true)
	require.NoError(t, err)
	server.SetTime(base.Add(5*time.Minute + time.Millisecond))
	hard, err := cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "third-outside-window", true)
	require.NoError(t, err)
	require.False(t, hard)
	server.SetTime(base.Add(16 * time.Minute))
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardNewSessionAccount(ctx, 7, "new-session")
	require.NoError(t, err)
	require.True(t, allowed)
	require.False(t, claimed)
	cooling, recovering, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, cooling)
	require.Empty(t, recovering)
}

func TestOpenAICacheAffinityDoesNotClearConcurrentHardError(t *testing.T) {
	server := miniredis.RunT(t)
	base := time.Unix(10000, 0)
	server.SetTime(base)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &concurrencyCache{rdb: client}
	ctx := context.Background()
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "old-error", time.Second))
	server.SetTime(base.Add(2 * time.Second))
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardNewSessionAccount(ctx, 7, "probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
	// A different in-flight request observes a real failure during the recovery probe.
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "new-error", 20*time.Minute))
	_, err = cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "probe", false)
	require.NoError(t, err)
	_, err = cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "slow-request", true)
	require.NoError(t, err)
	server.SetTime(base.Add(15 * time.Minute))
	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, available)
}
