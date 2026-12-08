package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type affinityCancellationCache struct {
	schedulerGuard429TestCache
	OpenAICacheAffinityCache
	cancel          context.CancelFunc
	calls, releases int
	alwaysFull      bool
}

func (c *affinityCancellationCache) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	c.calls++
	if c.alwaysFull {
		return false, nil
	}
	if c.calls == 1 {
		return false, nil
	}
	c.cancel()
	return true, nil
}

func TestOpenAICacheAffinitySharesWaitBudgetAcrossWarmAccounts(t *testing.T) {
	cache := &affinityCancellationCache{alwaysFull: true}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
	svc := &OpenAIGatewayService{cfg: cfg, concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	ctx := context.WithValue(context.Background(), openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{apiKeyID: 1})
	start := time.Now()
	for _, accountID := range []int64{7, 8} {
		result, err := svc.tryAcquireOpenAIWarmAccountSlot(ctx, accountID, 1)
		require.NoError(t, err)
		require.False(t, result.Acquired)
	}
	require.Less(t, time.Since(start), 2250*time.Millisecond)
}

func (c *affinityCancellationCache) ReleaseAccountSlot(context.Context, int64, string) error {
	c.releases++
	return nil
}

func TestOpenAICacheAffinityReleasesSlotOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cache := &affinityCancellationCache{cancel: cancel}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
	svc := &OpenAIGatewayService{cfg: cfg, concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	ctx = context.WithValue(ctx, openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{apiKeyID: 1})
	result, err := svc.tryAcquireOpenAIWarmAccountSlot(ctx, 7, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.Equal(t, 1, cache.releases)
}

func TestOpenAICacheAffinityDoesNotChangeOtherTransportScopes(t *testing.T) {
	cache := &affinityCancellationCache{}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
	svc := &OpenAIGatewayService{cfg: cfg, concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	require.False(t, svc.preserveOpenAICacheAffinity(context.Background()))
	ctx := context.WithValue(context.Background(), openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{apiKeyID: 1})
	require.True(t, svc.preserveOpenAICacheAffinity(ctx))
	manager.schedulerGuardID.Store(0)
	require.False(t, svc.preserveOpenAICacheAffinity(ctx))
}
