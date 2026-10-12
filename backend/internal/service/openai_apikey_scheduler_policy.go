package service

import (
	"context"
	"hash/fnv"
	"math"
	"sort"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func normalizedAPIKeyUnitPrice(pricing *ModelPricing) (float64, bool) {
	if pricing == nil || pricing.InputPricePerToken < 0 || pricing.OutputPricePerToken < 0 ||
		math.IsNaN(pricing.InputPricePerToken) || math.IsNaN(pricing.OutputPricePerToken) ||
		math.IsInf(pricing.InputPricePerToken, 0) || math.IsInf(pricing.OutputPricePerToken, 0) {
		return 0, false
	}
	return 3*pricing.InputPricePerToken + pricing.OutputPricePerToken, true
}

func apiKeySchedulingRate(account *Account, now time.Time) (rate float64, known bool) {
	if account == nil || !account.IsOpenAIApiKey() {
		return 0, false
	}
	if probed, fresh := openAIFreshUpstreamBillingRate(account, now); fresh {
		return probed, true
	}
	rate = account.BillingRateMultiplier()
	if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 0, false
	}
	return rate, account.RateMultiplier != nil
}

type APIKeyPolicyCandidate struct {
	AccountID         int64
	Model             string
	Priority          int
	CostMultiplier    float64
	CostKnown         bool
	EstimatedUnitCost float64
	UnitCostKnown     bool
	Health            APIKeyScheduleHealth
	LoadRate          float64
}

type APIKeyPolicyConfig struct {
	MinSamples         int
	MaxErrorRate       float64
	MaxTTFTP95Ms       int
	RelativeTTFTLimit  float64
	NearCostPercent    float64
	ExplorationPercent uint64
	TTFTLimitByModel   map[string]int
}

func defaultAPIKeyPolicyConfig() APIKeyPolicyConfig {
	return APIKeyPolicyConfig{
		MinSamples:         20,
		MaxErrorRate:       0.03,
		MaxTTFTP95Ms:       15000,
		RelativeTTFTLimit:  1.5,
		NearCostPercent:    5,
		ExplorationPercent: 1,
	}
}

func (s *OpenAIGatewayService) apiKeyPolicyConfig() APIKeyPolicyConfig {
	result := defaultAPIKeyPolicyConfig()
	if s == nil || s.cfg == nil {
		return result
	}
	settings := s.cfg.Gateway.OpenAIScheduler
	if settings.IntelligentAPIKeyMinSamples > 0 {
		result.MinSamples = settings.IntelligentAPIKeyMinSamples
	}
	if value := settings.IntelligentAPIKeyMaxErrorRate; value != nil && *value >= 0 && *value <= 1 {
		result.MaxErrorRate = *value
	}
	if settings.IntelligentAPIKeyMaxTTFTP95Ms > 0 {
		result.MaxTTFTP95Ms = settings.IntelligentAPIKeyMaxTTFTP95Ms
	}
	if value := settings.IntelligentAPIKeyNearCostPercent; value != nil && *value >= 0 && *value <= 50 {
		result.NearCostPercent = *value
	}
	if value := settings.IntelligentAPIKeyExplorationPercent; value != nil && *value >= 0 && *value <= 10 {
		result.ExplorationPercent = uint64(*value)
	}
	result.TTFTLimitByModel = settings.IntelligentAPIKeyTTFTLimitsMs
	return result
}

func (s *OpenAIGatewayService) apiKeyPolicyRolloutPercent() int {
	if s == nil || s.cfg == nil || s.cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyRolloutPercent == nil {
		return 0
	}
	percent := *s.cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyRolloutPercent
	if percent < 0 || percent > 100 {
		return 0
	}
	return percent
}

func intelligentAPIKeyRolloutEnabled(percent int, seed uint64) bool {
	return percent >= 100 || (percent > 0 && int(seed%100) < percent)
}

func deriveIntelligentAPIKeyRolloutSeed(req OpenAIAccountScheduleRequest) uint64 {
	if req.APIKeyID > 0 {
		return stablePluginBucket(req.APIKeyID)
	}
	hash := fnv.New64a()
	for _, value := range []string{req.SessionHash, req.PreviousResponseID, req.RequestedModel, req.Endpoint, pluginPolicyRouteKey(req)} {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return hash.Sum64() % 100
}

func apiKeyLearningConcurrencyLimit(accountLimit int, health APIKeyScheduleHealth, hasHealthyPeer bool, cfg APIKeyPolicyConfig) int {
	if apiKeyPolicyRecovering(health, cfg) {
		return 1
	}
	burst := health.ShortErrors >= 3 && health.ShortSamples > 0 &&
		float64(health.ShortErrors)/float64(health.ShortSamples) >= 0.5
	degraded := burst || (health.Samples >= cfg.MinSamples && health.ErrorRate > cfg.MaxErrorRate)
	if !degraded && !(health.Samples < cfg.MinSamples && hasHealthyPeer) {
		return accountLimit
	}
	if accountLimit > 0 && accountLimit < 2 {
		return accountLimit
	}
	return 2
}

func apiKeyPolicyRecovering(health APIKeyScheduleHealth, cfg APIKeyPolicyConfig) bool {
	return health.Samples >= cfg.MinSamples && health.ErrorRate > cfg.MaxErrorRate &&
		health.ShortSamples >= 3 && health.ShortErrors == 0
}

func openAISelectionConcurrencyLimit(candidate openAIAccountCandidateScore, account *Account) int {
	if account == nil {
		return 0
	}
	limit := candidate.selectionConcurrencyLimit
	if limit <= 0 {
		return account.Concurrency
	}
	if account.Concurrency > 0 && account.Concurrency < limit {
		return account.Concurrency
	}
	return limit
}

func apiKeyPolicyTTFTThreshold(candidates []APIKeyPolicyCandidate, cfg APIKeyPolicyConfig) int {
	validTTFT := make([]int, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Health.Samples >= cfg.MinSamples && candidate.Health.HasTTFT && candidate.Health.TTFTP95Ms > 0 {
			validTTFT = append(validTTFT, candidate.Health.TTFTP95Ms)
		}
	}
	threshold := cfg.MaxTTFTP95Ms
	if len(validTTFT) > 0 && cfg.RelativeTTFTLimit > 0 {
		sort.Ints(validTTFT)
		median := validTTFT[len(validTTFT)/2]
		if len(validTTFT)%2 == 0 {
			median = (validTTFT[len(validTTFT)/2-1] + median) / 2
		}
		relative := int(float64(median) * cfg.RelativeTTFTLimit)
		if relative < 2000 {
			relative = 2000
		}
		if threshold <= 0 || relative < threshold {
			threshold = relative
		}
	}
	return threshold
}

func apiKeyPolicyCandidateState(candidate APIKeyPolicyCandidate, threshold int, cfg APIKeyPolicyConfig) int {
	if modelLimit := cfg.TTFTLimitByModel[candidate.Model]; modelLimit > 0 {
		threshold = modelLimit
	}
	state := 0
	burst := candidate.Health.ShortErrors >= 3 && candidate.Health.ShortSamples > 0 &&
		float64(candidate.Health.ShortErrors)/float64(candidate.Health.ShortSamples) >= 0.5
	if burst || (candidate.Health.Samples >= cfg.MinSamples && (candidate.Health.ErrorRate > cfg.MaxErrorRate ||
		(threshold > 0 && candidate.Health.HasTTFT && candidate.Health.TTFTP95Ms > threshold))) {
		state = 2
	} else if candidate.Health.Samples < cfg.MinSamples {
		state = 1
	}
	if candidate.LoadRate >= 1 {
		state = 3
	}
	return state
}

type apiKeyPolicyRankedCandidate struct {
	index     int
	state     int // healthy, warming, degraded, saturated
	near      bool
	costKnown bool
	cost      float64
}

func rankAPIKeyCandidates(candidates []APIKeyPolicyCandidate, seed uint64, cfg APIKeyPolicyConfig) []int64 {
	if len(candidates) == 0 {
		return nil
	}
	threshold := apiKeyPolicyTTFTThreshold(candidates, cfg)
	useUnitCost := false
	for _, candidate := range candidates {
		useUnitCost = useUnitCost || candidate.UnitCostKnown
	}
	ranked := make([]apiKeyPolicyRankedCandidate, 0, len(candidates))
	for index, candidate := range candidates {
		if candidate.AccountID <= 0 {
			continue
		}
		costKnown, cost := candidate.CostKnown, candidate.CostMultiplier
		if useUnitCost {
			costKnown, cost = candidate.UnitCostKnown, candidate.EstimatedUnitCost
		}
		if !costKnown || cost < 0 || math.IsNaN(cost) || math.IsInf(cost, 0) {
			costKnown, cost = false, 0
		}
		state := apiKeyPolicyCandidateState(candidate, threshold, cfg)
		ranked = append(ranked, apiKeyPolicyRankedCandidate{index: index, state: state, costKnown: costKnown, cost: cost})
	}
	if len(ranked) == 0 {
		return nil
	}
	// Probe one warming account at a time. When every account is cold, rotate
	// traffic across them instead of flooding the cheapest unmeasured upstream.
	explore := cfg.ExplorationPercent > 0 && seed%100 < cfg.ExplorationPercent
	warming := make([]int, 0)
	hasHealthy := false
	for i := range ranked {
		if ranked[i].state == 0 {
			hasHealthy = true
		} else if ranked[i].state == 1 ||
			(ranked[i].state == 2 && apiKeyPolicyRecovering(candidates[ranked[i].index].Health, cfg)) {
			warming = append(warming, i)
		}
	}
	if len(warming) > 0 {
		if !hasHealthy {
			ranked[warming[int(seed%uint64(len(warming)))]].state = -1
		} else if explore {
			ranked[warming[int((seed/100)%uint64(len(warming)))]].state = -1
		}
	}
	minCost := make(map[[2]int]float64)
	for _, item := range ranked {
		if !item.costKnown {
			continue
		}
		key := [2]int{candidates[item.index].Priority, item.state}
		if previous, ok := minCost[key]; !ok || item.cost < previous {
			minCost[key] = item.cost
		}
	}
	for i := range ranked {
		item := &ranked[i]
		if floor, ok := minCost[[2]int{candidates[item.index].Priority, item.state}]; ok && item.costKnown {
			item.near = item.cost <= floor*(1+cfg.NearCostPercent/100)
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		left, right := candidates[a.index], candidates[b.index]
		aViable, bViable := a.state < 2, b.state < 2
		if aViable != bViable {
			return aViable
		}
		if aViable {
			if left.Priority != right.Priority {
				return left.Priority < right.Priority
			}
			if a.state != b.state {
				return a.state < b.state
			}
		} else {
			if a.state != b.state {
				return a.state < b.state
			}
			if left.Health.ErrorRate != right.Health.ErrorRate {
				return left.Health.ErrorRate < right.Health.ErrorRate
			}
			if left.Health.HasTTFT != right.Health.HasTTFT {
				return left.Health.HasTTFT
			}
			if left.Health.HasTTFT && right.Health.HasTTFT && left.Health.TTFTP95Ms != right.Health.TTFTP95Ms {
				return left.Health.TTFTP95Ms < right.Health.TTFTP95Ms
			}
			if left.Priority != right.Priority {
				return left.Priority < right.Priority
			}
		}
		if a.state == 3 && left.LoadRate != right.LoadRate {
			return left.LoadRate < right.LoadRate
		}
		if a.costKnown != b.costKnown {
			return a.costKnown
		}
		if a.near != b.near {
			return a.near
		}
		if a.near && b.near {
			if left.Health.HasTTFT != right.Health.HasTTFT {
				return left.Health.HasTTFT
			}
			if left.Health.HasTTFT && right.Health.HasTTFT && left.Health.TTFTP95Ms != right.Health.TTFTP95Ms {
				return left.Health.TTFTP95Ms < right.Health.TTFTP95Ms
			}
		}
		if a.cost != b.cost {
			return a.cost < b.cost
		}
		if left.Health.ErrorRate != right.Health.ErrorRate {
			return left.Health.ErrorRate < right.Health.ErrorRate
		}
		if left.LoadRate != right.LoadRate {
			return left.LoadRate < right.LoadRate
		}
		return left.AccountID < right.AccountID
	})
	order := make([]int64, len(ranked))
	for i := range ranked {
		order[i] = candidates[ranked[i].index].AccountID
	}
	return order
}

func (s *defaultOpenAIAccountScheduler) applyAPIKeyPolicyOrder(ctx context.Context, req OpenAIAccountScheduleRequest, plan *openAIAccountLoadPlan, now time.Time) {
	if s == nil || s.service == nil || plan == nil || len(plan.candidates) < 2 ||
		req.Platform != PlatformOpenAI || !req.UseUpstreamTokenCost || req.RequireCompact || req.StickyWeighted {
		return
	}
	candidates := make([]APIKeyPolicyCandidate, 0, len(plan.candidates))
	indexByID := make(map[int64]int, len(plan.candidates))
	endpoint := req.Endpoint
	if endpoint == "" {
		endpoint = "all"
	}
	identities := make([]APIKeyScheduleMetricIdentity, len(plan.candidates))
	for i, item := range plan.candidates {
		if item.account == nil || !item.account.IsOpenAIApiKey() {
			return // mixed account types retain the established relative order
		}
		identities[i] = APIKeyScheduleMetricIdentity{
			AccountID: item.account.ID,
			Model:     canonicalOpenAIAccountSchedulingModel(item.account, req.RequestedModel), Endpoint: endpoint,
		}
	}
	var healthSnapshots []APIKeyScheduleHealth
	if s.service.openaiAPIKeyScheduleHealth != nil {
		healthSnapshots = s.service.openaiAPIKeyScheduleHealth.SnapshotBatchOrderedAt(identities, now)
	}
	type unitPrice struct {
		value float64
		known bool
	}
	unitPrices := make(map[string]unitPrice)
	for i, item := range plan.candidates {
		mappedModel := identities[i].Model
		var health APIKeyScheduleHealth
		if healthSnapshots != nil {
			health = healthSnapshots[i]
		}
		cost, knownCost := apiKeySchedulingRate(item.account, now)
		estimatedUnitCost, unitCostKnown := 0.0, false
		if resolver := s.service.resolver; resolver != nil {
			price, cached := unitPrices[mappedModel]
			if !cached {
				if resolved := resolver.Resolve(ctx, PricingInput{Model: mappedModel}); resolved != nil {
					price.value, price.known = normalizedAPIKeyUnitPrice(resolved.BasePricing)
				}
				unitPrices[mappedModel] = price
			}
			if price.known {
				estimatedUnitCost, unitCostKnown = price.value*cost, true
			}
		}
		loadRate := 0.0
		if item.loadInfo != nil {
			loadRate = float64(item.loadInfo.LoadRate) / 100
		}
		candidates = append(candidates, APIKeyPolicyCandidate{
			AccountID: item.account.ID, Model: mappedModel, Priority: item.account.Priority,
			CostMultiplier: cost, CostKnown: knownCost,
			EstimatedUnitCost: estimatedUnitCost, UnitCostKnown: unitCostKnown,
			Health: health, LoadRate: loadRate,
		})
		indexByID[item.account.ID] = i
	}
	seed := deriveOpenAISelectionSeed(req)
	policyConfig := s.service.apiKeyPolicyConfig()
	threshold := apiKeyPolicyTTFTThreshold(candidates, policyConfig)
	hasHealthy := false
	for _, candidate := range candidates {
		if apiKeyPolicyCandidateState(candidate, threshold, policyConfig) == 0 {
			hasHealthy = true
			break
		}
	}
	for i, candidate := range candidates {
		plan.candidates[i].selectionConcurrencyLimit = apiKeyLearningConcurrencyLimit(
			plan.candidates[i].account.Concurrency, candidate.Health, hasHealthy, policyConfig,
		)
	}
	ids := rankAPIKeyCandidates(candidates, seed, policyConfig)
	if len(ids) == 0 {
		return
	}
	refreshIdentities := make([]APIKeyScheduleMetricIdentity, 0, min(len(ids), apiKeyScheduleSharedReadLimit))
	for _, id := range ids[:cap(refreshIdentities)] {
		account := plan.candidates[indexByID[id]].account
		refreshIdentities = append(refreshIdentities, APIKeyScheduleMetricIdentity{
			AccountID: id, Model: canonicalOpenAIAccountSchedulingModel(account, req.RequestedModel), Endpoint: endpoint,
		})
	}
	s.service.maybeRefreshAPIKeyScheduleMetrics(refreshIdentities)
	if manager := s.service.pluginManager; manager != nil && manager.policyRoute.Load() != nil {
		byPolicyID := make(map[int64]APIKeyPolicyCandidate, len(candidates))
		for _, candidate := range candidates {
			byPolicyID[candidate.AccountID] = candidate
		}
		threshold := apiKeyPolicyTTFTThreshold(candidates, policyConfig)
		limit := 0
		for _, id := range ids {
			candidate := byPolicyID[id]
			if candidate.Priority != byPolicyID[ids[0]].Priority ||
				apiKeyPolicyCandidateState(candidate, threshold, policyConfig) != 0 {
				break
			}
			limit++
			if limit >= pluginPolicyMaxCandidates {
				break
			}
		}
		if limit >= 2 {
			pluginCandidates := make([]pluginv1.SchedulingCandidate, 0, limit)
			for _, id := range ids[:limit] {
				candidate := byPolicyID[id]
				pluginCandidates = append(pluginCandidates, pluginv1.SchedulingCandidate{
					AccountID: id, Priority: candidate.Priority,
					CostMultiplier: candidate.CostMultiplier, CostKnown: candidate.CostKnown,
					EstimatedUnitCost: candidate.EstimatedUnitCost, UnitCostKnown: candidate.UnitCostKnown,
					Samples: candidate.Health.Samples, ErrorRate: candidate.Health.ErrorRate,
					TTFTP95Ms: candidate.Health.TTFTP95Ms, LoadRate: candidate.LoadRate,
				})
			}
			if ordered := manager.APIKeyPolicyOrder(req, pluginCandidates, deriveIntelligentAPIKeyRolloutSeed(req)); len(ordered) == limit {
				ids = append(ordered, ids[limit:]...)
			}
		}
	}

	limit := min(len(ids), openAIAccountSelectionProbeLimit)
	order := make([]openAIAccountCandidateScore, 0, limit)
	for _, id := range ids[:limit] {
		index := indexByID[id]
		item := plan.candidates[index]
		switch apiKeyPolicyCandidateState(candidates[index], threshold, policyConfig) {
		case 0:
			item.policyReason = "healthy_low_cost"
		case 1:
			item.policyReason = "warming_probe"
		case 2:
			if apiKeyPolicyRecovering(candidates[index].Health, policyConfig) {
				item.policyReason = "recovery_probe"
			} else {
				item.policyReason = "degraded_fallback"
			}
		case 3:
			item.policyReason = "saturated_fallback"
		}
		order = append(order, item)
	}
	plan.selectionOrder = order
	// The policy intentionally considers accounts outside legacy Top-K. Existing
	// acquisition code then caps attempts at openAIAccountSelectionProbeLimit.
	plan.includeOverflowFallback = true
}

func (s *defaultOpenAIAccountScheduler) shouldApplyIntelligentAPIKeyPolicy(req OpenAIAccountScheduleRequest, candidates []openAIAccountCandidateScore) bool {
	if s == nil || s.service == nil || s.service.cfg == nil ||
		!s.service.cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled ||
		req.Platform != PlatformOpenAI || !req.UseUpstreamTokenCost ||
		req.RequireCompact || req.StickyWeighted || len(candidates) < 2 ||
		!intelligentAPIKeyRolloutEnabled(s.service.apiKeyPolicyRolloutPercent(), deriveIntelligentAPIKeyRolloutSeed(req)) {
		return false
	}
	for _, candidate := range candidates {
		if candidate.account == nil || !candidate.account.IsOpenAIApiKey() {
			return false
		}
	}
	return true
}
