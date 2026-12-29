package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// A refund can replace an entire row (restart) or restore a prior plan in
// place (extension). Keep the exact inverse, including absolute timestamps,
// for a rejected or pending gateway attempt.
type refundSubscriptionChange struct {
	Original    UserSubscription
	Replacement *UserSubscription
}

func (s *PaymentService) invalidateRefundSubscription(p *RefundPlan) {
	if p.subscriptionUndo == nil {
		return
	}
	ids := p.subscriptionUndo.Original.AccessibleGroupIDs()
	if sub := p.subscriptionUndo.Replacement; sub != nil {
		ids = append(ids, sub.AccessibleGroupIDs()...)
	}
	if err := s.invalidatePaymentSubscriptionGroupCaches(p.Order.UserID, ids); err != nil {
		slog.Error("invalidate refund subscription caches", "orderID", p.OrderID, "error", err)
	}
}

func (s *PaymentService) changeRefundSubscription(ctx context.Context, p *RefundPlan, restore bool) error {
	tx := dbent.TxFromContext(ctx)
	if tx == nil {
		own, err := s.entClient.Tx(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = own.Rollback() }()
		if err := s.changeRefundSubscription(dbent.NewTxContext(ctx, own), p, restore); err != nil {
			return err
		}
		return own.Commit()
	}
	client := tx.Client()
	if err := lockPaidSubscriptions(ctx, client, p.Order.UserID); err != nil {
		return err
	}
	if restore {
		if p.subscriptionUndo == nil {
			return errors.New("subscription refund lacks an undo record")
		}
		return s.reverseSubscriptionChange(ctx, client, p)
	}

	before, after, found, err := paymentSubscriptionPurchaseSnapshot(ctx, client, p.OrderID)
	if err != nil {
		return err
	}
	current, err := s.lockRefundSubscription(ctx, client, p.Order.UserID, p.SubscriptionID)
	if err != nil {
		return err
	}
	if current.DeletedAt != nil {
		return ErrSubscriptionNotFound
	}
	change := &refundSubscriptionChange{Original: *current}
	if found {
		if !sameRefundTerm(*current, after[0]) {
			return refundTermChanged()
		}
		for i := range before {
			prior := &before[i]
			if prior.ID == current.ID || prior.ExpiresAt.After(after[0].StartsAt) {
				if change.Replacement != nil {
					return refundTermChanged()
				}
				if prior.ID != current.ID {
					old, err := s.lockRefundSubscription(ctx, client, p.Order.UserID, prior.ID)
					if err != nil {
						return err
					}
					if old.DeletedAt == nil || !old.ExpiresAt.Equal(prior.ExpiresAt) {
						return refundTermChanged()
					}
				} else if prior.Status == SubscriptionStatusActive && prior.ExpiresAt.After(current.StartsAt) {
					carryRefundUsage(prior, current)
				}
				change.Replacement = prior
			}
		}
	} else {
		// An older order can only be subtracted from the same ledger if
		// no other purchase has changed the plan since that assignment.
		if strings.Count(current.Notes, "payment order ") > 1 || strings.Contains(current.Notes, "payment order ") && !hasPaymentSubscriptionOrderNote(current.Notes, paymentSubscriptionOrderNote(p.OrderID)) {
			return refundTermChanged()
		}
		prior := *current
		prior.ExpiresAt = prior.ExpiresAt.AddDate(0, 0, -p.SubDaysToDeduct)
		if prior.ExpiresAt.After(time.Now()) {
			change.Replacement = &prior
		}
	}
	p.subscriptionUndo = change
	return applyRefundTerm(ctx, client, change.Original, change.Replacement)
}

func (s *PaymentService) lockRefundSubscription(ctx context.Context, client *dbent.Client, userID, id int64) (*UserSubscription, error) {
	query := client.UserSubscription.Query().Where(usersubscription.IDEQ(id), usersubscription.UserIDEQ(userID))
	if paymentAuditDialect(client) == dialect.Postgres {
		query.ForUpdate()
	}
	if _, err := query.Only(mixins.SkipSoftDelete(ctx)); err != nil {
		return nil, err
	}
	row, err := s.subscriptionSvc.userSubRepo.GetByIDIncludeDeleted(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.UserID != userID {
		return nil, ErrSubscriptionNotFound
	}
	clean := snapshotEntitlement(*row)
	return &clean, nil
}

func refundTermChanged() error {
	return infraerrors.Conflict("SUBSCRIPTION_CHANGED", "subscription changed since purchase; refund newer orders first")
}

func sameRefundTerm(current, expected UserSubscription) bool {
	return current.ID == expected.ID && current.UserID == expected.UserID && current.GroupID == expected.GroupID &&
		current.Notes == expected.Notes && current.Status == expected.Status &&
		current.StartsAt.Equal(expected.StartsAt) && current.ExpiresAt.Equal(expected.ExpiresAt) &&
		slices.Equal(current.GroupIDs, expected.GroupIDs) &&
		maps.EqualFunc(current.GroupExpiresAt, expected.GroupExpiresAt, time.Time.Equal)
}

func carryRefundUsage(target, source *UserSubscription) {
	target.DailyUsageUSD, target.DailyWindowStart = source.DailyUsageUSD, source.DailyWindowStart
	target.WeeklyUsageUSD, target.WeeklyWindowStart = source.WeeklyUsageUSD, source.WeeklyWindowStart
	target.MonthlyUsageUSD, target.MonthlyWindowStart = source.MonthlyUsageUSD, source.MonthlyWindowStart
}

func (s *PaymentService) reverseSubscriptionChange(ctx context.Context, client *dbent.Client, p *RefundPlan) error {
	undo := p.subscriptionUndo
	original := undo.Original
	if original.UserID != p.Order.UserID || original.ID != p.SubscriptionID {
		return refundTermChanged()
	}
	held, err := s.lockRefundSubscription(ctx, client, p.Order.UserID, original.ID)
	if err != nil {
		return err
	}
	if undo.Replacement == nil || undo.Replacement.ID != original.ID {
		if held.DeletedAt == nil || !sameRefundTerm(*held, original) {
			return refundTermChanged()
		}
		if undo.Replacement == nil {
			return saveRefundTerm(ctx, client, original)
		}
	}
	current, err := s.lockRefundSubscription(ctx, client, p.Order.UserID, undo.Replacement.ID)
	if err != nil {
		return err
	}
	if current.DeletedAt != nil || !sameRefundTerm(*current, *undo.Replacement) {
		return refundTermChanged()
	}
	if current.ID == original.ID {
		carryRefundUsage(&original, current)
	}
	return applyRefundTerm(ctx, client, *current, &original)
}

func applyRefundTerm(ctx context.Context, client *dbent.Client, from UserSubscription, to *UserSubscription) error {
	if to == nil || from.ID != to.ID {
		if err := client.UserSubscription.UpdateOneID(from.ID).SetDeletedAt(time.Now()).Exec(ctx); err != nil {
			return fmt.Errorf("hold subscription: %w", err)
		}
	}
	if to == nil {
		return nil
	}
	return saveRefundTerm(ctx, client, *to)
}

func saveRefundTerm(ctx context.Context, client *dbent.Client, sub UserSubscription) error {
	if sub.GroupExpiresAt == nil {
		sub.GroupExpiresAt = map[int64]time.Time{}
	}
	if sub.GroupIDs == nil {
		sub.GroupIDs = []int64{}
	}
	return client.UserSubscription.UpdateOneID(sub.ID).
		ClearDeletedAt().SetGroupID(sub.GroupID).SetGroupIds(sub.GroupIDs).SetGroupExpiresAt(sub.GroupExpiresAt).
		SetStartsAt(sub.StartsAt).SetExpiresAt(sub.ExpiresAt).SetStatus(sub.Status).SetNotes(sub.Notes).
		ClearPlanID().SetNillablePlanID(sub.PlanID).
		ClearDailyLimitUsd().SetNillableDailyLimitUsd(sub.DailyLimitUSD).
		ClearWeeklyLimitUsd().SetNillableWeeklyLimitUsd(sub.WeeklyLimitUSD).
		ClearMonthlyLimitUsd().SetNillableMonthlyLimitUsd(sub.MonthlyLimitUSD).
		ClearPendingPlanID().SetNillablePendingPlanID(sub.PendingPlanID).
		ClearPendingDailyLimitUsd().SetNillablePendingDailyLimitUsd(sub.PendingDailyLimitUSD).
		ClearPendingWeeklyLimitUsd().SetNillablePendingWeeklyLimitUsd(sub.PendingWeeklyLimitUSD).
		ClearPendingMonthlyLimitUsd().SetNillablePendingMonthlyLimitUsd(sub.PendingMonthlyLimitUSD).
		ClearDailyWindowStart().SetNillableDailyWindowStart(sub.DailyWindowStart).SetDailyUsageUsd(sub.DailyUsageUSD).
		ClearWeeklyWindowStart().SetNillableWeeklyWindowStart(sub.WeeklyWindowStart).SetWeeklyUsageUsd(sub.WeeklyUsageUSD).
		ClearMonthlyWindowStart().SetNillableMonthlyWindowStart(sub.MonthlyWindowStart).SetMonthlyUsageUsd(sub.MonthlyUsageUSD).
		Exec(mixins.SkipSoftDelete(ctx))
}
