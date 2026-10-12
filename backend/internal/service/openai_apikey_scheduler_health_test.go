//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyScheduleHealthSeparatesModelsAndMeasuresTailLatency(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	for i := 0; i < 19; i++ {
		ms := 300
		store.ObserveAt(42, "fast-model", "responses", APIKeyScheduleOutcome{Success: true, FirstTokenMs: &ms}, now.Add(time.Duration(i)*time.Second))
	}
	slow := 9000
	store.ObserveAt(42, "fast-model", "responses", APIKeyScheduleOutcome{Success: true, FirstTokenMs: &slow}, now.Add(20*time.Second))
	store.ObserveAt(42, "slow-model", "responses", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: http.StatusBadGateway}}, now.Add(21*time.Second))

	fast := store.SnapshotAt(42, "fast-model", "responses", now.Add(22*time.Second))
	other := store.SnapshotAt(42, "slow-model", "responses", now.Add(22*time.Second))
	require.Equal(t, 20, fast.Samples)
	require.Equal(t, 0, fast.Failures)
	require.True(t, fast.HasTTFT)
	require.GreaterOrEqual(t, fast.TTFTP95Ms, 300)
	require.LessOrEqual(t, fast.TTFTP95Ms, 9000)
	require.Equal(t, 1, other.Failures)
	require.False(t, other.HasTTFT)
}

func TestAPIKeyScheduleHealthIgnoresClientAndRequestFailures(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	store.ObserveAt(42, "model", "responses", APIKeyScheduleOutcome{Err: context.Canceled}, now)
	store.ObserveAt(42, "model", "responses", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: http.StatusBadRequest, Scope: GatewayFailureScopeRequest}}, now)
	store.ObserveAt(42, "model", "responses", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: http.StatusTooManyRequests}}, now)

	got := store.SnapshotAt(42, "model", "responses", now)
	require.Equal(t, 1, got.Samples)
	require.Equal(t, 1, got.Failures)
	require.Equal(t, 1, got.RateLimited)
}

func TestAPIKeyScheduleHealthCountsWrappedUpstreamNetworkTimeout(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	store.ObserveAt(42, "model", "responses", APIKeyScheduleOutcome{Err: &url.Error{Op: "Post", URL: "https://upstream.invalid", Err: context.DeadlineExceeded}}, now)
	health := store.SnapshotAt(42, "model", "responses", now)
	require.Equal(t, 1, health.Timeouts)
	store.ObserveAt(42, "model", "responses", APIKeyScheduleOutcome{Err: context.DeadlineExceeded}, now)
	require.Equal(t, 1, store.SnapshotAt(42, "model", "responses", now).Samples, "unattributed client deadline remains ignored")
}

func TestAPIKeyScheduleHealthCountsWrappedStreamDeadline(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	store.ObserveAt(42, "model", "responses", APIKeyScheduleOutcome{Err: fmt.Errorf("stream usage incomplete: %w", context.DeadlineExceeded)}, now)
	health := store.SnapshotAt(42, "model", "responses", now)
	require.Equal(t, 1, health.Timeouts)
}

func TestAPIKeyScheduleHealthExpiresOldSamplesAndBoundsKeys(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(2)
	now := time.Unix(1_700_000_000, 0)
	store.ObserveAt(1, "a", "responses", APIKeyScheduleOutcome{Success: true}, now)
	store.ObserveAt(2, "b", "responses", APIKeyScheduleOutcome{Success: true}, now.Add(time.Second))
	store.ObserveAt(3, "c", "responses", APIKeyScheduleOutcome{Success: true}, now.Add(2*time.Second))
	require.Equal(t, 2, store.Len())
	require.Zero(t, store.SnapshotAt(1, "a", "responses", now.Add(3*time.Second)).Samples)
	require.Zero(t, store.SnapshotAt(3, "c", "responses", now.Add(6*time.Minute)).Samples)
}

func TestAPIKeyScheduleHealthReceivesOnlyAPIKeyGatewayResults(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg, openaiAPIKeyScheduleHealth: store}
	apiKey := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	oauth := &Account{ID: 43, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	ttft := 500
	svc.ReportOpenAIAccountScheduleResult(apiKey, "model-a", true, &ttft)
	svc.ReportOpenAIAccountScheduleResult(oauth, "model-a", true, &ttft)
	require.Equal(t, 1, store.SnapshotAt(42, "model-a", "all", time.Now()).Samples)
	require.Zero(t, store.SnapshotAt(43, "model-a", "all", time.Now()).Samples)
}

func TestAPIKeyScheduleHealthDoesNotCollectWhenFeatureDisabled(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, openaiAPIKeyScheduleHealth: store}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	svc.ReportOpenAIAccountScheduleResult(account, "model-a", false, nil, &UpstreamFailoverError{StatusCode: 502})
	require.Zero(t, store.Len())
	require.Empty(t, store.DrainPending())
}

func TestAPIKeyScheduleHealthDrainsAndRestoresRedisDeltas(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	ms := 900
	store.ObserveAt(42, "model-a", "responses", APIKeyScheduleOutcome{Success: true, FirstTokenMs: &ms}, now)
	deltas := store.DrainPending()
	require.Len(t, deltas, 1)
	require.Equal(t, int64(42), deltas[0].AccountID)
	require.Equal(t, 1, deltas[0].Samples)
	require.Equal(t, 1, deltas[0].Successes)
	require.Empty(t, store.DrainPending())
	store.RequeuePending(deltas)
	require.Equal(t, deltas, store.DrainPending())
}

func TestAPIKeyScheduleHealthUsesRecentSharedFailuresConservatively(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	store.ObserveAt(42, "model-a", "responses", APIKeyScheduleOutcome{Success: true}, now)
	store.SetSharedAt(42, "model-a", "responses", APIKeyScheduleHealth{Samples: 100, Failures: 30, ErrorRate: 0.3}, now)
	require.Equal(t, 0.3, store.SnapshotAt(42, "model-a", "responses", now).ErrorRate)
	require.Zero(t, store.SnapshotAt(42, "model-a", "responses", now.Add(time.Minute)).ErrorRate)
}

func TestAPIKeyScheduleHealthSharesRecentBurstAcrossInstances(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	store.SetSharedAt(42, "model-a", "all", APIKeyScheduleHealth{
		Samples: 1000, Failures: 3, ErrorRate: 0.003, ShortSamples: 3, ShortErrors: 3,
	}, now)
	health := store.SnapshotAt(42, "model-a", "all", now)
	require.Equal(t, 3, health.ShortSamples)
	require.Equal(t, 3, health.ShortErrors)
}

func TestAPIKeyScheduleHealthCountsUpstreamFailureAfterStreamingStarts(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg, openaiAPIKeyScheduleHealth: store}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	svc.ObserveOpenAIAccountHealthFailure(context.Background(), account, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}, "model-a")
	health := store.SnapshotAt(42, "model-a", "all", time.Now())
	require.Equal(t, 1, health.Failures)
}

func TestAPIKeyScheduleHealthBatchSnapshotMatchesIndividualReads(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	now := time.Unix(1_700_000_000, 0)
	store.ObserveAt(1, "a", "all", APIKeyScheduleOutcome{Success: true}, now)
	store.ObserveAt(2, "b", "all", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: 502}}, now)
	identities := []APIKeyScheduleMetricIdentity{
		{AccountID: 1, Model: "a", Endpoint: "all"},
		{AccountID: 2, Model: "b", Endpoint: "all"},
	}
	batch := store.SnapshotBatchAt(identities, now)
	ordered := store.SnapshotBatchOrderedAt(identities, now)
	for index, identity := range identities {
		require.Equal(t, store.SnapshotAt(identity.AccountID, identity.Model, identity.Endpoint, now), batch[identity])
		require.Equal(t, batch[identity], ordered[index])
	}
}

func TestAPIKeyScheduleHealthReportKeepsEndpointSeparate(t *testing.T) {
	store := newAPIKeyScheduleHealthStore(16)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg, openaiAPIKeyScheduleHealth: store}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	svc.ReportOpenAIAccountScheduleResultForEndpoint(account, "model-a", "responses", false, nil, &UpstreamFailoverError{StatusCode: 502})
	require.Equal(t, 1, store.SnapshotAt(42, "model-a", "responses", time.Now()).Failures)
	require.Zero(t, store.SnapshotAt(42, "model-a", "chat_completions", time.Now()).Samples)
}
