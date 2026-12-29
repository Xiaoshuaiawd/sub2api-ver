package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
)

func (s *PaymentService) restoreRefundBalance(ctx context.Context, id int64, amount float64) error {
	repo, ok := s.userRepo.(interface {
		RestoreRefundBalance(context.Context, int64, float64) error
	})
	if !ok {
		return errors.New("repository cannot restore a held refund balance")
	}
	return repo.RestoreRefundBalance(ctx, id, amount)
}

// A partial debit on an unforced refund must never be visible to another
// transaction. The repository participates in this transaction via ctx.
func (s *PaymentService) holdRefundBalance(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	deducted, err := s.deductAvailableBalance(dbent.NewTxContext(ctx, tx), p.Order.UserID, p.BalanceToDeduct)
	if err != nil {
		return nil, fmt.Errorf("deduction: %w", err)
	}
	if !p.Force && math.Abs(deducted-p.RefundAmount) > 1e-8 {
		return &RefundResult{Warning: "user balance changed, use force", RequireForce: true}, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	p.BalanceToDeduct = deducted
	return nil, nil
}

// PostgreSQL has a unique (order_id, action) index. Preserve prior attempts
// with their own audit IDs so a retry can record its actual pending hold.
func (s *PaymentService) prepareRefundRetry(ctx context.Context, p *RefundPlan) error {
	if p.Order.Status != OrderStatusRefundFailed {
		return nil
	}
	entries, err := s.entClient.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(p.OrderID, 10)),
		paymentauditlog.ActionIn("REFUND_PENDING", "REFUND_FAILED", "REFUND_ROLLBACK_FAILED"),
	).All(ctx)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Action == "REFUND_ROLLBACK_FAILED" {
			var held refundPendingAuditDetail
			if err := json.Unmarshal([]byte(entry.Detail), &held); err != nil {
				return err
			}
			if held.BalanceDeducted > 0 {
				held.DeductionType = payment.DeductionTypeBalance
			} else if held.SubscriptionUndo != nil {
				held.DeductionType = payment.DeductionTypeSubscription
			} else {
				return errors.New("unresolved refund deduction requires manual reconciliation")
			}
			if held.RefundAmount > 0 && held.RefundAmount != p.RefundAmount {
				return errors.New("refund amount differs from held deduction")
			}
			held.applyTo(p)
		}
	}
	for _, entry := range entries {
		if entry.Action == "REFUND_ROLLBACK_FAILED" {
			continue
		}
		if err := s.entClient.PaymentAuditLog.UpdateOneID(entry.ID).SetAction(fmt.Sprintf("%s_%d", entry.Action, entry.ID)).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Only an outstanding hold can be reused by the next refund attempt. Retire
// its marker in the same transaction that releases or consumes the deduction.
func archiveRefundHold(ctx context.Context, client *dbent.Client, orderID int64) error {
	entry, err := client.PaymentAuditLog.Query().Where(
		paymentauditlog.OrderIDEQ(strconv.FormatInt(orderID, 10)),
		paymentauditlog.ActionEQ("REFUND_ROLLBACK_FAILED"),
	).Only(ctx)
	if dbent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return client.PaymentAuditLog.UpdateOneID(entry.ID).SetAction(fmt.Sprintf("%s_%d", entry.Action, entry.ID)).Exec(ctx)
}
