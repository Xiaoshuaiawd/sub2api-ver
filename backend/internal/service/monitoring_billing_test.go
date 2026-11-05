//go:build unit

package service

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func monitoringText(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, 200, w.Code)
	return w.Body.String()
}

func TestMonitoringOAuthSkippedRefreshDoesNotClaimSuccess(t *testing.T) {
	t.Cleanup(func() { _ = observability.Initialize(observability.Config{}, "", "") })
	for _, lockHeld := range []bool{true, false} {
		require.NoError(t, observability.Initialize(observability.Config{Enabled: true}, "test", "test"))
		account := &Account{ID: 100, Platform: PlatformAnthropic, Status: StatusActive}
		api := NewOAuthRefreshAPI(&refreshAPIAccountRepo{account: account}, &refreshAPICacheStub{lockResult: !lockHeld})
		executor := &refreshAPIExecutorStub{needsRefresh: lockHeld}
		_, err := api.RefreshIfNeeded(context.Background(), account, executor, time.Minute)
		require.NoError(t, err)
		require.Zero(t, executor.refreshCalls)
		require.NotContains(t, monitoringText(t), "sub2api_background_jobs_total{")
	}
	_ = observability.Initialize(observability.Config{}, "", "")
}

func TestMonitoringPanicCannotRecordSuccessfulWebhookOrPlugin(t *testing.T) {
	require.NoError(t, observability.Initialize(observability.Config{Enabled: true}, "test", "test"))
	t.Cleanup(func() { _ = observability.Initialize(observability.Config{}, "", "") })
	require.Panics(t, func() {
		_ = (&PaymentService{}).HandlePaymentNotification(context.Background(), &payment.PaymentNotification{Status: payment.NotificationStatusSuccess}, "alipay")
	})
	require.Panics(t, func() {
		_, _ = (&pluginRuntime{}).roundTrip(context.Background(), httptest.NewRequest("POST", "https://example.invalid", nil), "", &Account{ID: 1})
	})
	body := monitoringText(t)
	require.Contains(t, body, "sub2api_payment_webhooks_total{provider=\"alipay\",result=\"failed\"} 1")
	require.Contains(t, body, "sub2api_plugin_rpc_total{result=\"failed\"} 1")
	require.NotContains(t, body, "sub2api_plugin_rpc_total{result=\"success\"}")
}

func TestMonitoringSettlementDoesNotChargeReplayOrFailure(t *testing.T) {
	require.NoError(t, observability.Initialize(observability.Config{Enabled: true}, "test", "test"))
	t.Cleanup(func() { _ = observability.Initialize(observability.Config{}, "", "") })
	logs := &openAIRecordUsageLogRepoStub{inserted: true}
	repo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true, BillingType: BillingTypeBalance}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	input := &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{RequestID: "monitoring-request", Model: "gpt-5.1", Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 100}, Duration: time.Second},
		APIKey: &APIKey{ID: 1}, User: &User{ID: 1}, Account: &Account{ID: 1},
	}
	require.NoError(t, svc.RecordUsage(context.Background(), input))
	before := monitoringText(t)
	var charged string
	for _, line := range strings.Split(before, "\n") {
		if strings.HasPrefix(line, "sub2api_billing_charged_usd_total{") {
			charged = line
		}
	}
	require.NotEmpty(t, charged)
	repo.result.Applied = false
	require.NoError(t, svc.RecordUsage(context.Background(), input))
	repo.err = errors.New("commit failed")
	require.Error(t, svc.RecordUsage(context.Background(), input))
	after := monitoringText(t)
	require.Contains(t, after, charged+"\n")
	require.Contains(t, after, "sub2api_billing_settlements_total{funding_source=\"balance\",result=\"committed\"} 1")
	require.Contains(t, after, "sub2api_billing_settlements_total{funding_source=\"balance\",result=\"replayed\"} 1")
	require.Contains(t, after, "sub2api_billing_settlements_total{funding_source=\"balance\",result=\"failed\"} 1")
}

func TestMonitoringUsageTaskPanicIsNotSuccessfulSettlement(t *testing.T) {
	require.NoError(t, observability.Initialize(observability.Config{Enabled: true}, "test", "test"))
	t.Cleanup(func() { _ = observability.Initialize(observability.Config{}, "", "") })
	pool := NewUsageRecordWorkerPoolWithOptions(UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2, TaskTimeout: time.Second})
	pool.Submit(func(context.Context) { panic("test") })
	pool.Stop()
	got := monitoringText(t)
	require.Contains(t, got, "sub2api_usage_tasks_total{result=\"panic\"} 1")
	require.NotContains(t, got, "sub2api_billing_settlements_total{")
}
