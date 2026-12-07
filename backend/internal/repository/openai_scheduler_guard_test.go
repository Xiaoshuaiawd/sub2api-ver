package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOpenAISchedulerGuardSharedCooldownAndProbe(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	start := time.Unix(10000, 0)
	server.SetTime(start)
	firstClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	secondClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = firstClient.Close(); _ = secondClient.Close() })
	first := &concurrencyCache{rdb: firstClient}
	second := &concurrencyCache{rdb: secondClient}

	require.NoError(t, first.ObserveOpenAISchedulerGuardOutput(ctx, 7, "slow", 10*time.Minute))
	server.SetTime(start.Add(9*time.Minute + 59*time.Second))
	cooling, recovery, err := second.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{7}, cooling)
	require.Empty(t, recovery)
	available, err := second.OpenAISchedulerGuardAccountAvailable(ctx, 7, "first")
	require.NoError(t, err)
	require.False(t, available)
	allowed, _, err := second.AdmitOpenAISchedulerGuardAccount(ctx, 7, "first")
	require.NoError(t, err)
	require.False(t, allowed)

	server.SetTime(start.Add(10 * time.Minute))
	cooling, recovery, err = second.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, cooling)
	require.Equal(t, []int64{7}, recovery)
	probing, err := second.OpenAISchedulerGuardBusyProbes(ctx, recovery, "")
	require.NoError(t, err)
	require.Empty(t, probing)
	available, err = first.OpenAISchedulerGuardAccountAvailable(ctx, 7, "second")
	require.NoError(t, err)
	require.True(t, available)
	allowed, claimed, err := second.AdmitOpenAISchedulerGuardAccount(ctx, 7, "first")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
	available, err = first.OpenAISchedulerGuardAccountAvailable(ctx, 7, "second")
	require.NoError(t, err)
	require.False(t, available)
	available, err = first.OpenAISchedulerGuardAccountAvailable(ctx, 7, "first")
	require.NoError(t, err)
	require.True(t, available)
	probing, err = first.OpenAISchedulerGuardBusyProbes(ctx, recovery, "second")
	require.NoError(t, err)
	require.Equal(t, []int64{7}, probing)
	probing, err = first.OpenAISchedulerGuardBusyProbes(ctx, recovery, "first")
	require.NoError(t, err)
	require.Empty(t, probing)
	allowed, _, err = first.AdmitOpenAISchedulerGuardAccount(ctx, 7, "second")
	require.NoError(t, err)
	require.False(t, allowed)

	require.NoError(t, first.ObserveOpenAISchedulerGuardOutput(ctx, 7, "second", 0))
	_, recovery, err = first.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, recovery)
	require.NoError(t, second.ObserveOpenAISchedulerGuardOutput(ctx, 7, "first", 0))
	_, recovery, err = first.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, recovery)
}

func TestOpenAISchedulerGuardShares429CooldownWithoutShorteningExistingCooldown(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	start := time.Unix(10000, 0)
	server.SetTime(start)
	firstClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	secondClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = firstClient.Close(); _ = secondClient.Close() })
	first := &concurrencyCache{rdb: firstClient}
	second := &concurrencyCache{rdb: secondClient}

	require.NoError(t, first.ObserveOpenAISchedulerGuardOutput(ctx, 7, "429", 12*time.Second))
	require.NoError(t, second.ObserveOpenAISchedulerGuardOutput(ctx, 7, "concurrent-429", 5*time.Second))
	server.SetTime(start.Add(6 * time.Second))
	allowed, _, err := second.AdmitOpenAISchedulerGuardAccount(ctx, 7, "next-request")
	require.NoError(t, err)
	require.False(t, allowed)

	server.SetTime(start.Add(12 * time.Second))
	allowed, claimed, err := second.AdmitOpenAISchedulerGuardAccount(ctx, 7, "recovery-probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
}
