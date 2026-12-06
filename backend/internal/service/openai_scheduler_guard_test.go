package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type schedulerGuard429TestCache struct {
	ConcurrencyCache
	accountID int64
	cooldown  time.Duration
}

func (*schedulerGuard429TestCache) OpenAISchedulerGuardAccounts(context.Context) ([]int64, []int64, error) {
	return nil, nil, nil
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
