package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type schedulerGuard429TestCache struct {
	ConcurrencyCache
	accountID int64
	cooldown  time.Duration
	cooling   []int64
}

func (c *schedulerGuard429TestCache) OpenAISchedulerGuardAccounts(context.Context) ([]int64, []int64, error) {
	return c.cooling, nil, nil
}

func (*schedulerGuard429TestCache) OpenAISchedulerGuardBusyProbes(context.Context, []int64, string) ([]int64, error) {
	return nil, nil
}

func (*schedulerGuard429TestCache) AdmitOpenAISchedulerGuardAccount(context.Context, int64, string) (bool, bool, error) {
	return true, false, nil
}

func (c *schedulerGuard429TestCache) ObserveOpenAISchedulerGuardOutput(_ context.Context, id int64, _ string, cooldown time.Duration) error {
	c.accountID, c.cooldown = id, cooldown
	return nil
}

func (*schedulerGuard429TestCache) ReleaseOpenAISchedulerGuardProbe(context.Context, int64, string) error {
	return nil
}

func TestOpenAISchedulerGuardSharesTransientOAuth429Cooldown(t *testing.T) {
	cache := &schedulerGuard429TestCache{}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	svc := &OpenAIGatewayService{concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{"Retry-After": {"12"}}
	body := []byte(`{"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded"}}`)

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, body)

	require.Equal(t, account.ID, cache.accountID)
	require.Equal(t, 12*time.Second, cache.cooldown)
	require.False(t, svc.shouldRetryOpenAIOAuth429OnSameAccount(account, http.StatusTooManyRequests, false))
}

func TestOpenAISchedulerGuardCountsActualOutput(t *testing.T) {
	require.False(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.created"}`, ""))
	require.False(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.output_text.delta","delta":" "}`, ""))
	require.True(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.output_text.delta","delta":"Hello"}`, ""))
	require.False(t, openAIChatPayloadHasGuardOutput(`{"choices":[{"delta":{"role":"assistant","content":" "}}]}`))
	require.True(t, openAIChatPayloadHasGuardOutput(`{"choices":[{"delta":{"content":"Hello"}}]}`))
}

func TestOpenAISchedulerGuardRequestOverloadKeepsStickyAccountHealthy(t *testing.T) {
	stats := newOpenAIAccountRuntimeStats()
	scheduler := &defaultOpenAIAccountScheduler{stats: stats}
	const accountID int64 = 42
	cfg := openAIStickyEscapeConfig{enabled: true, errorRate: 0.5, ttftMs: 15000}
	body := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)
	failure := newOpenAIUpstreamFailoverError(http.StatusServiceUnavailable, nil, body, "", false)
	require.True(t, failure.RequestScopedTransient)
	require.True(t, failure.ShouldRetryNextAccount())
	for range 4 {
		if failure.ShouldReportAccountScheduleFailure() {
			stats.report(accountID, false, nil)
		}
	}
	_, _, _, escaped := scheduler.shouldEscapeStickyAccount(accountID, cfg)
	require.False(t, escaped)

	accountFailure := &UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	require.True(t, accountFailure.ShouldReportAccountScheduleFailure())
	for range 4 {
		stats.report(accountID, false, nil)
	}
	reason, _, _, escaped := scheduler.shouldEscapeStickyAccount(accountID, cfg)
	require.True(t, escaped)
	require.Equal(t, "error_rate", reason)
}

func TestOpenAISchedulerGuardStickySelectionUsesSharedLatencyCooldown(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	const stickyID, spareID int64 = 21101, 21102
	const sessionHash = "warm-responses-session"
	groupID := int64(10101)
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	concurrency := &schedulerGuard429TestCache{ConcurrencyCache: schedulerTestConcurrencyCache{}}
	stats := newOpenAIAccountRuntimeStats()
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs = 15000
	cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate = 0.5
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{
			{ID: stickyID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}},
			{ID: spareID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}},
		}},
		cache: &schedulerTestGatewayCache{
			sessionBindings: map[string]int64{"openai:" + sessionHash: stickyID},
		},
		cfg: cfg, pluginManager: manager, concurrencyService: NewConcurrencyService(concurrency),
		rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"), openaiAccountStats: stats,
	}
	ctx := context.WithValue(context.Background(), openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{})
	selectAccount := func(want int64, sticky bool) {
		t.Helper()
		selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		require.Equal(t, want, selection.Account.ID)
		require.Equal(t, sticky, decision.StickySessionHit)
	}

	slowTTFT := 24000
	stats.report(stickyID, true, &slowTTFT)
	concurrency.cooling = []int64{stickyID}
	selectAccount(spareID, false)

	concurrency.cooling = nil
	selectAccount(stickyID, true)

	for range 4 {
		stats.report(stickyID, false, nil)
	}
	selectAccount(spareID, false)
}
