//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func enableSmartPolicyForTest(cfg *config.Config) {
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	rollout := 100
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyRolloutPercent = &rollout
}

func TestAPIKeyPolicyPrefersCheapestHealthyAccount(t *testing.T) {
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1000}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, Priority: 0, CostMultiplier: 0.8, CostKnown: true, Health: healthy},
		{AccountID: 2, Priority: 0, CostMultiplier: 0.25, CostKnown: true, Health: healthy},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyNeverBuysCheapFailuresAheadOfHealthyCapacity(t *testing.T) {
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostMultiplier: 0.1, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Failures: 40, ErrorRate: 0.4, HasTTFT: true, TTFTP95Ms: 16000}},
		{AccountID: 2, CostMultiplier: 0.8, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1000}},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyUsesLatencyForNearCostAndRespectsPriority(t *testing.T) {
	fast := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 500}
	slow := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1500}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, Priority: 0, CostMultiplier: 0.25, CostKnown: true, Health: slow},
		{AccountID: 2, Priority: 0, CostMultiplier: 0.26, CostKnown: true, Health: fast},
		{AccountID: 3, Priority: 1, CostMultiplier: 0.01, CostKnown: true, Health: fast},
	}
	require.Equal(t, []int64{2, 1, 3}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyDoesNotTreatUnknownPriceAsFree(t *testing.T) {
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1000}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostMultiplier: 0, CostKnown: false, Health: healthy},
		{AccountID: 2, CostMultiplier: 0.5, CostKnown: true, Health: healthy},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyChoosesLeastBadWhenEveryAccountIsDegraded(t *testing.T) {
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostMultiplier: 0.1, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Failures: 80, ErrorRate: 0.8}},
		{AccountID: 2, CostMultiplier: 0.8, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Failures: 20, ErrorRate: 0.2}},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyReactsToRecentFailureBurstDespiteLongHealthyHistory(t *testing.T) {
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostMultiplier: 0.1, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 1000, Failures: 3, ErrorRate: 0.003, ShortSamples: 3, ShortErrors: 3}},
		{AccountID: 2, CostMultiplier: 0.8, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 1000, Successes: 1000, ShortSamples: 3}},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyEscapesManualPriorityTierAfterAllAccountsDegrade(t *testing.T) {
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, Priority: 0, CostMultiplier: 0.1, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Failures: 100, ErrorRate: 1}},
		{AccountID: 2, Priority: 1, CostMultiplier: 0.8, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Successes: 100}},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyComparesMappedModelUnitCostBeforeRawMultiplier(t *testing.T) {
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostMultiplier: 0.25, CostKnown: true, EstimatedUnitCost: 2.5, UnitCostKnown: true, Health: healthy},
		{AccountID: 2, CostMultiplier: 0.8, CostKnown: true, EstimatedUnitCost: 0.8, UnitCostKnown: true, Health: healthy},
	}
	require.Equal(t, []int64{2, 1}, rankAPIKeyCandidates(candidates, 42, defaultAPIKeyPolicyConfig()))
}

func TestAPIKeyPolicyEstimatesModelCostWithoutGroupBillingMultiplier(t *testing.T) {
	unit, known := normalizedAPIKeyUnitPrice(&ModelPricing{InputPricePerToken: 2e-6, OutputPricePerToken: 8e-6})
	require.True(t, known)
	require.InDelta(t, 14e-6, unit, 1e-12)
	_, known = normalizedAPIKeyUnitPrice(nil)
	require.False(t, known)
}

func TestAPIKeyPolicyExploresOnlyWarmHealthyCandidates(t *testing.T) {
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1000}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostMultiplier: 0.5, CostKnown: true, Health: healthy},
		{AccountID: 2, CostMultiplier: 0.25, CostKnown: true},
		{AccountID: 3, CostMultiplier: 0.1, CostKnown: true, Health: APIKeyScheduleHealth{Samples: 100, Failures: 50, ErrorRate: 0.5}},
	}
	config := defaultAPIKeyPolicyConfig()
	config.ExplorationPercent = 1
	require.Equal(t, []int64{1, 2, 3}, rankAPIKeyCandidates(candidates, 42, config))
	require.Equal(t, []int64{2, 1, 3}, rankAPIKeyCandidates(candidates, 100, config))
}

func TestAPIKeyPolicySpreadsWarmAccountExploration(t *testing.T) {
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostKnown: true, CostMultiplier: 0.5, Health: healthy},
		{AccountID: 2, CostKnown: true, CostMultiplier: 0.1},
		{AccountID: 3, CostKnown: true, CostMultiplier: 0.2},
	}
	cfg := defaultAPIKeyPolicyConfig()
	cfg.ExplorationPercent = 1
	require.Equal(t, int64(2), rankAPIKeyCandidates(candidates, 0, cfg)[0])
	require.Equal(t, int64(3), rankAPIKeyCandidates(candidates, 100, cfg)[0])
}

func TestAPIKeyPolicyProbesRecoveringAccountAfterBurstCoolsDown(t *testing.T) {
	cfg := defaultAPIKeyPolicyConfig()
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100}
	recovering := APIKeyScheduleHealth{Samples: 100, Failures: 20, ErrorRate: 0.2, ShortSamples: 3}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostKnown: true, CostMultiplier: 0.1, Health: recovering},
		{AccountID: 2, CostKnown: true, CostMultiplier: 0.8, Health: healthy},
	}
	require.Equal(t, int64(1), rankAPIKeyCandidates(candidates, 0, cfg)[0], "半开探针应获得少量请求")
	require.Equal(t, int64(2), rankAPIKeyCandidates(candidates, 42, cfg)[0], "其他请求仍走健康账号")
	require.Equal(t, 1, apiKeyLearningConcurrencyLimit(100, recovering, true, cfg))
}

func TestAPIKeyPolicyDistributesTrafficWhenWholePoolIsCold(t *testing.T) {
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, CostKnown: true, CostMultiplier: 0.1},
		{AccountID: 2, CostKnown: true, CostMultiplier: 0.2},
	}
	first := rankAPIKeyCandidates(candidates, 0, defaultAPIKeyPolicyConfig())[0]
	second := rankAPIKeyCandidates(candidates, 1, defaultAPIKeyPolicyConfig())[0]
	require.NotEqual(t, first, second)
	cfg := defaultAPIKeyPolicyConfig()
	require.Equal(t, 2, apiKeyLearningConcurrencyLimit(100, APIKeyScheduleHealth{}, true, cfg))
	require.Equal(t, 100, apiKeyLearningConcurrencyLimit(100, APIKeyScheduleHealth{}, false, cfg))
	require.Equal(t, 100, apiKeyLearningConcurrencyLimit(100, APIKeyScheduleHealth{Samples: 20}, true, cfg))
	require.Equal(t, 1, apiKeyLearningConcurrencyLimit(1, APIKeyScheduleHealth{}, true, cfg))
}

func TestAPIKeyPolicyCapsColdAccountConcurrencyDuringLearning(t *testing.T) {
	rate := 0.5
	cfg := &config.Config{}
	enableSmartPolicyForTest(cfg)
	store := newAPIKeyScheduleHealthStore(16)
	for i := 0; i < 30; i++ {
		store.ObserveAt(2, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
	}
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg, openaiAPIKeyScheduleHealth: store}}
	plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{
		Platform: PlatformOpenAI, RequestedModel: "model-a", UseUpstreamTokenCost: true,
	}, []*Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 100, RateMultiplier: &rate},
		{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 100, RateMultiplier: &rate},
	}, nil)
	var cold openAIAccountCandidateScore
	for _, candidate := range plan.selectionOrder {
		if candidate.account.ID == 1 {
			cold = candidate
		}
	}
	require.Equal(t, 2, cold.selectionConcurrencyLimit)
	cache := &upstreamCostTrackingConcurrencyCache{rejectAcquire: true}
	scheduler.service.concurrencyService = NewConcurrencyService(cache)
	_, _, err := scheduler.tryAcquireOpenAISelectionOrder(context.Background(), OpenAIAccountScheduleRequest{Platform: PlatformOpenAI}, []openAIAccountCandidateScore{cold})
	require.NoError(t, err)
	require.Equal(t, []int{2}, cache.limits(cold.account.ID))
}

func TestAPIKeyPolicyReordersAccountsOutsideLegacyTopKWhenEnabled(t *testing.T) {
	expensiveRate, cheapRate := 0.8, 0.25
	expensive := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &expensiveRate}
	cheap := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &cheapRate}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	enableSmartPolicyForTest(cfg)
	store := newAPIKeyScheduleHealthStore(16)
	for i := 0; i < 30; i++ {
		store.ObserveAt(expensive.ID, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
		store.ObserveAt(cheap.ID, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
	}
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{
		cfg: cfg, openaiAPIKeyScheduleHealth: store,
	}}
	plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{
		Platform: PlatformOpenAI, RequestedModel: "model-a", UseUpstreamTokenCost: true,
	}, []*Account{expensive, cheap}, nil)
	require.Len(t, plan.selectionOrder, 2)
	require.Equal(t, cheap.ID, plan.selectionOrder[0].account.ID)
	require.Equal(t, "healthy_low_cost", plan.selectionOrder[0].policyReason)

	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = false
	legacy := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{
		Platform: PlatformOpenAI, RequestedModel: "model-a", UseUpstreamTokenCost: true,
	}, []*Account{expensive, cheap}, nil)
	require.Equal(t, expensive.ID, legacy.selectionOrder[0].account.ID)
}

func TestAPIKeyPolicySeparatesResponseAndChatEndpointHealth(t *testing.T) {
	cheapRate, goodRate := 0.1, 0.8
	cheap := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &cheapRate}
	good := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &goodRate}
	store := newAPIKeyScheduleHealthStore(16)
	for i := 0; i < 30; i++ {
		store.ObserveAt(1, "model-a", "responses", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: 502}}, time.Now())
		store.ObserveAt(1, "model-a", "chat_completions", APIKeyScheduleOutcome{Success: true}, time.Now())
		store.ObserveAt(2, "model-a", "responses", APIKeyScheduleOutcome{Success: true}, time.Now())
		store.ObserveAt(2, "model-a", "chat_completions", APIKeyScheduleOutcome{Success: true}, time.Now())
	}
	cfg := &config.Config{}
	enableSmartPolicyForTest(cfg)
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg, openaiAPIKeyScheduleHealth: store}}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "model-a", Endpoint: "responses", UseUpstreamTokenCost: true}
	responses := scheduler.buildOpenAIAccountLoadPlan(context.Background(), req, []*Account{cheap, good}, nil)
	require.Equal(t, good.ID, responses.selectionOrder[0].account.ID)
	req.Endpoint = "chat_completions"
	chat := scheduler.buildOpenAIAccountLoadPlan(context.Background(), req, []*Account{cheap, good}, nil)
	require.Equal(t, cheap.ID, chat.selectionOrder[0].account.ID)
}

func TestAPIKeyPolicyFlagAloneKeepsLegacySchedulerUntilAdvancedSettingEnabled(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg}
	require.Nil(t, svc.getOpenAIAccountScheduler(context.Background()))
}

func TestAPIKeyPolicyMissingRolloutDefaultsToShadow(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg}
	require.Zero(t, svc.apiKeyPolicyRolloutPercent())
}

func TestAPIKeyPolicyConfigurationSupportsShadowRolloutAndModelTTFT(t *testing.T) {
	zero, maxError, nearCost := 0, 0.05, 2.0
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyRolloutPercent = &zero
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyMaxErrorRate = &maxError
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyNearCostPercent = &nearCost
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyTTFTLimitsMs = map[string]int{"reasoner": 25000}
	svc := &OpenAIGatewayService{cfg: cfg}
	policy := svc.apiKeyPolicyConfig()
	require.Equal(t, 0.05, policy.MaxErrorRate)
	require.Equal(t, 2.0, policy.NearCostPercent)
	require.Equal(t, 25000, policy.TTFTLimitByModel["reasoner"])
	require.False(t, intelligentAPIKeyRolloutEnabled(svc.apiKeyPolicyRolloutPercent(), 0))
	require.True(t, intelligentAPIKeyRolloutEnabled(25, 24))
	require.False(t, intelligentAPIKeyRolloutEnabled(25, 25))
}

func TestAPIKeyPolicyRolloutBucketIsStableWithoutSessionHash(t *testing.T) {
	req := OpenAIAccountScheduleRequest{APIKeyID: 42, GroupID: nil, RequestedModel: "model-a"}
	first := deriveIntelligentAPIKeyRolloutSeed(req)
	for i := 0; i < 100; i++ {
		require.Equal(t, first, deriveIntelligentAPIKeyRolloutSeed(req))
	}
}

func TestAPIKeyPolicyRolloutZeroKeepsExistingAccountOrder(t *testing.T) {
	zero := 0
	expensiveRate, cheapRate := 0.8, 0.25
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyEnabled = true
	cfg.Gateway.OpenAIScheduler.IntelligentAPIKeyRolloutPercent = &zero
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg}}
	plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{
		Platform: PlatformOpenAI, RequestedModel: "model-a", UseUpstreamTokenCost: true,
	}, []*Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &expensiveRate},
		{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &cheapRate},
	}, nil)
	require.Equal(t, int64(1), plan.selectionOrder[0].account.ID)
}

func TestAPIKeyPolicyModelTTFTOverrideAllowsExpectedSlowReasoner(t *testing.T) {
	cfg := defaultAPIKeyPolicyConfig()
	cfg.TTFTLimitByModel = map[string]int{"reasoner": 25000}
	healthy := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1000}
	reasoner := APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 16000}
	candidates := []APIKeyPolicyCandidate{
		{AccountID: 1, Model: "reasoner", CostKnown: true, CostMultiplier: 0.1, Health: reasoner},
		{AccountID: 2, Model: "reasoner", CostKnown: true, CostMultiplier: 0.8, Health: healthy},
	}
	require.Equal(t, []int64{1, 2}, rankAPIKeyCandidates(candidates, 42, cfg))
}

func TestAPIKeyPolicyOrderingIsTransitiveWhenTTFTIsMissing(t *testing.T) {
	cfg := defaultAPIKeyPolicyConfig()
	cfg.TTFTLimitByModel = map[string]int{"m": 20000}
	a := APIKeyPolicyCandidate{AccountID: 1, Model: "m", CostKnown: true, CostMultiplier: 1.00, Health: APIKeyScheduleHealth{Samples: 100, HasTTFT: true, TTFTP95Ms: 10000}}
	b := APIKeyPolicyCandidate{AccountID: 2, Model: "m", CostKnown: true, CostMultiplier: 1.02, Health: APIKeyScheduleHealth{Samples: 100, HasTTFT: true, TTFTP95Ms: 1000}}
	c := APIKeyPolicyCandidate{AccountID: 3, Model: "m", CostKnown: true, CostMultiplier: 1.01, Health: APIKeyScheduleHealth{Samples: 100}}
	for _, candidates := range [][]APIKeyPolicyCandidate{{a, b, c}, {b, c, a}, {c, a, b}} {
		require.Equal(t, []int64{2, 1, 3}, rankAPIKeyCandidates(candidates, 42, cfg))
	}
}

func BenchmarkAPIKeyPolicyRank3000(b *testing.B) {
	candidates := make([]APIKeyPolicyCandidate, 3000)
	for i := range candidates {
		candidates[i] = APIKeyPolicyCandidate{
			AccountID: int64(i + 1), CostKnown: true,
			CostMultiplier: float64(i%100+1) / 100,
			Health:         APIKeyScheduleHealth{Samples: 100, Successes: 100, HasTTFT: true, TTFTP95Ms: 1000 + i%8*500},
		}
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		order := rankAPIKeyCandidates(candidates, uint64(i), defaultAPIKeyPolicyConfig())
		if len(order) != len(candidates) {
			b.Fatalf("got %d candidates", len(order))
		}
	}
}

func BenchmarkAPIKeyPolicyLoadPlan3000(b *testing.B) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 7
	enableSmartPolicyForTest(cfg)
	store := newAPIKeyScheduleHealthStore(4096)
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg, openaiAPIKeyScheduleHealth: store}}
	accounts := make([]*Account, 3000)
	for i := range accounts {
		rate := float64(i%100+1) / 100
		accounts[i] = &Account{ID: int64(i + 1), Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &rate}
	}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "model-a", Endpoint: "responses", UseUpstreamTokenCost: true}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), req, accounts, nil)
		if len(plan.selectionOrder) != openAIAccountSelectionProbeLimit {
			b.Fatalf("got %d candidates", len(plan.selectionOrder))
		}
	}
}

func BenchmarkLegacyLoadPlan3000(b *testing.B) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 7
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg}}
	accounts := make([]*Account, 3000)
	for i := range accounts {
		rate := float64(i%100+1) / 100
		accounts[i] = &Account{ID: int64(i + 1), Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &rate}
	}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "model-a", Endpoint: "responses", UseUpstreamTokenCost: true}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), req, accounts, nil)
		if len(plan.selectionOrder) == 0 {
			b.Fatal("empty selection")
		}
	}
}
