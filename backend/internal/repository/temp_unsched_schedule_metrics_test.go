package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyScheduleMetricsMergeAcrossInstancesAndExpire(t *testing.T) {
	server := miniredis.RunT(t)
	now := time.Unix(1_700_000_000, 0)
	server.SetTime(now)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	first := NewTempUnschedCache(client).(service.APIKeyScheduleMetricsCache)
	second := NewTempUnschedCache(client).(service.APIKeyScheduleMetricsCache)
	ctx := context.Background()
	epoch := now.Unix() / 30
	identities := []service.APIKeyScheduleMetricIdentity{{AccountID: 42, Model: "model-a", Endpoint: "responses"}}
	require.NoError(t, first.AddAPIKeyScheduleMetricDeltas(ctx, []service.APIKeyScheduleMetricDelta{{
		BatchID:   "instance-a-batch-1",
		AccountID: 42, Model: "model-a", Endpoint: "responses", Epoch: epoch,
		Samples: 2, Successes: 2, TTFTHistogram: [10]int{0, 2},
	}}))
	require.NoError(t, second.AddAPIKeyScheduleMetricDeltas(ctx, []service.APIKeyScheduleMetricDelta{{
		BatchID:   "instance-b-batch-1",
		AccountID: 42, Model: "model-a", Endpoint: "responses", Epoch: epoch,
		Samples: 1, Failures: 1, RateLimited: 1,
	}}))
	require.NoError(t, second.AddAPIKeyScheduleMetricDeltas(ctx, []service.APIKeyScheduleMetricDelta{{
		BatchID:   "instance-b-batch-1",
		AccountID: 42, Model: "model-a", Endpoint: "responses", Epoch: epoch,
		Samples: 1, Failures: 1, RateLimited: 1,
	}}), "ambiguous Redis retry must not double count a completed batch")
	result, err := first.ReadAPIKeyScheduleHealth(ctx, identities, now)
	require.NoError(t, err)
	got := result[identities[0]]
	require.Equal(t, 3, got.Samples)
	require.Equal(t, 2, got.Successes)
	require.Equal(t, 1, got.Failures)
	require.Equal(t, 1, got.RateLimited)
	require.True(t, got.HasTTFT)
	require.Equal(t, 500, got.TTFTP95Ms)
	server.FastForward(7 * time.Minute)
	require.Empty(t, server.Keys())
}
