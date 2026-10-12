//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type apiKeyMetricsCacheStub struct {
	wrote chan []APIKeyScheduleMetricDelta
	read  chan []APIKeyScheduleMetricIdentity
}

func (s *apiKeyMetricsCacheStub) AddAPIKeyScheduleMetricDeltas(_ context.Context, deltas []APIKeyScheduleMetricDelta) error {
	s.wrote <- deltas
	return nil
}

func (s *apiKeyMetricsCacheStub) ReadAPIKeyScheduleHealth(_ context.Context, identities []APIKeyScheduleMetricIdentity, _ time.Time) (map[APIKeyScheduleMetricIdentity]APIKeyScheduleHealth, error) {
	s.read <- identities
	return map[APIKeyScheduleMetricIdentity]APIKeyScheduleHealth{
		identities[0]: {Samples: 100, Failures: 30, ErrorRate: 0.3},
	}, nil
}

func TestAPIKeyScheduleMetricsSyncDoesNotWaitForRedis(t *testing.T) {
	cache := &apiKeyMetricsCacheStub{wrote: make(chan []APIKeyScheduleMetricDelta, 1), read: make(chan []APIKeyScheduleMetricIdentity, 1)}
	store := newAPIKeyScheduleHealthStore(16)
	svc := &OpenAIGatewayService{openaiAPIKeyScheduleHealth: store, apiKeyScheduleMetrics: cache}
	now := time.Now()
	store.ObserveAt(42, "model-a", "all", APIKeyScheduleOutcome{Success: true}, now)
	svc.maybeFlushAPIKeyScheduleMetrics()
	select {
	case deltas := <-cache.wrote:
		require.Len(t, deltas, 1)
	case <-time.After(time.Second):
		t.Fatal("batched telemetry was not sent")
	}
	identity := APIKeyScheduleMetricIdentity{AccountID: 42, Model: "model-a", Endpoint: "all"}
	svc.maybeRefreshAPIKeyScheduleMetrics([]APIKeyScheduleMetricIdentity{identity})
	select {
	case <-cache.read:
	case <-time.After(time.Second):
		t.Fatal("shared health was not read")
	}
	require.Eventually(t, func() bool {
		return store.SnapshotAt(42, "model-a", "all", time.Now()).ErrorRate == 0.3
	}, time.Second, time.Millisecond)
}

func TestAPIKeyScheduleMetricsFlushesLastLowTrafficSample(t *testing.T) {
	cache := &apiKeyMetricsCacheStub{wrote: make(chan []APIKeyScheduleMetricDelta, 2), read: make(chan []APIKeyScheduleMetricIdentity, 1)}
	store := newAPIKeyScheduleHealthStore(16)
	svc := &OpenAIGatewayService{openaiAPIKeyScheduleHealth: store, apiKeyScheduleMetrics: cache}
	store.ObserveAt(42, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
	svc.maybeFlushAPIKeyScheduleMetrics()
	select {
	case <-cache.wrote:
	case <-time.After(time.Second):
		t.Fatal("first batch not flushed")
	}
	store.ObserveAt(42, "model-a", "all", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: 502}}, time.Now())
	svc.maybeFlushAPIKeyScheduleMetrics()
	select {
	case deltas := <-cache.wrote:
		require.Equal(t, 1, deltas[0].Failures)
	case <-time.After(2 * time.Second):
		t.Fatal("last sample was left pending without more traffic")
	}
}
