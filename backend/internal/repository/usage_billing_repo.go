package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type usageBillingRepository struct {
	db *sql.DB
}

func NewUsageBillingRepository(_ *dbent.Client, sqlDB *sql.DB) service.UsageBillingBatchRepository {
	return &usageBillingRepository{db: sqlDB}
}

func (*usageBillingRepository) SettlesPlatformQuota() bool { return true }

func (r *usageBillingRepository) Apply(ctx context.Context, cmd *service.UsageBillingCommand) (_ *service.UsageBillingApplyResult, err error) {
	if cmd == nil {
		return &service.UsageBillingApplyResult{}, nil
	}
	if r == nil || r.db == nil {
		return nil, errors.New("usage billing repository db is nil")
	}

	cmd.Normalize()
	if cmd.RequestID == "" {
		return nil, service.ErrUsageBillingRequestIDRequired
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	applied, err := r.claimUsageBillingKey(ctx, tx, cmd)
	if err != nil {
		return nil, err
	}
	if !applied {
		if cmd.HybridGroupID > 0 {
			return loadHybridBillingOutcome(ctx, tx, cmd.RequestID, cmd.APIKeyID)
		}
		return &service.UsageBillingApplyResult{Applied: false}, nil
	}

	result := &service.UsageBillingApplyResult{Applied: true}
	// Funding selection changes the effective costs. A rolled-back attempt must
	// leave the caller's subscription candidate available to the next retry.
	settled := *cmd
	if err := r.applyUsageBillingEffects(ctx, tx, &settled, result); err != nil {
		return nil, err
	}

	if cmd.HybridGroupID > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE usage_billing_dedup SET billing_type = $1, subscription_id = $2
			WHERE request_id = $3 AND api_key_id = $4
		`, result.BillingType, result.SubscriptionID, cmd.RequestID, cmd.APIKeyID); err != nil {
			return nil, err
		}
	}
	if err := recordSettledShortfalls(ctx, tx, settled.UserID, []*service.UsageBillingCommand{&settled}, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	tx = nil
	return result, nil
}

func (r *usageBillingRepository) claimUsageBillingKey(ctx context.Context, tx *sql.Tx, cmd *service.UsageBillingCommand) (bool, error) {
	return r.claimUsageBillingRequest(ctx, tx, cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint)
}

func (r *usageBillingRepository) claimUsageBillingRequest(ctx context.Context, tx *sql.Tx, requestID string, apiKeyID int64, requestFingerprint string) (bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO usage_billing_dedup (request_id, api_key_id, request_fingerprint)
		VALUES ($1, $2, $3)
		ON CONFLICT (request_id, api_key_id) DO NOTHING
		RETURNING id
	`, requestID, apiKeyID, requestFingerprint).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		var existingFingerprint string
		if err := tx.QueryRowContext(ctx, `
			SELECT request_fingerprint
			FROM usage_billing_dedup
			WHERE request_id = $1 AND api_key_id = $2
		`, requestID, apiKeyID).Scan(&existingFingerprint); err != nil {
			return false, err
		}
		if strings.TrimSpace(existingFingerprint) != strings.TrimSpace(requestFingerprint) {
			return false, service.ErrUsageBillingRequestConflict
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var archivedFingerprint string
	err = tx.QueryRowContext(ctx, `
		SELECT request_fingerprint
		FROM usage_billing_dedup_archive
		WHERE request_id = $1 AND api_key_id = $2
	`, requestID, apiKeyID).Scan(&archivedFingerprint)
	if err == nil {
		if strings.TrimSpace(archivedFingerprint) != strings.TrimSpace(requestFingerprint) {
			return false, service.ErrUsageBillingRequestConflict
		}
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return true, nil
}

func (r *usageBillingRepository) ReserveBatchImageBalance(ctx context.Context, cmd *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	return r.applyBatchImageBalanceHold(ctx, cmd, reserveUsageBillingBatchImageBalance)
}

func (r *usageBillingRepository) CaptureBatchImageBalance(ctx context.Context, cmd *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	return r.applyBatchImageBalanceHold(ctx, cmd, captureUsageBillingBatchImageBalance)
}

func (r *usageBillingRepository) ReleaseBatchImageBalance(ctx context.Context, cmd *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	return r.applyBatchImageBalanceHold(ctx, cmd, releaseUsageBillingBatchImageBalance)
}

func (r *usageBillingRepository) applyBatchImageBalanceHold(
	ctx context.Context,
	cmd *service.BatchImageBalanceHoldCommand,
	apply func(context.Context, *sql.Tx, *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error),
) (_ *service.BatchImageBalanceHoldResult, err error) {
	if cmd == nil {
		return &service.BatchImageBalanceHoldResult{}, nil
	}
	if r == nil || r.db == nil {
		return nil, errors.New("usage billing repository db is nil")
	}
	cmd.Normalize()
	if cmd.RequestID == "" {
		return nil, service.ErrUsageBillingRequestIDRequired
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	applied, err := r.claimUsageBillingRequest(ctx, tx, cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint)
	if err != nil {
		return nil, err
	}
	if !applied {
		return &service.BatchImageBalanceHoldResult{Applied: false}, nil
	}

	result, err := apply(ctx, tx, cmd)
	if err != nil {
		return nil, err
	}
	if result == nil {
		result = &service.BatchImageBalanceHoldResult{}
	}
	result.Applied = true

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	tx = nil
	return result, nil
}

func (r *usageBillingRepository) applyUsageBillingEffects(ctx context.Context, tx *sql.Tx, cmd *service.UsageBillingCommand, result *service.UsageBillingApplyResult) error {
	selectedSubscriptionID := cmd.SubscriptionID
	if cmd.HybridGroupID > 0 {
		if err := settleHybridFunding(ctx, tx, cmd, result); err != nil {
			return err
		}
	} else if cmd.SubscriptionCost > 0 && cmd.SubscriptionID != nil {
		if err := incrementUsageBillingSubscription(ctx, tx, *cmd.SubscriptionID, cmd.SubscriptionCost, cmd.SubscriptionGroupID); err != nil {
			return err
		}
	}

	// Keep cache targets in the committed receipt. In a hybrid request the
	// subscription may have rolled even if the wallet ultimately paid.
	if selectedSubscriptionID != nil && (cmd.SubscriptionCost > 0 || result.SubscriptionWindowReset) {
		groupIDs, err := usageBillingSubscriptionGroupIDs(ctx, tx, *selectedSubscriptionID)
		if err != nil {
			return err
		}
		result.SubscriptionCacheGroupIDs = groupIDs
	}

	if cmd.BalanceCost > 0 {
		if cmd.HybridGroupID > 0 {
			// Quota-first admission can happen even with a negative wallet.
			// The wallet fallback must be fully funded when the debit runs.
			newBalance, err := deductFundedUsageBillingBalance(ctx, tx, cmd.UserID, cmd.BalanceCost)
			if err != nil {
				return err
			}
			result.NewBalance = &newBalance
		} else {
			newBalance, sufficient, err := deductUsageBillingBalance(ctx, tx, cmd.UserID, cmd.BalanceCost)
			if err != nil {
				return err
			}
			result.NewBalance = &newBalance
			result.BalanceOverdrafted = !sufficient
		}
		if cmd.QuotaPlatform != "" {
			if err := chargeUsageBillingPlatformQuota(ctx, tx, cmd.UserID, cmd.QuotaPlatform, cmd.BalanceCost); err != nil {
				return err
			}
			result.PlatformQuotaSettled = true
		}
	}

	// Key 已不存在时跳过其自身的额度/限速计数，其余结算项不受影响。
	if cmd.APIKeyQuotaCost > 0 {
		exhausted, err := incrementUsageBillingAPIKeyQuota(ctx, tx, cmd.APIKeyID, cmd.APIKeyQuotaCost)
		if err != nil && !errors.Is(err, service.ErrAPIKeyNotFound) {
			return err
		}
		result.APIKeyQuotaExhausted = exhausted
	}

	if cmd.APIKeyRateLimitCost > 0 {
		if err := incrementUsageBillingAPIKeyRateLimit(ctx, tx, cmd.APIKeyID, cmd.APIKeyRateLimitCost); err != nil && !errors.Is(err, service.ErrAPIKeyNotFound) {
			return err
		}
	}

	// 账号已不存在时跳过其配额计数，其余结算项不受影响。
	if cmd.AccountQuotaCost > 0 && service.AccountTypeSupportsQuota(cmd.AccountType) {
		quotaState, err := incrementUsageBillingAccountQuota(ctx, tx, cmd.AccountID, cmd.AccountQuotaCost, cmd.AccountQuotaHasDailyLimit, cmd.AccountQuotaHasWeeklyLimit)
		if err != nil && !errors.Is(err, service.ErrAccountNotFound) {
			return err
		}
		result.QuotaState = quotaState
	}

	return nil
}

func usageBillingSubscriptionGroupIDs(ctx context.Context, tx *sql.Tx, subscriptionID int64) ([]int64, error) {
	var primary int64
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT group_id, group_ids FROM user_subscriptions WHERE id = $1`, subscriptionID).
		Scan(&primary, &raw); err != nil {
		return nil, err
	}
	var ids []int64
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &ids); err != nil {
			return nil, fmt.Errorf("decode subscription cache groups: %w", err)
		}
	}
	if !slices.Contains(ids, primary) {
		ids = append(ids, primary)
	}
	return ids, nil
}

func loadHybridBillingOutcome(ctx context.Context, tx *sql.Tx, requestID string, apiKeyID int64) (*service.UsageBillingApplyResult, error) {
	// An archived replay temporarily inserts a new, still-uncommitted hot
	// dedup row while checking the archive. Prefer the committed cold result.
	for _, table := range []string{"usage_billing_dedup_archive", "usage_billing_dedup"} {
		var billingType, subscriptionID sql.NullInt64
		query := `SELECT billing_type, subscription_id FROM ` + table + ` WHERE request_id = $1 AND api_key_id = $2`
		err := tx.QueryRowContext(ctx, query, requestID, apiKeyID).Scan(&billingType, &subscriptionID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !billingType.Valid {
			return nil, fmt.Errorf("hybrid billing source missing for request %s", requestID)
		}
		result := &service.UsageBillingApplyResult{Applied: false, BillingType: int8(billingType.Int64)}
		if subscriptionID.Valid {
			id := subscriptionID.Int64
			result.SubscriptionID = &id
		}
		return result, nil
	}
	return nil, fmt.Errorf("hybrid billing record missing for request %s", requestID)
}

func settleHybridFunding(ctx context.Context, tx *sql.Tx, cmd *service.UsageBillingCommand, result *service.UsageBillingApplyResult) error {
	// A free request still records one source, matching the admission decision.
	if cmd.HybridSubscriptionCostUSD <= 0 && cmd.HybridBalanceCostUSD <= 0 {
		if cmd.SubscriptionID != nil {
			result.BillingType = service.BillingTypeSubscription
			result.SubscriptionID = cmd.SubscriptionID
			setHybridFundingCost(cmd, true)
		} else {
			result.BillingType = service.BillingTypeBalance
			result.SubscriptionID = nil
			setHybridFundingCost(cmd, false)
		}
		return nil
	}

	if cmd.SubscriptionID != nil {
		// Lock the group so an admin limit/type edit cannot change the joined
		// limit row between the guarded debit and commit. Concurrent bills use
		// compatible SHARE locks; the subscription row serializes their debits.
		var groupID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM groups WHERE id = $1 AND deleted_at IS NULL FOR SHARE`, cmd.HybridGroupID).Scan(&groupID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			var status string
			var startsAt, expiresAt time.Time
			var dailyWindow, weeklyWindow, monthlyWindow sql.NullTime
			lookupErr := tx.QueryRowContext(ctx, `
				SELECT status, starts_at, expires_at,
				       daily_window_start, weekly_window_start, monthly_window_start
				FROM user_subscriptions
				WHERE id = $1 AND user_id = $2
				  AND (group_id = $3 OR group_ids @> jsonb_build_array($3)) AND deleted_at IS NULL
				  AND COALESCE((group_expires_at ->> ($3::bigint)::text)::timestamptz, 'infinity'::timestamptz) > NOW()
				FOR UPDATE
			`, *cmd.SubscriptionID, cmd.UserID, cmd.HybridGroupID).Scan(
				&status, &startsAt, &expiresAt, &dailyWindow, &weeklyWindow, &monthlyWindow,
			)
			if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
				return lookupErr
			}
			if lookupErr == nil && status == service.SubscriptionStatusSuspended {
				return service.ErrSubscriptionSuspended
			}
			now := time.Now()
			if lookupErr == nil && status == service.SubscriptionStatusActive &&
				!now.Before(startsAt) && now.Before(expiresAt) {
				subscription := &service.UserSubscription{StartsAt: startsAt, ExpiresAt: expiresAt}
				if dailyWindow.Valid {
					subscription.DailyWindowStart = &dailyWindow.Time
				}
				if weeklyWindow.Valid {
					subscription.WeeklyWindowStart = &weeklyWindow.Time
				}
				if monthlyWindow.Valid {
					subscription.MonthlyWindowStart = &monthlyWindow.Time
				}
				dailyReset, weeklyReset, monthlyReset := subscription.WindowResetStartsAt(now)
				if dailyReset != nil || weeklyReset != nil || monthlyReset != nil {
					var dailyStart, weeklyStart, monthlyStart any
					if dailyReset != nil {
						dailyStart = *dailyReset
					}
					if weeklyReset != nil {
						weeklyStart = *weeklyReset
					}
					if monthlyReset != nil {
						monthlyStart = *monthlyReset
					}
					if _, resetErr := tx.ExecContext(ctx, `
						UPDATE user_subscriptions
						SET daily_usage_usd = CASE WHEN $1::timestamptz IS NULL THEN daily_usage_usd ELSE 0 END,
						    daily_window_start = COALESCE($1::timestamptz, daily_window_start),
						    daily_limit_usd = CASE WHEN $1::timestamptz IS NOT NULL AND pending_daily_limit_usd IS NOT NULL
						        THEN pending_daily_limit_usd ELSE daily_limit_usd END,
						    pending_daily_limit_usd = CASE WHEN $1::timestamptz IS NULL THEN pending_daily_limit_usd ELSE NULL END,
						    weekly_usage_usd = CASE WHEN $2::timestamptz IS NULL THEN weekly_usage_usd ELSE 0 END,
						    weekly_window_start = COALESCE($2::timestamptz, weekly_window_start),
						    weekly_limit_usd = CASE WHEN $2::timestamptz IS NOT NULL AND pending_weekly_limit_usd IS NOT NULL
						        THEN pending_weekly_limit_usd ELSE weekly_limit_usd END,
						    pending_weekly_limit_usd = CASE WHEN $2::timestamptz IS NULL THEN pending_weekly_limit_usd ELSE NULL END,
						    monthly_usage_usd = CASE WHEN $3::timestamptz IS NULL THEN monthly_usage_usd ELSE 0 END,
						    monthly_window_start = COALESCE($3::timestamptz, monthly_window_start),
						    monthly_limit_usd = CASE WHEN $3::timestamptz IS NOT NULL AND pending_monthly_limit_usd IS NOT NULL
						        THEN pending_monthly_limit_usd ELSE monthly_limit_usd END,
						    pending_monthly_limit_usd = CASE WHEN $3::timestamptz IS NULL THEN pending_monthly_limit_usd ELSE NULL END,
						    pending_plan_id = CASE
						        WHEN (pending_daily_limit_usd IS NULL OR $1::timestamptz IS NOT NULL)
						         AND (pending_weekly_limit_usd IS NULL OR $2::timestamptz IS NOT NULL)
						         AND (pending_monthly_limit_usd IS NULL OR $3::timestamptz IS NOT NULL)
						        THEN NULL ELSE pending_plan_id END,
						    updated_at = clock_timestamp()
						WHERE id = $4
					`, dailyStart, weeklyStart, monthlyStart, *cmd.SubscriptionID); resetErr != nil {
						return resetErr
					}
					result.SubscriptionWindowReset = true
				}
				res, updateErr := tx.ExecContext(ctx, `
				UPDATE user_subscriptions AS us
				SET daily_usage_usd = us.daily_usage_usd + $1,
				    weekly_usage_usd = us.weekly_usage_usd + $1,
				    monthly_usage_usd = us.monthly_usage_usd + $1,
				    updated_at = clock_timestamp()
				FROM groups AS g
				WHERE us.id = $2 AND us.user_id = $3
				  AND g.id = $4 AND g.deleted_at IS NULL
				  AND g.subscription_type = 'subscription_balance'
				  AND (us.group_id = $4 OR us.group_ids @> jsonb_build_array($4))
				  AND COALESCE((us.group_expires_at ->> ($4::bigint)::text)::timestamptz, 'infinity'::timestamptz) > NOW()
				  AND us.deleted_at IS NULL AND us.status = 'active'
				  AND us.starts_at <= NOW() AND us.expires_at > NOW()
				  AND (COALESCE(CASE WHEN us.plan_id IS NULL THEN g.daily_limit_usd ELSE us.daily_limit_usd END, 1e30) >= us.daily_usage_usd + $1)
				  AND (COALESCE(CASE WHEN us.plan_id IS NULL THEN g.weekly_limit_usd ELSE us.weekly_limit_usd END, 1e30) >= us.weekly_usage_usd + $1)
				  AND (COALESCE(CASE WHEN us.plan_id IS NULL THEN g.monthly_limit_usd ELSE us.monthly_limit_usd END, 1e30) >= us.monthly_usage_usd + $1)
			`, cmd.HybridSubscriptionCostUSD, *cmd.SubscriptionID, cmd.UserID, cmd.HybridGroupID)
				if updateErr != nil {
					return updateErr
				}
				rows, rowsErr := res.RowsAffected()
				if rowsErr != nil {
					return rowsErr
				}
				if rows == 1 {
					result.BillingType = service.BillingTypeSubscription
					result.SubscriptionID = cmd.SubscriptionID
					setHybridFundingCost(cmd, true)
					return nil
				}
			}
		}
	}

	if cmd.HybridBalanceCostUSD > 0 && cmd.BalanceFallbackError != nil {
		return cmd.BalanceFallbackError
	}
	result.BillingType = service.BillingTypeBalance
	result.SubscriptionID = nil
	cmd.SubscriptionID = nil
	setHybridFundingCost(cmd, false)
	return nil
}

func setHybridFundingCost(cmd *service.UsageBillingCommand, subscription bool) {
	amount := cmd.HybridBalanceCostUSD
	cmd.BalanceCost, cmd.SubscriptionCost = amount, 0
	if subscription {
		amount = cmd.HybridSubscriptionCostUSD
		cmd.BalanceCost, cmd.SubscriptionCost = 0, amount
	}
	if cmd.HybridSplitPricing {
		cmd.RateMultiplier = cmd.HybridBalanceRateMultiplier
		if subscription {
			cmd.RateMultiplier = cmd.HybridSubscriptionRateMultiplier
		}
		cmd.APIKeyQuotaCost = 0
		cmd.APIKeyRateLimitCost = 0
		if cmd.HybridAPIKeyQuota {
			cmd.APIKeyQuotaCost = amount
		}
		if cmd.HybridAPIKeyRateLimit {
			cmd.APIKeyRateLimitCost = amount
		}
	}
}

func incrementUsageBillingSubscription(ctx context.Context, tx *sql.Tx, subscriptionID int64, costUSD float64, groupID int64) error {
	const updateSQL = `
		UPDATE user_subscriptions us
		SET
			daily_usage_usd = us.daily_usage_usd + $1,
			weekly_usage_usd = us.weekly_usage_usd + $1,
			monthly_usage_usd = us.monthly_usage_usd + $1,
			updated_at = clock_timestamp()
		FROM groups g
		WHERE us.id = $2
			AND us.deleted_at IS NULL
			AND us.status = 'active' AND us.starts_at <= NOW() AND us.expires_at > NOW()
			AND g.id = CASE WHEN $3 = 0 THEN us.group_id ELSE $3 END
			AND ($3 = 0 OR us.group_id = $3 OR us.group_ids @> jsonb_build_array($3))
			AND COALESCE((us.group_expires_at ->> ($3::bigint)::text)::timestamptz, 'infinity'::timestamptz) > NOW()
			AND g.deleted_at IS NULL
			AND (us.plan_id IS NULL OR us.daily_limit_usd IS NULL OR us.daily_usage_usd + $1 <= us.daily_limit_usd)
			AND (us.plan_id IS NULL OR us.weekly_limit_usd IS NULL OR us.weekly_usage_usd + $1 <= us.weekly_limit_usd)
			AND (us.plan_id IS NULL OR us.monthly_limit_usd IS NULL OR us.monthly_usage_usd + $1 <= us.monthly_limit_usd)
	`
	res, err := tx.ExecContext(ctx, updateSQL, costUSD, subscriptionID, groupID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected > 0 {
		return nil
	}
	var status string
	var invalidTime bool
	var planID sql.NullInt64
	var exhaustedWindow int
	if err := tx.QueryRowContext(ctx, `
		SELECT status, (starts_at > NOW() OR expires_at <= NOW()), plan_id, CASE
		  WHEN daily_limit_usd IS NOT NULL AND daily_usage_usd + $2 > daily_limit_usd THEN 1
		  WHEN weekly_limit_usd IS NOT NULL AND weekly_usage_usd + $2 > weekly_limit_usd THEN 2
		  WHEN monthly_limit_usd IS NOT NULL AND monthly_usage_usd + $2 > monthly_limit_usd THEN 3
		  ELSE 0 END
		FROM user_subscriptions WHERE id = $1 AND deleted_at IS NULL
	`, subscriptionID, costUSD).Scan(&status, &invalidTime, &planID, &exhaustedWindow); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrSubscriptionNotFound
		}
		return err
	}
	if status == service.SubscriptionStatusSuspended {
		return service.ErrSubscriptionSuspended
	}
	if invalidTime || status == service.SubscriptionStatusExpired {
		return service.ErrSubscriptionExpired
	}
	if planID.Valid {
		switch exhaustedWindow {
		case 1:
			return service.ErrDailyLimitExceeded
		case 2:
			return service.ErrWeeklyLimitExceeded
		case 3:
			return service.ErrMonthlyLimitExceeded
		}
	}
	return service.ErrSubscriptionNotFound
}

func tryDeductUsageBillingBalance(ctx context.Context, tx *sql.Tx, userID int64, amount float64) (float64, error) {
	var newBalance float64
	err := tx.QueryRowContext(ctx, `
		UPDATE users
		SET balance = balance - $1,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL AND balance >= $1
		RETURNING balance
	`, amount, userID).Scan(&newBalance)
	return newBalance, err
}

func deductFundedUsageBillingBalance(ctx context.Context, tx *sql.Tx, userID int64, amount float64) (float64, error) {
	balance, err := tryDeductUsageBillingBalance(ctx, tx, userID, amount)
	if !errors.Is(err, sql.ErrNoRows) {
		return balance, err
	}
	exists, err := userExistsForBilling(ctx, tx, userID)
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, service.ErrUserNotFound
	}
	return 0, service.ErrInsufficientBalance
}

func deductUsageBillingBalance(ctx context.Context, tx *sql.Tx, userID int64, amount float64) (float64, bool, error) {
	newBalance, err := tryDeductUsageBillingBalance(ctx, tx, userID, amount)
	if err == nil {
		return newBalance, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}

	err = tx.QueryRowContext(ctx, `
		UPDATE users
		SET balance = balance - $1,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL
		RETURNING balance
	`, amount, userID).Scan(&newBalance)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, service.ErrUserNotFound
	}
	if err != nil {
		return 0, false, err
	}
	return newBalance, false, nil
}

func reserveUsageBillingBatchImageBalance(ctx context.Context, tx *sql.Tx, cmd *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	if cmd.HoldAmount <= 0 {
		return &service.BatchImageBalanceHoldResult{}, nil
	}
	var balance, frozen float64
	err := tx.QueryRowContext(ctx, `
		UPDATE users
		SET balance = balance - $1,
			frozen_balance = COALESCE(frozen_balance, 0) + $1,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL AND balance >= $1
		RETURNING balance, frozen_balance
	`, cmd.HoldAmount, cmd.UserID).Scan(&balance, &frozen)
	if err == nil {
		return &service.BatchImageBalanceHoldResult{NewBalance: &balance, FrozenBalance: &frozen}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if exists, existsErr := userExistsForBilling(ctx, tx, cmd.UserID); existsErr != nil {
		return nil, existsErr
	} else if !exists {
		return nil, service.ErrUserNotFound
	}
	return nil, service.ErrBatchImageInsufficientBalance
}

func captureUsageBillingBatchImageBalance(ctx context.Context, tx *sql.Tx, cmd *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	if cmd.HoldAmount <= 0 && cmd.ActualAmount <= 0 {
		return &service.BatchImageBalanceHoldResult{}, nil
	}
	if cmd.ActualAmount-cmd.HoldAmount > 0.00000001 {
		return nil, service.ErrBatchImageSettlementCostExceedsHold
	}
	var balance, frozen float64
	err := tx.QueryRowContext(ctx, `
		UPDATE users
		SET balance = balance
				+ CASE WHEN $1 > $2 THEN $1 - $2 ELSE 0 END
				- CASE WHEN $2 > $1 THEN $2 - $1 ELSE 0 END,
			frozen_balance = COALESCE(frozen_balance, 0) - $1,
			updated_at = NOW()
		WHERE id = $3 AND deleted_at IS NULL AND COALESCE(frozen_balance, 0) >= $1
		RETURNING balance, frozen_balance
	`, cmd.HoldAmount, cmd.ActualAmount, cmd.UserID).Scan(&balance, &frozen)
	if err == nil {
		return &service.BatchImageBalanceHoldResult{NewBalance: &balance, FrozenBalance: &frozen}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if exists, existsErr := userExistsForBilling(ctx, tx, cmd.UserID); existsErr != nil {
		return nil, existsErr
	} else if !exists {
		return nil, service.ErrUserNotFound
	}
	return nil, errors.New("batch image frozen balance is insufficient")
}

func releaseUsageBillingBatchImageBalance(ctx context.Context, tx *sql.Tx, cmd *service.BatchImageBalanceHoldCommand) (*service.BatchImageBalanceHoldResult, error) {
	if cmd.HoldAmount <= 0 {
		return &service.BatchImageBalanceHoldResult{}, nil
	}
	// 释放前校验该 job 确实预留过 hold（hold request id 已被 claim），
	// 防止从未成功冻结的 job 触发"幻影释放"，从其他用户的冻结资金池中凭空生成余额。
	held, heldErr := batchImageHoldClaimExists(ctx, tx, service.BatchImageHoldRequestID(cmd.BatchID), cmd.APIKeyID)
	if heldErr != nil {
		return nil, heldErr
	}
	if !held {
		logger.LegacyPrintf("repository.usage_billing", "[BatchImage] release skipped, hold was never reserved: batch=%s", cmd.BatchID)
		return &service.BatchImageBalanceHoldResult{}, nil
	}
	var balance, frozen float64
	err := tx.QueryRowContext(ctx, `
		UPDATE users
		SET balance = balance + $1,
			frozen_balance = COALESCE(frozen_balance, 0) - $1,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL AND COALESCE(frozen_balance, 0) >= $1
		RETURNING balance, frozen_balance
	`, cmd.HoldAmount, cmd.UserID).Scan(&balance, &frozen)
	if err == nil {
		return &service.BatchImageBalanceHoldResult{NewBalance: &balance, FrozenBalance: &frozen}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if exists, existsErr := userExistsForBilling(ctx, tx, cmd.UserID); existsErr != nil {
		return nil, existsErr
	} else if !exists {
		return nil, service.ErrUserNotFound
	}
	return nil, errors.New("batch image frozen balance is insufficient")
}

// batchImageHoldClaimExists 检查 hold request id 是否已在 dedup（或归档）表中被 claim，
// 即该 batch 的冻结操作确实成功提交过。
func batchImageHoldClaimExists(ctx context.Context, tx *sql.Tx, holdRequestID string, apiKeyID int64) (bool, error) {
	var exists int
	err := tx.QueryRowContext(ctx, `
		SELECT 1
		FROM usage_billing_dedup
		WHERE request_id = $1 AND api_key_id = $2
	`, holdRequestID, apiKeyID).Scan(&exists)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = tx.QueryRowContext(ctx, `
		SELECT 1
		FROM usage_billing_dedup_archive
		WHERE request_id = $1 AND api_key_id = $2
	`, holdRequestID, apiKeyID).Scan(&exists)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, err
}

func userExistsForBilling(ctx context.Context, tx *sql.Tx, userID int64) (bool, error) {
	var exists int
	err := tx.QueryRowContext(ctx, `
		SELECT 1
		FROM users
		WHERE id = $1 AND deleted_at IS NULL
	`, userID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// usageBillingAPIKeyQuotaUpdate 累加 Key 已用额度（$1），本次累加从未达额度跨到达到额度时把 active 状态置为额度耗尽。
// 参数：$1=金额 $2=api_key_id $3=active 状态 $4=额度耗尽状态。
const usageBillingAPIKeyQuotaUpdate = `
		UPDATE api_keys
		SET quota_used = quota_used + $1,
			status = CASE
				WHEN quota > 0
					AND status = $3
					AND quota_used < quota
					AND quota_used + $1 >= quota
				THEN $4
				ELSE status
			END,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL`

func incrementUsageBillingAPIKeyQuota(ctx context.Context, tx *sql.Tx, apiKeyID int64, amount float64) (bool, error) {
	var exhausted bool
	err := tx.QueryRowContext(ctx, usageBillingAPIKeyQuotaUpdate+`
		RETURNING quota > 0 AND quota_used >= quota AND quota_used - $1 < quota
	`, amount, apiKeyID, service.StatusAPIKeyActive, service.StatusAPIKeyQuotaExhausted).Scan(&exhausted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, service.ErrAPIKeyNotFound
	}
	if err != nil {
		return false, err
	}
	return exhausted, nil
}

func incrementUsageBillingAPIKeyRateLimit(ctx context.Context, tx *sql.Tx, apiKeyID int64, cost float64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE api_keys SET
			usage_5h = CASE WHEN window_5h_start IS NOT NULL AND window_5h_start + INTERVAL '5 hours' <= NOW() THEN $1 ELSE usage_5h + $1 END,
			usage_1d = CASE WHEN window_1d_start IS NOT NULL AND window_1d_start + INTERVAL '24 hours' <= NOW() THEN $1 ELSE usage_1d + $1 END,
			usage_7d = CASE WHEN window_7d_start IS NOT NULL AND window_7d_start + INTERVAL '7 days' <= NOW() THEN $1 ELSE usage_7d + $1 END,
			window_5h_start = CASE WHEN window_5h_start IS NULL OR window_5h_start + INTERVAL '5 hours' <= NOW() THEN NOW() ELSE window_5h_start END,
			window_1d_start = CASE WHEN window_1d_start IS NULL OR window_1d_start + INTERVAL '24 hours' <= NOW() THEN date_trunc('day', NOW()) ELSE window_1d_start END,
			window_7d_start = CASE WHEN window_7d_start IS NULL OR window_7d_start + INTERVAL '7 days' <= NOW() THEN date_trunc('day', NOW()) ELSE window_7d_start END,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL
	`, cost, apiKeyID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrAPIKeyNotFound
	}
	return nil
}

// accountQuotaTotalIncrementExpr 累加总额度已用量。
const accountQuotaTotalIncrementExpr = `COALESCE(extra, '{}'::jsonb)
			|| jsonb_build_object('quota_used', COALESCE((extra->>'quota_used')::numeric, 0) + $1)`

// accountQuotaDailyIncrementExpr 在库中设置了日上限时累加日用量，周期过期时从本次金额重新计数。
const accountQuotaDailyIncrementExpr = `
			|| CASE WHEN COALESCE((extra->>'quota_daily_limit')::numeric, 0) > 0 THEN
				jsonb_build_object(
					'quota_daily_used',
					CASE WHEN ` + dailyExpiredExpr + `
					THEN $1
					ELSE COALESCE((extra->>'quota_daily_used')::numeric, 0) + $1 END,
					'quota_daily_start',
					CASE WHEN ` + dailyExpiredExpr + `
					THEN ` + nowUTC + `
					ELSE COALESCE(extra->>'quota_daily_start', ` + nowUTC + `) END
				)
				|| CASE WHEN ` + dailyExpiredExpr + ` AND ` + nextDailyResetAtExpr + ` IS NOT NULL
				   THEN jsonb_build_object('quota_daily_reset_at', ` + nextDailyResetAtExpr + `)
				   ELSE '{}'::jsonb END
			ELSE '{}'::jsonb END`

// accountQuotaWeeklyIncrementExpr 在库中设置了周上限时累加周用量，周期过期时从本次金额重新计数。
const accountQuotaWeeklyIncrementExpr = `
			|| CASE WHEN COALESCE((extra->>'quota_weekly_limit')::numeric, 0) > 0 THEN
				jsonb_build_object(
					'quota_weekly_used',
					CASE WHEN ` + weeklyExpiredExpr + `
					THEN $1
					ELSE COALESCE((extra->>'quota_weekly_used')::numeric, 0) + $1 END,
					'quota_weekly_start',
					CASE WHEN ` + weeklyExpiredExpr + `
					THEN ` + nowUTC + `
					ELSE COALESCE(extra->>'quota_weekly_start', ` + nowUTC + `) END
				)
				|| CASE WHEN ` + weeklyExpiredExpr + ` AND ` + nextWeeklyResetAtExpr + ` IS NOT NULL
				   THEN jsonb_build_object('quota_weekly_reset_at', ` + nextWeeklyResetAtExpr + `)
				   ELSE '{}'::jsonb END
			ELSE '{}'::jsonb END`

// accountQuotaExtraIsObjectCond 要求 extra 为 JSON 对象：省略某个维度的语句只在对象上与完整语句等价。
//
// accountQuotaDailyLimitUnsetCond / accountQuotaWeeklyLimitUnsetCond 在库中未设置日/周上限时为真：
// 键不存在、值为 JSON null 或不大于 0 的数字。其他取值一律为假，交给包含该维度的语句处理。
// 三个条件都只使用 ->、jsonb_typeof 与 jsonb 比较，对任何行求值都不会报错。
const (
	accountQuotaExtraIsObjectCond   = `jsonb_typeof(extra) = 'object'`
	accountQuotaDailyLimitUnsetCond = `(extra->'quota_daily_limit' IS NULL
			OR jsonb_typeof(extra->'quota_daily_limit') = 'null'
			OR (jsonb_typeof(extra->'quota_daily_limit') = 'number' AND extra->'quota_daily_limit' <= '0'::jsonb))`
	accountQuotaWeeklyLimitUnsetCond = `(extra->'quota_weekly_limit' IS NULL
			OR jsonb_typeof(extra->'quota_weekly_limit') = 'null'
			OR (jsonb_typeof(extra->'quota_weekly_limit') = 'number' AND extra->'quota_weekly_limit' <= '0'::jsonb))`
)

const accountQuotaIncrementReturning = `
		RETURNING
			COALESCE((extra->>'quota_used')::numeric, 0),
			COALESCE((extra->>'quota_limit')::numeric, 0),
			COALESCE((extra->>'quota_daily_used')::numeric, 0),
			COALESCE((extra->>'quota_daily_limit')::numeric, 0),
			COALESCE((extra->>'quota_weekly_used')::numeric, 0),
			COALESCE((extra->>'quota_weekly_limit')::numeric, 0)`

// accountQuotaIncrementSQLs 按 accountQuotaIncrementSQLIndex 存放账号配额累加语句。省略日或周维度的语句
// 在 WHERE 中附加 accountQuotaExtraIsObjectCond 与被省略维度的未设置条件，条件不成立时命中 0 行；
// 同时包含日、周维度的语句不附加这些条件，对任何账号配置都给出完整的累加结果。
var accountQuotaIncrementSQLs = buildAccountQuotaIncrementSQLs()

func accountQuotaIncrementSQLIndex(daily, weekly bool) int {
	index := 0
	if daily {
		index |= 1
	}
	if weekly {
		index |= 2
	}
	return index
}

func buildAccountQuotaIncrementSQLs() [4]string {
	var sqls [4]string
	for _, daily := range []bool{false, true} {
		for _, weekly := range []bool{false, true} {
			set := accountQuotaTotalIncrementExpr
			where := "id = $2 AND deleted_at IS NULL"
			if !daily || !weekly {
				where += "\n\t\t\tAND " + accountQuotaExtraIsObjectCond
			}
			if daily {
				set += accountQuotaDailyIncrementExpr
			} else {
				where += "\n\t\t\tAND " + accountQuotaDailyLimitUnsetCond
			}
			if weekly {
				set += accountQuotaWeeklyIncrementExpr
			} else {
				where += "\n\t\t\tAND " + accountQuotaWeeklyLimitUnsetCond
			}
			sqls[accountQuotaIncrementSQLIndex(daily, weekly)] = "UPDATE accounts SET extra = (\n\t\t\t" + set +
				"\n\t\t), updated_at = NOW()\n\t\tWHERE " + where + accountQuotaIncrementReturning
		}
	}
	return sqls
}

// incrementUsageBillingAccountQuota 累加账号配额并返回累加后的状态。hasDaily/hasWeekly 是调用方所见的
// 账号日/周上限设置，只决定先执行哪条语句；该语句的附加条件不成立而命中 0 行时，再执行同时包含日、周维度的语句。
func incrementUsageBillingAccountQuota(ctx context.Context, tx *sql.Tx, accountID int64, amount float64, hasDaily, hasWeekly bool) (*service.AccountQuotaState, error) {
	index := accountQuotaIncrementSQLIndex(hasDaily, hasWeekly)
	fullIndex := accountQuotaIncrementSQLIndex(true, true)
	state, err := execAccountQuotaIncrement(ctx, tx, accountQuotaIncrementSQLs[index], accountID, amount)
	if err != nil {
		return nil, err
	}
	if state == nil && index != fullIndex {
		state, err = execAccountQuotaIncrement(ctx, tx, accountQuotaIncrementSQLs[fullIndex], accountID, amount)
		if err != nil {
			return nil, err
		}
	}
	if state == nil {
		return nil, service.ErrAccountNotFound
	}
	// 任意维度额度在本次递增中从"未超"跨越到"已超"时，必须刷新调度快照，
	// 否则 Redis 中缓存的 Account 仍显示旧的 used 值，后续请求会继续选中本账号，
	// 最终观察到 daily_used / weekly_used 大幅超过配置的 limit。
	// 对于日/周额度，即使本次触发了周期重置（pre=0、post=amount），
	// 判定式 (post-amount) < limit 同样成立，逻辑与总额度保持一致。
	crossedTotal := state.TotalLimit > 0 && state.TotalUsed >= state.TotalLimit && (state.TotalUsed-amount) < state.TotalLimit
	crossedDaily := state.DailyLimit > 0 && state.DailyUsed >= state.DailyLimit && (state.DailyUsed-amount) < state.DailyLimit
	crossedWeekly := state.WeeklyLimit > 0 && state.WeeklyUsed >= state.WeeklyLimit && (state.WeeklyUsed-amount) < state.WeeklyLimit
	if crossedTotal || crossedDaily || crossedWeekly {
		if err := enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil); err != nil {
			logger.LegacyPrintf("repository.usage_billing", "[SchedulerOutbox] enqueue quota exceeded failed: account=%d err=%v", accountID, err)
			return nil, err
		}
	}
	return state, nil
}

// execAccountQuotaIncrement 执行一条账号配额累加语句，未命中任何行时返回 nil 状态。
func execAccountQuotaIncrement(ctx context.Context, tx *sql.Tx, query string, accountID int64, amount float64) (*service.AccountQuotaState, error) {
	rows, err := tx.QueryContext(ctx, query, amount, accountID)
	if err != nil {
		return nil, err
	}

	var state *service.AccountQuotaState
	if rows.Next() {
		state = &service.AccountQuotaState{}
		if err := rows.Scan(
			&state.TotalUsed, &state.TotalLimit,
			&state.DailyUsed, &state.DailyLimit,
			&state.WeeklyUsed, &state.WeeklyLimit,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	// 必须在执行下一条 SQL 前显式关闭 rows：pq 驱动在同一连接上
	// 不允许前一条查询的结果集未耗尽时启动新查询，否则会返回
	// "unexpected Parse response" 错误。
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return state, nil
}

func (r *usageBillingRepository) RecordUnsettledUsage(ctx context.Context, cmd *service.UsageBillingCommand, reason string) error {
	original := *cmd
	original.Normalize()
	quote, err := json.Marshal(&original)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO usage_billing_shortfalls
        (request_id,api_key_id,user_id,reason,quote) VALUES ($1,$2,$3,$4,$5::jsonb)
        ON CONFLICT (request_id,api_key_id) DO NOTHING`, cmd.RequestID, cmd.APIKeyID, cmd.UserID, reason, string(quote))
	return err
}
