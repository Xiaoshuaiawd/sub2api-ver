//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAPIKeySharedBurstSurvivesThirtySecondBucketBoundary(t *testing.T) {
	now := time.Unix(1_700_000_040, 0)
	health := BuildAPIKeyScheduleHealthFromDeltas([]APIKeyScheduleMetricDelta{{
		Epoch: now.Unix()/30 - 1, Samples: 3, Failures: 3,
	}}, now)
	require.Equal(t, 3, health.ShortSamples)
	require.Equal(t, 3, health.ShortErrors)
}
