package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/payment"
)

const subscriptionPurchaseSnapshotAction = "SUBSCRIPTION_PURCHASE_SNAPSHOT"

type purchaseSnapshot struct {
	Before []UserSubscription `json:"before"`
	After  []UserSubscription `json:"after"`
}

func paymentSubscriptionPurchaseSnapshot(ctx context.Context, client *dbent.Client, orderID int64) (before, after []UserSubscription, found bool, err error) {
	entry, err := client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(orderID, 10)),
		paymentauditlog.ActionEQ(subscriptionPurchaseSnapshotAction),
	).Only(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	var change purchaseSnapshot
	if err := json.Unmarshal([]byte(entry.Detail), &change); err != nil {
		return nil, nil, false, err
	}
	if len(change.After) != 1 || change.After[0].ID <= 0 {
		return nil, nil, false, fmt.Errorf("invalid subscription snapshot for order %d", orderID)
	}
	return change.Before, change.After, true, nil
}

// Capture only the subscription being purchased. Do not include loaded edges
// (user data and unrelated account information must not enter payment logs).
func snapshotEntitlement(sub UserSubscription) UserSubscription {
	sub.Group, sub.User, sub.AssignedByUser = nil, nil, nil
	return sub
}

func (s *SubscriptionService) assignOrderSubscription(ctx context.Context, orderID int64, input *AssignSubscriptionInput, mode SubscriptionRenewalMode) (*UserSubscription, bool, error) {
	tx := dbent.TxFromContext(ctx)
	if tx == nil {
		return nil, false, fmt.Errorf("paid assignment requires an order transaction")
	}
	// Refund compensation must restore the exact bundle that was removed.
	// Both purchase channels and the refund path hold the same per-user lock.
	pending, err := tx.Client().PaymentOrder.Query().Where(
		paymentorder.UserIDEQ(input.UserID), paymentorder.OrderTypeEQ(payment.OrderTypeSubscription),
		paymentorder.StatusIn(OrderStatusRefunding, OrderStatusRefundPending),
	).Exist(ctx)
	if err != nil {
		return nil, false, err
	}
	if pending {
		return nil, false, fmt.Errorf("subscription refund in progress")
	}
	var history purchaseSnapshot
	input.capturePrevious = func(sub *UserSubscription) error {
		locked, err := s.userSubRepo.GetByIDForUpdate(ctx, sub.ID)
		if err != nil {
			return err
		}
		history.Before = append(history.Before, snapshotEntitlement(*locked))
		return nil
	}
	assigned, renewed, err := s.assignOrRenewPaidSubscription(ctx, input, mode, true)
	if err != nil {
		return nil, false, err
	}
	history.After = []UserSubscription{snapshotEntitlement(*assigned)}
	detail, err := json.Marshal(history)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Client().PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(orderID, 10)).
		SetAction(subscriptionPurchaseSnapshotAction).SetDetail(string(detail)).SetOperator("system").Exec(ctx); err != nil {
		return nil, false, fmt.Errorf("snapshot paid subscription: %w", err)
	}
	return assigned, renewed, nil
}
