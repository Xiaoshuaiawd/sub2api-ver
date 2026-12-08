package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newOpenAICacheAffinityTestCache(t *testing.T, now time.Time) (*miniredis.Miniredis, *concurrencyCache) {
	t.Helper()
	server := miniredis.RunT(t)
	server.SetTime(now)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return server, &concurrencyCache{rdb: client}
}

// A slow first output tells new sessions to look elsewhere. It must never touch
// the sessions already bound to the account, however many slow samples arrive:
// their prompt cache lives on that account.
func TestOpenAICacheAffinitySlowOutputsOnlyStopNewSessionPlacement(t *testing.T) {
	base := time.Unix(10000, 0)
	server, cache := newOpenAICacheAffinityTestCache(t, base)
	ctx := context.Background()
	for i, owner := range []string{"slow-1", "slow-2", "slow-3", "slow-4", "slow-5"} {
		server.SetTime(base.Add(time.Duration(i) * time.Second))
		require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, owner, true))
	}

	for _, warmSession := range []string{"warm-a", "warm-b"} {
		available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, warmSession)
		require.NoError(t, err)
		require.True(t, available, "slow outputs must not evict a bound session")
		allowed, _, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, warmSession)
		require.NoError(t, err)
		require.True(t, allowed)
	}
	hardCooling, _, err := cache.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, hardCooling)
	placementCooling, _, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{7}, placementCooling)
}

func TestOpenAICacheAffinitySlowMarkExpiresAndFastOutputLeavesNoMark(t *testing.T) {
	base := time.Unix(10000, 0)
	server, cache := newOpenAICacheAffinityTestCache(t, base)
	ctx := context.Background()
	require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "fast", false))
	require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 8, "slow", true))

	cooling, _, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{8}, cooling)

	server.SetTime(base.Add(10*time.Minute + time.Second))
	cooling, recovering, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, cooling)
	require.Empty(t, recovering)
}

// Upstream errors keep the hard cooldown, and it still wins over the soft mark
// for warm sessions: an account that returned 429 cannot serve them either.
func TestOpenAICacheAffinityErrorsKeepHardCooldownForWarmSessions(t *testing.T) {
	_, cache := newOpenAICacheAffinityTestCache(t, time.Unix(10000, 0))
	ctx := context.Background()
	require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "slow", true))
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "upstream-429", time.Minute))

	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, available)
	allowed, _, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, allowed)
}

// A recovery probe that produced output settles the hard cooldown even when the
// output was slow: slowness alone is not an error, so the account returns to
// warm sessions at once and new sessions keep avoiding it through the soft mark.
func TestOpenAICacheAffinitySlowRecoveryProbeReleasesHardCooldown(t *testing.T) {
	base := time.Unix(10000, 0)
	server, cache := newOpenAICacheAffinityTestCache(t, base)
	ctx := context.Background()
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "upstream-429", time.Second))
	server.SetTime(base.Add(2 * time.Second))

	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
	busy, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, busy, "another request is probing the recovering account")

	require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "probe", true))
	hardCooling, recovering, err := cache.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, hardCooling)
	require.Empty(t, recovering)
	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.True(t, available)
	placementCooling, _, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{7}, placementCooling)
}

func TestOpenAICacheAffinityDoesNotClearConcurrentHardError(t *testing.T) {
	base := time.Unix(10000, 0)
	server, cache := newOpenAICacheAffinityTestCache(t, base)
	ctx := context.Background()
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "old-error", time.Second))
	server.SetTime(base.Add(2 * time.Second))
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
	// A different in-flight request observes a real failure during the recovery probe.
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "new-error", 20*time.Minute))
	require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "probe", false))
	require.NoError(t, cache.ObserveOpenAISchedulerGuardLatency(ctx, 7, "slow-request", true))
	server.SetTime(base.Add(15 * time.Minute))
	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, available)
}

// A recovery probe that times out without any output did not answer. It must not
// be settled as recovered: the account stays cooling for the full hard cooldown
// and new sessions keep avoiding it for the (longer) soft mark. The two periods
// differ on purpose, so swapping them cannot go unnoticed.
func TestOpenAICacheAffinityTimedOutRecoveryProbeKeepsAccountCooling(t *testing.T) {
	const hardCooldown = 5 * time.Minute
	base := time.Unix(10000, 0)
	server, cache := newOpenAICacheAffinityTestCache(t, base)
	ctx := context.Background()
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 7, "upstream-429", time.Second))
	timedOutAt := base.Add(2 * time.Second)
	server.SetTime(timedOutAt)
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)

	require.NoError(t, cache.ObserveOpenAISchedulerGuardTimeout(ctx, 7, "probe", hardCooldown))

	server.SetTime(timedOutAt.Add(hardCooldown - time.Second))
	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.False(t, available, "the account failed its probe and keeps cooling for warm sessions")
	hardCooling, _, err := cache.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{7}, hardCooling)

	// The hard cooldown is over: the lease went with the failed probe, so the
	// account is not stuck busy and the next request probes it again. New sessions
	// still avoid it until the soft mark expires.
	server.SetTime(timedOutAt.Add(hardCooldown + time.Second))
	available, err = cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.True(t, available)
	placementCooling, _, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{7}, placementCooling)
	allowed, claimed, err = cache.AdmitOpenAISchedulerGuardAccount(ctx, 7, "next-probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)

	server.SetTime(timedOutAt.Add(10*time.Minute + time.Second))
	placementCooling, _, err = cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, placementCooling, "the soft mark lasts ten minutes")
}

// An ordinary timeout only marks the account for new placements: warm sessions
// keep it, and another request's recovery probe is not disturbed.
func TestOpenAICacheAffinityOrdinaryTimeoutOnlyMarksPlacement(t *testing.T) {
	base := time.Unix(10000, 0)
	server, cache := newOpenAICacheAffinityTestCache(t, base)
	ctx := context.Background()

	require.NoError(t, cache.ObserveOpenAISchedulerGuardTimeout(ctx, 7, "ordinary", 10*time.Minute))
	available, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 7, "warm-session")
	require.NoError(t, err)
	require.True(t, available)
	hardCooling, _, err := cache.OpenAISchedulerGuardAccounts(ctx)
	require.NoError(t, err)
	require.Empty(t, hardCooling)
	placementCooling, _, err := cache.OpenAISchedulerGuardNewSessionAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, []int64{7}, placementCooling)

	// Account 8 is recovering and another request holds its probe lease.
	require.NoError(t, cache.ObserveOpenAISchedulerGuardOutput(ctx, 8, "upstream-429", time.Second))
	server.SetTime(base.Add(2 * time.Second))
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardAccount(ctx, 8, "probe")
	require.NoError(t, err)
	require.True(t, allowed && claimed)
	require.NoError(t, cache.ObserveOpenAISchedulerGuardTimeout(ctx, 8, "bystander", 10*time.Minute))
	allowed, _, err = cache.AdmitOpenAISchedulerGuardAccount(ctx, 8, "probe")
	require.NoError(t, err)
	require.True(t, allowed, "the probe still owns its lease")
	busy, err := cache.OpenAISchedulerGuardAccountAvailable(ctx, 8, "warm-session")
	require.NoError(t, err)
	require.False(t, busy, "the bystander's timeout did not clear the probe lease")
}
