//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHybridComponentPricing(t *testing.T) {
	at := time.Date(2026, 1, 12, 12, 0, 0, 0, time.UTC)
	key := &APIKey{Group: &Group{SubscriptionType: SubscriptionTypeSubscriptionBalance, RateMultiplier: 0.25, SubscriptionRateMultiplier: new(1.0),
		PeakRateEnabled: true, PeakStart: "00:00", PeakEnd: "23:59", PeakRateMultiplier: 2,
		ImageRateIndependent: true, ImageRateMultiplier: 1.5, VideoRateIndependent: true, VideoRateMultiplier: 0.75}}
	t.Run("mixed tokens plus search", func(t *testing.T) {
		cost := &CostBreakdown{BillingMode: string(BillingModeToken), InputCost: 2, ImageInputCost: 1, ImageOutputCost: 3, TotalCost: 6}
		applyIndependentImageTokenRate(key, cost, 2, 1.5)
		cost.TotalCost += 1
		cost.ActualCost += 1
		prices := calculateHybridPriceCandidates(key, 1, 0, cost, at, 1, 0.25, true)
		require.Equal(t, 11.0, prices.subscriptionCost)
		require.Equal(t, 7.25, prices.balanceCost)
		require.Equal(t, 1.5, prices.balanceRate)
		cost.ActualCost = prices.balanceCost
		require.Equal(t, prices, calculateHybridPriceCandidates(key, 1, 0, cost, at, 1, 0.25, false))
	})
	t.Run("free peak preserves search", func(t *testing.T) {
		key.Group.PeakRateMultiplier = 0
		defer func() { key.Group.PeakRateMultiplier = 2 }()
		cost := &CostBreakdown{BillingMode: string(BillingModeToken), InputCost: 2, TotalCost: 3, ActualCost: 1}
		prices := calculateHybridPriceCandidates(key, 0, 0, cost, at, 1, 0.25, true)
		require.Equal(t, 1.0, prices.subscriptionCost)
		require.Equal(t, 0.25, prices.balanceCost)
	})
	t.Run("video mode without counter", func(t *testing.T) {
		cost := &CostBreakdown{BillingMode: string(BillingModeVideo), TotalCost: 2, ActualCost: 1.5}
		prices := calculateHybridPriceCandidates(key, 0, 0, cost, at, 1, 0.25, true)
		require.Equal(t, 1.5, prices.balanceCost)
		require.Equal(t, 0.75, prices.balanceRate)
	})
	t.Run("search without peak", func(t *testing.T) {
		svc := &OpenAIGatewayService{billingService: &BillingService{}}
		cost, err := svc.calculateOpenAIRecordUsageCost(t.Context(), &OpenAIForwardResult{WebSearchCalls: 1}, key, nil, 2, 1.5, 0.75, 1, UsageTokens{}, "", nil, false, at)
		require.NoError(t, err)
		prices := calculateHybridPriceCandidates(key, 0, 0, cost, at, 1, 0.25, true)
		require.Equal(t, 0.25, prices.balanceRate)
	})
}

func TestHybridCacheQuote(t *testing.T) {
	svc, _ := newGeminiCacheBillingGatewayForTest(t)
	groupID := int64(33)
	key := &APIKey{GroupID: &groupID, User: &User{ID: 621}, Group: &Group{ID: groupID, Platform: PlatformGemini, Hydrated: true, SubscriptionType: SubscriptionTypeSubscriptionBalance, RateMultiplier: 0.25, SubscriptionRateMultiplier: new(2.0)}}
	in := &RecordUsageInput{APIKey: key, Result: &ForwardResult{Model: "gemini-2.5-pro", CacheStorageTokenHours: 1000}, Subscription: &UserSubscription{ID: 1}}
	require.InDelta(t, 0.009, svc.QuoteUsageCost(t.Context(), in), 1e-12)
	in.Subscription = nil
	require.InDelta(t, 0.001125, svc.QuoteUsageCost(t.Context(), in), 1e-12)
}
