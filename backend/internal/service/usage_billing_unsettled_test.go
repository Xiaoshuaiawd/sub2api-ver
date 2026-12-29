//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type insufficientSettlement struct {
	UsageBillingRepository
	receipt *UsageBillingCommand
}

func (f *insufficientSettlement) Apply(_ context.Context, c *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	// Repository normalizes charge source on fallback. Keep the original quote for reconciliation.
	c.SubscriptionID = nil
	c.SubscriptionCost = 0
	c.BalanceCost = c.HybridBalanceCostUSD
	return nil, ErrInsufficientBalance
}
func (f *insufficientSettlement) RecordUnsettledUsage(_ context.Context, c *UsageBillingCommand, reason string) error {
	f.receipt = c
	return nil
}
func TestUnfundedSettlementRetainsOriginalHybridCandidates(t *testing.T) {
	subID := int64(9)
	groupID := int64(11)
	params := &postUsageBillingParams{User: &User{ID: 1}, Account: &Account{ID: 2}, APIKey: &APIKey{ID: 5, GroupID: &groupID, Group: &Group{ID: groupID, SubscriptionType: SubscriptionTypeSubscriptionBalance}}, Subscription: &UserSubscription{ID: subID}, IsSubscriptionBill: true,
		Cost: &CostBreakdown{TotalCost: 1, ActualCost: 1}, HybridSplitPricing: true, HybridSubscriptionActualCost: 1, HybridBalanceActualCost: 2}
	repo := &insufficientSettlement{}
	applied, err := applyUsageBilling(context.Background(), "settlement-id", &UsageLog{SubscriptionID: &subID}, params, &billingDeps{}, repo)
	require.False(t, applied)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.NotNil(t, repo.receipt)
	require.Equal(t, subID, *repo.receipt.SubscriptionID)
	require.Equal(t, "settlement-id", repo.receipt.RequestID)
	require.Equal(t, 2.0, repo.receipt.HybridBalanceCostUSD)
	require.Equal(t, 1.0, repo.receipt.SubscriptionCost)
}
