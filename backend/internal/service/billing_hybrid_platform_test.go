//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestHybridEstimateRespectsWalletPlatformHeadroom(t *testing.T) {
	limit := 5.0
	cache := &fakeFullCache{entry: &UserPlatformQuotaCacheEntry{
		DailyUsageUSD: 4, DailyLimitUSD: &limit, DailyWindowStart: currentDayStart(), SchemaVersion: UserPlatformQuotaCacheSchemaV1,
	}}
	s := newServiceForPreflight(t, &fakeQuotaRepo{}, cache)
	require.NoError(t, s.checkUserPlatformQuotaAmount(context.Background(), 1, "openai", 1))
	require.ErrorIs(t, s.checkUserPlatformQuotaAmount(context.Background(), 1, "openai", 1.01), ErrUserPlatformDailyQuotaExhausted)
}

func TestCappedSubscriptionReservesQuotaBeforeWalletAndRejectsOvercommit(t *testing.T) {
	limit := 1.0
	key := &APIKey{User: &User{ID: 11}, Group: &Group{ID: 7, Platform: PlatformOpenAI, DailyLimitUSD: &limit, SubscriptionType: SubscriptionTypeSubscriptionBalance}}
	sub := &UserSubscription{ID: 45}
	cache := &fixedChargeCacheStub{balance: 0.5, sub: &SubscriptionCacheData{SubscriptionID: 45, Status: SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)}}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	s := NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(s.Stop)
	estimate := func(quota bool) (float64, bool) {
		if quota {
			return 0.75, true
		}
		return 0.5, true
	}
	first, err := s.ReserveHybridSubscription(context.Background(), key, sub, estimate)
	require.NoError(t, err)
	defer first.Release()
	require.NotNil(t, first)
	require.NotEmpty(t, cache.reserved["sub:45"])
	second, err := s.ReserveHybridSubscription(context.Background(), key, sub, estimate)
	require.NoError(t, err)
	defer second.Release()
	require.NotEmpty(t, cache.reserved["user:11"])
	third, err := s.ReserveHybridSubscription(context.Background(), key, sub, estimate)
	require.Error(t, err)
	require.Nil(t, third)
}

func TestStrictPlanInflightDoesNotAdmitBeyondCap(t *testing.T) {
	limit := 1.0
	key := &APIKey{User: &User{ID: 11}, Group: &Group{ID: 7, Platform: PlatformOpenAI, SubscriptionType: SubscriptionTypeSubscription}}
	planID := int64(5)
	sub := &UserSubscription{ID: 45, PlanID: &planID, DailyLimitUSD: &limit}
	cache := &fixedChargeCacheStub{balance: 200, sub: &SubscriptionCacheData{SubscriptionID: 45, Status: SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)}}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	s := NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(s.Stop)
	estimate := func(bool) (float64, bool) { return 0.75, true }
	first, err := s.ReserveHybridSubscription(context.Background(), key, sub, estimate)
	require.NoError(t, err)
	defer first.Release()
	_, err = s.ReserveHybridSubscription(context.Background(), key, sub, estimate)
	require.ErrorIs(t, err, ErrDailyLimitExceeded)
}

func TestHybridWalletFirstRequestMustFitBalance(t *testing.T) {
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	svc := NewBillingCacheService(&fixedChargeCacheStub{balance: 1}, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)
	group := &Group{SubscriptionType: SubscriptionTypeSubscriptionBalance}
	_, err := svc.ReserveInflight(context.Background(), &User{ID: 1}, group, nil, 2)
	require.ErrorIs(t, err, ErrInsufficientBalance)
}

func TestUserPlatformQuotaReservationsAreScopedToUser(t *testing.T) {
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	shared := &platformScopeCache{fixedChargeCacheStub: &fixedChargeCacheStub{}}
	svc := NewBillingCacheService(shared, nil, nil, nil, nil, nil, cfg, &fakeQuotaRepo{})
	t.Cleanup(svc.Stop)
	ctx := context.Background()
	first, err := svc.reserveUserPlatformQuota(ctx, nil, 1, PlatformOpenAI, 1)
	require.NoError(t, err)
	defer first.Release()
	second, err := svc.reserveUserPlatformQuota(ctx, nil, 2, PlatformOpenAI, 1)
	require.NoError(t, err)
	defer second.Release()
	_, err = svc.reserveUserPlatformQuota(ctx, nil, 1, PlatformOpenAI, 1)
	require.ErrorIs(t, err, ErrUserPlatformDailyQuotaExhausted)
}

type platformScopeCache struct{ *fixedChargeCacheStub }

func (*platformScopeCache) GetUserPlatformQuotaCache(context.Context, int64, string) (*UserPlatformQuotaCacheEntry, bool, error) {
	limit := 1.0
	return &UserPlatformQuotaCacheEntry{DailyLimitUSD: &limit, DailyWindowStart: currentDayStart(), SchemaVersion: UserPlatformQuotaCacheSchemaV1}, true, nil
}

type fallbackBarrierRepo struct {
	UsageBillingRepository
	checked chan error
	commit  chan struct{}
}

func (r *fallbackBarrierRepo) Apply(ctx context.Context, c *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	r.checked <- c.BalanceFallbackError
	select {
	case <-r.commit:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if c.BalanceFallbackError != nil {
		return nil, c.BalanceFallbackError
	}
	return &UsageBillingApplyResult{Applied: true, BillingType: BillingTypeBalance}, nil
}

type fallbackQuotaCache struct{ *fakeFullCache }

func (*fallbackQuotaCache) DeductUserBalance(context.Context, int64, float64) error { return nil }
func (c *fallbackQuotaCache) IncrUserPlatformQuotaUsageCache(_ context.Context, _ int64, _ string, cost float64, _ time.Duration, _ bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := *c.entry
	next.DailyUsageUSD += cost
	c.entry = &next
	return nil
}
func TestConcurrentHybridFallbackCannotExceedPlatformCap(t *testing.T) {
	limit := 1.0
	cache := &fallbackQuotaCache{&fakeFullCache{entry: &UserPlatformQuotaCacheEntry{DailyLimitUSD: &limit, DailyWindowStart: currentDayStart(), SchemaVersion: UserPlatformQuotaCacheSchemaV1}}}
	quotaRepo := &fakeQuotaRepo{}
	svc := newServiceForPreflight(t, quotaRepo, cache)
	deps := &billingDeps{billingCacheService: svc, userPlatformQuotaRepo: quotaRepo, deferredService: &DeferredService{}}
	repo := &fallbackBarrierRepo{checked: make(chan error, 2), commit: make(chan struct{})}
	done := make(chan error, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, id := range []string{"review-1", "review-2"} {
		go func() {
			groupID, subID := int64(7), int64(9)
			p := &postUsageBillingParams{
				User: &User{ID: 1}, Account: &Account{ID: 2}, APIKey: &APIKey{ID: 3, GroupID: &groupID, Group: &Group{ID: groupID, SubscriptionType: SubscriptionTypeSubscriptionBalance}},
				Cost: &CostBreakdown{TotalCost: 0.75, ActualCost: 0.75}, IsSubscriptionBill: true, Subscription: &UserSubscription{ID: subID},
				HybridSplitPricing: true, HybridSubscriptionActualCost: 0.75, HybridBalanceActualCost: 0.75, Platform: PlatformOpenAI,
			}
			_, err := applyUsageBilling(ctx, id, &UsageLog{SubscriptionID: &subID}, p, deps, repo)
			done <- err
		}()
	}
	<-repo.checked
	<-repo.checked
	close(repo.commit)
	first, second := <-done, <-done
	if first == nil {
		first, second = second, first
	}
	require.ErrorIs(t, first, ErrUserPlatformDailyQuotaExhausted)
	require.NoError(t, second)
	require.Equal(t, 0.75, cache.getEntry().DailyUsageUSD)
	require.Empty(t, svc.fallbackPending)
}
