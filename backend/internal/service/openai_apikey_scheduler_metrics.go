package service

import (
	"context"
	"time"
)

type APIKeyScheduleMetricIdentity struct {
	AccountID int64
	Model     string
	Endpoint  string
}

// APIKeyScheduleMetricsCache aggregates batched, credential-free health
// counters across gateway instances. Neither method belongs in the request
// selection hot path.
type APIKeyScheduleMetricsCache interface {
	AddAPIKeyScheduleMetricDeltas(context.Context, []APIKeyScheduleMetricDelta) error
	ReadAPIKeyScheduleHealth(context.Context, []APIKeyScheduleMetricIdentity, time.Time) (map[APIKeyScheduleMetricIdentity]APIKeyScheduleHealth, error)
}

func BuildAPIKeyScheduleHealthFromDeltas(deltas []APIKeyScheduleMetricDelta, now time.Time) APIKeyScheduleHealth {
	currentEpoch := now.Unix() / 30
	var result APIKeyScheduleHealth
	var histogram [len(apiKeyScheduleTTFTBounds)]int
	ttftCount := 0
	for _, delta := range deltas {
		age := currentEpoch - delta.Epoch
		if age < 0 || age >= 10 {
			continue
		}
		result.Samples += delta.Samples
		result.Successes += delta.Successes
		result.Failures += delta.Failures
		result.RateLimited += delta.RateLimited
		result.Timeouts += delta.Timeouts
		// Include the previous bucket so failures immediately before a 30-second
		// boundary do not vanish from cross-instance burst detection.
		if age <= 1 {
			result.ShortSamples += delta.Samples
			result.ShortErrors += delta.Failures
		}
		for i, count := range delta.TTFTHistogram {
			histogram[i] += count
			ttftCount += count
		}
	}
	if result.Samples > 0 {
		result.ErrorRate = float64(result.Failures) / float64(result.Samples)
	}
	if ttftCount > 0 {
		result.HasTTFT = true
		target := (ttftCount*95 + 99) / 100
		count := 0
		for i, amount := range histogram {
			count += amount
			if count >= target {
				result.TTFTP95Ms = apiKeyScheduleTTFTBounds[i]
				break
			}
		}
	}
	return result
}
