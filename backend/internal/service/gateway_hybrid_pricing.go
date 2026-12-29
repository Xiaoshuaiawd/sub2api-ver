package service

import "time"

type hybridPriceCandidates struct {
	subscriptionCost float64
	balanceCost      float64
	subscriptionRate float64
	balanceRate      float64
}

// Preserve the selected customer tier, including Free Fast. Peak-adjusted
// tokens and non-peak search fees both scale with the funding source's base
// rate. Independent media charges stay fixed across both funding sources.
func calculateHybridPriceCandidates(apiKey *APIKey, imageCount, videoCount int, cost *CostBreakdown, pricingAt time.Time, subscriptionBase, balanceBase float64, selectedSubscription bool) hybridPriceCandidates {
	if apiKey == nil || apiKey.Group == nil || !apiKey.Group.AllowsBalanceFallback() || cost == nil {
		return hybridPriceCandidates{}
	}
	selectedBase := balanceBase
	if selectedSubscription {
		selectedBase = subscriptionBase
	}
	fixed := 0.0
	switch {
	case cost.baseRateOnly:
	case cost.BillingMode == string(BillingModeToken):
		if imageCount > 0 && independentImageTokenRateApplies(apiKey, cost) {
			fixed = (cost.ImageInputCost + cost.ImageOutputCost) * resolveImageRateMultiplier(apiKey, selectedBase)
		}
	case cost.BillingMode == string(BillingModeVideo) || videoCount > 0:
		if apiKey.Group.VideoRateIndependent {
			fixed = cost.ActualCost
		}
	case cost.BillingMode == string(BillingModeImage) || imageCount > 0:
		if apiKey.Group.ImageRateIndependent {
			fixed = cost.ActualCost
		}
	}
	charge := func(base float64) float64 {
		if selectedBase <= 0 || base == selectedBase {
			return QuantizeUsageBillingAmount(cost.ActualCost)
		}
		return QuantizeUsageBillingAmount(fixed + (cost.ActualCost-fixed)*base/selectedBase)
	}
	return hybridPriceCandidates{
		subscriptionCost: charge(subscriptionBase), balanceCost: charge(balanceBase),
		subscriptionRate: effectiveUsageRateForCost(apiKey, imageCount, videoCount, cost, pricingAt, subscriptionBase),
		balanceRate:      effectiveUsageRateForCost(apiKey, imageCount, videoCount, cost, pricingAt, balanceBase),
	}
}

// The receipt shows the media multiplier for independently priced image tokens,
// even though text and cache charges on the same request use the token rate.
func effectiveUsageRateForCost(apiKey *APIKey, imageCount, videoCount int, cost *CostBreakdown, pricingAt time.Time, base float64) float64 {
	if cost != nil && cost.baseRateOnly {
		return base
	}
	textRate, imageRate := computePeakAwareMultipliers(apiKey, base, pricingAt)
	if cost != nil && cost.BillingMode == string(BillingModeToken) {
		if imageCount > 0 {
			return imageUsageRateMultiplier(apiKey, cost, textRate, imageRate)
		}
		return textRate
	}
	if videoCount > 0 || (cost != nil && cost.BillingMode == string(BillingModeVideo)) {
		return resolveVideoRateMultiplier(apiKey, base)
	}
	if imageCount > 0 || (cost != nil && cost.BillingMode == string(BillingModeImage)) {
		return imageRate
	}
	return textRate
}
