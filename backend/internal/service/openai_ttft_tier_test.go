package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAITTFTAbsolutePenaltyFactor(t *testing.T) {
	cases := []struct {
		ttft   float64
		factor float64
	}{
		{1000, 1.0},
		{3000, 1.0},
		{3001, 0.85},
		{6000, 0.85},
		{6001, 0.65},
		{10000, 0.65},
		{10001, 0.40},
		{30000, 0.40},
	}
	for _, c := range cases {
		require.InDelta(t, c.factor, openAITTFTAbsolutePenaltyFactor(c.ttft), 1e-9, "ttft=%.0f", c.ttft)
	}
}

func TestOpenAITTFTTierInt(t *testing.T) {
	require.Equal(t, 0, openAITTFTTierInt(3000))
	require.Equal(t, 1, openAITTFTTierInt(3001))
	require.Equal(t, 1, openAITTFTTierInt(6000))
	require.Equal(t, 2, openAITTFTTierInt(6001))
	require.Equal(t, 2, openAITTFTTierInt(10000))
	require.Equal(t, 3, openAITTFTTierInt(10001))
}

func TestOpenAILegacyTTFTTier_UnknownReturnsMid(t *testing.T) {
	require.Equal(t, 2, openAILegacyTTFTTier(nil, 1))
	require.Equal(t, 2, openAILegacyTTFTTier(newOpenAIAccountRuntimeStats(), 999))
}

func TestOpenAILegacyTTFTTier_UsesStats(t *testing.T) {
	stats := newOpenAIAccountRuntimeStats()
	fast := 2000
	stats.report(1, true, &fast, 0)
	slow := 15000
	stats.report(2, true, &slow, 0)

	require.Equal(t, 0, openAILegacyTTFTTier(stats, 1), "fast account should be tier S")
	require.Equal(t, 3, openAILegacyTTFTTier(stats, 2), "slow account should be tier C")
}

func TestOpenAITTFTScoreReducedByAbsolutePenalty(t *testing.T) {
	// Simulate two accounts: pool min=2s, max=20s.
	// Without penalty, relative normalization gives slow account 0 → after penalty should be further reduced.
	minTTFT, maxTTFT := 2000.0, 20000.0
	fastTTFT := 2000.0
	slowTTFT := 20000.0

	relativeFast := 1 - clamp01((fastTTFT-minTTFT)/(maxTTFT-minTTFT))
	relativeSlow := 1 - clamp01((slowTTFT-minTTFT)/(maxTTFT-minTTFT))

	penalizedFast := relativeFast * openAITTFTAbsolutePenaltyFactor(fastTTFT)
	penalizedSlow := relativeSlow * openAITTFTAbsolutePenaltyFactor(slowTTFT)

	require.InDelta(t, 1.0, penalizedFast, 1e-9, "fast account penalty factor should be 1.0")
	require.InDelta(t, 0.0, penalizedSlow, 1e-9, "slow account with relative=0 stays 0")

	// Mid-range account: 8s is B-tier, relative score ~0.67, penalty 0.65 → ~0.43
	midTTFT := 8000.0
	relativeMid := 1 - clamp01((midTTFT-minTTFT)/(maxTTFT-minTTFT))
	penalizedMid := relativeMid * openAITTFTAbsolutePenaltyFactor(midTTFT)
	require.Greater(t, penalizedFast, penalizedMid, "fast > mid after penalty")
	require.Greater(t, penalizedMid, penalizedSlow, "mid > slow after penalty")
}
