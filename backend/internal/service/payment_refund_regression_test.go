//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestRefundConcurrentSpendAbortsBeforeGateway(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "concurrent-spend")
	wallet := &refundHoldWallet{balance: 100}
	provider := &pendingRefundProviderTestDouble{}
	defer replacePaymentProviderFactoryForTest(t, provider)()
	svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	wallet.balance = 25
	result, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.True(t, result.RequireForce)
	require.Zero(t, provider.refundCalls)
	require.Equal(t, 0, wallet.restoreCalls)
	require.Equal(t, OrderStatusCompleted, client.PaymentOrder.GetX(ctx, order.ID).Status)
}

func TestRefundRejectsAmountsThatCannotBeRecorded(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "refund-precision")
	svc := &PaymentService{entClient: client}
	for _, amount := range []float64{-1, 0.001, 100.01} {
		_, _, err := svc.PrepareRefund(ctx, order.ID, amount, "", false, false)
		require.Error(t, err)
	}
}

func TestRefundSubscriptionRejectsPartialAmount(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "partial-sub")
	client.PaymentOrder.UpdateOneID(order.ID).SetOrderType(payment.OrderTypeSubscription).ExecX(ctx)
	svc := &PaymentService{entClient: client}
	_, _, err := svc.PrepareRefund(ctx, order.ID, 25, "", true, false)
	require.Error(t, err)
}

func TestRefundSubscriptionPendingFailureRestoresExactExpiration(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "pending-sub")
	group := client.Group.Create().SetName("pending-sub").SaveX(ctx)
	now := time.Now()
	sub := client.UserSubscription.Create().SetUserID(order.UserID).SetGroupID(group.ID).SetStartsAt(now.Add(-time.Hour)).SetExpiresAt(now.Add(23 * time.Hour)).SetAssignedAt(now).SetStatus(SubscriptionStatusActive).SaveX(ctx)
	order = client.PaymentOrder.UpdateOneID(order.ID).SetOrderType(payment.OrderTypeSubscription).SetSubscriptionID(sub.ID).SetSubscriptionDays(1).SetSubscriptionGroupID(group.ID).SaveX(ctx)
	provider := &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusFailed}
	defer replacePaymentProviderFactoryForTest(t, provider)()
	repo := newSubscriptionUserSubRepoStub()
	repo.seed(&UserSubscription{ID: sub.ID, UserID: order.UserID, GroupID: group.ID, StartsAt: sub.StartsAt, ExpiresAt: sub.ExpiresAt, Status: sub.Status})
	svc := &PaymentService{entClient: client, subscriptionSvc: NewSubscriptionService(nil, repo, nil, client, nil), loadBalancer: &captureLoadBalancer{}}
	plan := &RefundPlan{Order: order, OrderID: order.ID, RefundAmount: 100, GatewayAmount: 100, DeductionType: payment.DeductionTypeSubscription, SubDaysToDeduct: 1, SubscriptionID: sub.ID}
	result, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Empty(t, client.UserSubscription.Query().AllX(ctx))
	deleted := time.Now()
	repo.byID[sub.ID].DeletedAt = &deleted
	result, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.False(t, result.Success)
	restored := client.UserSubscription.GetX(ctx, sub.ID)
	require.True(t, sub.ExpiresAt.Equal(restored.ExpiresAt))
}

func (m *mockUserRepo) RestoreRefundBalance(ctx context.Context, id int64, amount float64) error {
	return m.UpdateBalance(ctx, id, amount)
}

func TestRefundSwitchedSubscriptionRestoresPurchasedEntitlements(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "switch-sub")
	oldGroup := client.Group.Create().SetName("old-subscription-group").SaveX(ctx)
	newGroup := client.Group.Create().SetName("new-subscription-group").SaveX(ctx)
	now := time.Now()
	oldExpiry, newExpiry := now.Add(24*time.Hour), now.Add(48*time.Hour)
	oldPlan, newPlan := int64(1), int64(2)
	oldLimit, newLimit := 1.0, 2.0
	groups := []int64{oldGroup.ID, newGroup.ID}
	groupExpires := map[int64]time.Time{oldGroup.ID: oldExpiry}
	sub := client.UserSubscription.Create().SetUserID(order.UserID).SetGroupID(oldGroup.ID).SetGroupIds(groups).
		SetGroupExpiresAt(groupExpires).SetPlanID(newPlan).SetDailyLimitUsd(newLimit).SetDailyUsageUsd(0.8).
		SetStartsAt(now.Add(-time.Hour)).SetExpiresAt(newExpiry).SetAssignedAt(now).SetStatus(SubscriptionStatusActive).
		SetNotes(paymentSubscriptionOrderNote(order.ID)).SaveX(ctx)
	order = client.PaymentOrder.UpdateOneID(order.ID).SetOrderType(payment.OrderTypeSubscription).
		SetSubscriptionID(sub.ID).SetSubscriptionDays(1).SetSubscriptionGroupID(newGroup.ID).SaveX(ctx)
	after := UserSubscription{ID: sub.ID, UserID: order.UserID, GroupID: oldGroup.ID, GroupIDs: groups, GroupExpiresAt: groupExpires,
		PlanID: &newPlan, DailyLimitUSD: &newLimit, DailyUsageUSD: 0.8, StartsAt: sub.StartsAt, ExpiresAt: sub.ExpiresAt, Status: sub.Status, Notes: *sub.Notes}
	before := after
	before.GroupIDs = []int64{oldGroup.ID}
	before.GroupExpiresAt = nil
	before.ExpiresAt = oldExpiry
	before.PlanID = &oldPlan
	before.DailyLimitUSD = &oldLimit
	before.DailyUsageUSD = 0.3
	before.Notes = "previous purchase"
	detail, err := json.Marshal(purchaseSnapshot{Before: []UserSubscription{before}, After: []UserSubscription{after}})
	require.NoError(t, err)
	client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(order.ID, 10)).SetAction(subscriptionPurchaseSnapshotAction).
		SetDetail(string(detail)).SetOperator("system").ExecX(ctx)
	repo := newSubscriptionUserSubRepoStub()
	repo.seed(&after)
	defer replacePaymentProviderFactoryForTest(t, &successRefundProviderTestDouble{})()
	svc := &PaymentService{entClient: client, subscriptionSvc: NewSubscriptionService(nil, repo, nil, client, nil), loadBalancer: &captureLoadBalancer{}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	result, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.True(t, result.Success)
	restored := client.UserSubscription.GetX(ctx, sub.ID)
	require.Equal(t, []int64{oldGroup.ID}, restored.GroupIds)
	require.Empty(t, restored.GroupExpiresAt)
	require.True(t, oldExpiry.Equal(restored.ExpiresAt))
	require.Equal(t, oldPlan, *restored.PlanID)
	require.Equal(t, oldLimit, *restored.DailyLimitUsd)
	require.Equal(t, 0.8, restored.DailyUsageUsd)
}

type refundCallbackProvider struct {
	refundProviderTestDouble
	call func(context.Context) (*payment.RefundResponse, error)
}

func (p *refundCallbackProvider) Refund(ctx context.Context, _ payment.RefundRequest) (*payment.RefundResponse, error) {
	return p.call(ctx)
}

func TestRefundRetryUsesCurrentHold(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "review-stale-hold")
	client.PaymentOrder.UpdateOneID(order.ID).SetStatus(OrderStatusRefundFailed).ExecX(ctx)
	client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(order.ID, 10)).SetAction("REFUND_ROLLBACK_FAILED").
		SetDetail(`{"balanceDeducted":100,"refundAmount":100}`).SetOperator("admin").ExecX(ctx)
	wallet := &refundHoldWallet{}
	repo := wallet.repo(order.UserID)
	prov := &refundCallbackProvider{call: func(context.Context) (*payment.RefundResponse, error) {
		return &payment.RefundResponse{Status: payment.ProviderStatusFailed}, errors.New("gateway rejected refund")
	}}
	defer replacePaymentProviderFactoryForTest(t, prov)()
	svc := &PaymentService{entClient: client, userRepo: repo, loadBalancer: &captureLoadBalancer{}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "", true, true)
	require.NoError(t, err)
	require.Nil(t, early)
	first, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.False(t, first.Success)
	require.Equal(t, 100.0, wallet.balance)
	require.Equal(t, OrderStatusRefundFailed, client.PaymentOrder.GetX(ctx, order.ID).Status)
	repo.getByIDUser.Balance = wallet.balance
	prov.call = func(context.Context) (*payment.RefundResponse, error) {
		return &payment.RefundResponse{RefundID: "rf_ok", Status: payment.ProviderStatusSuccess}, nil
	}
	plan, early, err = svc.PrepareRefund(ctx, order.ID, 0, "", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	second, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.True(t, second.Success)
	require.Zero(t, wallet.balance, "confirmed refund must deduct again after the previous hold was returned")
}

func TestRefundAcceptedAfterRequestCancellationCanBeFinalized(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "review-cancel")
	wallet := &refundHoldWallet{balance: 100}
	prov := &refundCallbackProvider{call: func(context.Context) (*payment.RefundResponse, error) {
		cancel()
		return &payment.RefundResponse{RefundID: "rf_accepted_after_disconnect", Status: payment.ProviderStatusPending}, nil
	}}
	defer replacePaymentProviderFactoryForTest(t, prov)()
	svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	_, err = svc.ExecuteRefund(ctx, plan)
	current := client.PaymentOrder.GetX(context.Background(), order.ID)
	require.NoError(t, err)
	require.Zero(t, wallet.balance)
	require.Equal(t, OrderStatusRefundPending, current.Status)
	detail, err := latestRefundPendingDetail(context.Background(), svc.entClient, order.ID)
	require.NoError(t, err)
	require.Equal(t, "rf_accepted_after_disconnect", detail.RefundID)
	require.True(t, detail.DeductionHeld)
	prov2 := &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusSuccess}
	defer replacePaymentProviderFactoryForTest(t, prov2)()
	result, err := svc.QueryAndFinalizeRefund(context.Background(), order.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, 1, wallet.deductCalls)
	require.Zero(t, wallet.restoreCalls)
}

type delayedRefundQueryProvider struct {
	pendingRefundProviderTestDouble
	started, release chan struct{}
	lateStatus       string
}

func (p *delayedRefundQueryProvider) QueryRefund(ctx context.Context, req payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	select {
	case <-p.started:
	default:
		close(p.started)
		select {
		case <-p.release:
			return &payment.RefundResponse{Status: p.lateStatus, RefundID: req.RefundID}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &payment.RefundResponse{Status: payment.ProviderStatusFailed, RefundID: req.RefundID}, nil
}
func TestRefundLateQueryCannotFinalizeAnotherAttempt(t *testing.T) {
	for _, status := range []string{payment.ProviderStatusFailed, payment.ProviderStatusSuccess} {
		t.Run(status, func(t *testing.T) { verifyLateRefundQuery(t, status) })
	}
}

func verifyLateRefundQuery(t *testing.T, status string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "stale-finalizer")
	wallet := &refundHoldWallet{balance: 100}
	prov := &delayedRefundQueryProvider{lateStatus: status, started: make(chan struct{}), release: make(chan struct{})}
	defer replacePaymentProviderFactoryForTest(t, prov)()
	svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
	start := func(amount float64) {
		plan, early, err := svc.PrepareRefund(ctx, order.ID, amount, "", false, true)
		require.NoError(t, err)
		require.Nil(t, early)
		_, err = svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.Equal(t, OrderStatusRefundPending, client.PaymentOrder.GetX(ctx, order.ID).Status)
	}
	start(100)
	done := make(chan error, 1)
	go func() {
		_, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
		done <- err
	}()
	select {
	case <-prov.started:
	case <-time.After(time.Second):
		t.Fatal("query did not reach gateway")
	}
	_, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, 100.0, wallet.balance)
	start(40)
	require.Equal(t, 60.0, wallet.balance)
	close(prov.release)
	err = <-done
	require.Error(t, err)
	require.Equal(t, OrderStatusRefundPending, client.PaymentOrder.GetX(ctx, order.ID).Status)
	require.Equal(t, 60.0, wallet.balance)
	require.Equal(t, 1, wallet.restoreCalls)
}

func TestRefundTimeoutRetainsDeductionUntilVerified(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "gateway-timeout")
	wallet := &refundHoldWallet{balance: 100}
	prov := &refundCallbackProvider{call: func(context.Context) (*payment.RefundResponse, error) {
		return nil, context.DeadlineExceeded
	}}
	defer replacePaymentProviderFactoryForTest(t, prov)()
	svc := &PaymentService{entClient: client, userRepo: wallet.repo(order.UserID), loadBalancer: &captureLoadBalancer{}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 0, "", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	res, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Zero(t, wallet.balance)
	require.Equal(t, OrderStatusRefundPending, client.PaymentOrder.GetX(ctx, order.ID).Status)
	_, _, err = svc.PrepareRefund(ctx, order.ID, 0, "", true, true)
	require.Error(t, err)
	for _, response := range []*payment.RefundResponse{nil, {Status: "unknown"}} {
		restore := replacePaymentProviderFactoryForTest(t, &refundQueryProviderTestDouble{refundResponse: response})
		_, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
		restore()
		require.Error(t, err)
		require.Equal(t, OrderStatusRefundPending, client.PaymentOrder.GetX(ctx, order.ID).Status)
		require.Zero(t, wallet.balance)
	}
	defer replacePaymentProviderFactoryForTest(t, &pendingRefundProviderTestDouble{queryStatus: payment.ProviderStatusSuccess})()
	res, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Equal(t, 1, wallet.deductCalls)
	require.Zero(t, wallet.restoreCalls)
}
