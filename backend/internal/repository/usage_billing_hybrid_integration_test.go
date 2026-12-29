//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func createHybridBillingFixture(t *testing.T) (int64, int64, int64) {
	t.Helper()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{
		Email: fmt.Sprintf("hybrid-billing-%s@example.com", uuid.NewString()), PasswordHash: "hash", Balance: 100,
	})
	limit := 1.0
	group := mustCreateGroup(t, client, &service.Group{
		Name: "hybrid-billing-" + uuid.NewString(), Platform: service.PlatformOpenAI,
		SubscriptionType: service.SubscriptionTypeSubscriptionBalance, RateMultiplier: 1, DailyLimitUSD: &limit,
	})
	key := mustCreateApiKey(t, client, &service.APIKey{
		UserID: user.ID, GroupID: &group.ID, Key: "sk-hybrid-" + uuid.NewString(), Name: "hybrid-billing",
	})
	sub := mustCreateSubscription(t, client, &service.UserSubscription{UserID: user.ID, GroupID: group.ID})
	_, err := integrationDB.ExecContext(context.Background(), `UPDATE user_subscriptions SET daily_window_start = NOW(), weekly_window_start = NOW(), monthly_window_start = NOW() WHERE id = $1`, sub.ID)
	require.NoError(t, err)
	return user.ID, key.ID, sub.ID
}

func hybridBillingCommand(userID, keyID, subID, groupID int64, requestID string, cost float64) *service.UsageBillingCommand {
	return &service.UsageBillingCommand{
		RequestID: requestID, UserID: userID, APIKeyID: keyID, SubscriptionID: &subID,
		BillingType: service.BillingTypeSubscription, SubscriptionCost: cost,
		HybridGroupID: groupID, HybridCostUSD: cost,
	}
}

func TestUsageBillingRepositoryApply_HybridUsesSubscriptionThenWholeBalance(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)

	first, err := repo.Apply(ctx, hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6))
	require.NoError(t, err)
	require.True(t, first.Applied)
	require.Equal(t, service.BillingTypeSubscription, first.BillingType)
	require.NotNil(t, first.SubscriptionID)
	require.Equal(t, subID, *first.SubscriptionID)

	secondCommand := hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6)
	second, err := repo.Apply(ctx, secondCommand)
	require.NoError(t, err)
	require.True(t, second.Applied)
	require.Equal(t, service.BillingTypeBalance, second.BillingType)
	require.Nil(t, second.SubscriptionID)

	replayed, err := repo.Apply(ctx, secondCommand)
	require.NoError(t, err)
	require.False(t, replayed.Applied)
	require.Equal(t, service.BillingTypeBalance, replayed.BillingType)
	require.Nil(t, replayed.SubscriptionID)
	_, err = integrationDB.ExecContext(ctx, `
		INSERT INTO usage_billing_dedup_archive
		    (request_id, api_key_id, request_fingerprint, billing_type, subscription_id, created_at)
		SELECT request_id, api_key_id, request_fingerprint, billing_type, subscription_id, created_at
		FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2
	`, secondCommand.RequestID, keyID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2`, secondCommand.RequestID, keyID)
	require.NoError(t, err)
	archivedReplay, err := repo.Apply(ctx, secondCommand)
	require.NoError(t, err)
	require.False(t, archivedReplay.Applied)
	require.Equal(t, service.BillingTypeBalance, archivedReplay.BillingType)
	require.Nil(t, archivedReplay.SubscriptionID)

	var dailyUsage, balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd FROM user_subscriptions WHERE id = $1`, subID).Scan(&dailyUsage))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id = $1`, userID).Scan(&balance))
	require.InDelta(t, 0.6, dailyUsage, 0.00000001)
	require.InDelta(t, 99.4, balance, 0.00000001)
}

func TestUsageBillingRepositoryApply_HybridUsesSeparateQuotaAndWalletRates(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE api_keys SET quota = 10 WHERE id = $1`, keyID)
	require.NoError(t, err)
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	command := func(requestID string) *service.UsageBillingCommand {
		return &service.UsageBillingCommand{
			RequestID: requestID, UserID: userID, APIKeyID: keyID, SubscriptionID: &subID,
			BillingType: service.BillingTypeSubscription, HybridGroupID: groupID,
			HybridSplitPricing: true, HybridSubscriptionCostUSD: 1, HybridBalanceCostUSD: 0.25,
			HybridCostUSD: 1, HybridAPIKeyQuota: true,
		}
	}
	first, err := repo.Apply(ctx, command(uuid.NewString()))
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeSubscription, first.BillingType)
	secondCommand := command(uuid.NewString())
	second, err := repo.Apply(ctx, secondCommand)
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeBalance, second.BillingType)
	replayed, err := repo.Apply(ctx, secondCommand)
	require.NoError(t, err)
	require.False(t, replayed.Applied)
	require.Equal(t, service.BillingTypeBalance, replayed.BillingType)
	var quotaUsage, balance, keyUsage float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd FROM user_subscriptions WHERE id = $1`, subID).Scan(&quotaUsage))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id = $1`, userID).Scan(&balance))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id = $1`, keyID).Scan(&keyUsage))
	require.InDelta(t, 1.0, quotaUsage, 1e-8)
	require.InDelta(t, 99.75, balance, 1e-8)
	require.InDelta(t, 1.25, keyUsage, 1e-8)
}

func TestUsageBillingRepositoryApply_HybridConcurrentCapHasOneWalletFallback(t *testing.T) {
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	type outcome struct {
		result *service.UsageBillingApplyResult
		err    error
	}
	results := make(chan outcome, 2)
	var workers sync.WaitGroup
	for i := 0; i < 2; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			result, err := repo.Apply(ctx, hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6))
			results <- outcome{result: result, err: err}
		}()
	}
	workers.Wait()
	close(results)
	var subscriptionCount, balanceCount int
	for item := range results {
		require.NoError(t, item.err)
		require.NotNil(t, item.result)
		switch item.result.BillingType {
		case service.BillingTypeSubscription:
			subscriptionCount++
		case service.BillingTypeBalance:
			balanceCount++
		}
	}
	require.Equal(t, 1, subscriptionCount)
	require.Equal(t, 1, balanceCount)
}

func TestUsageBillingRepositoryApply_HybridRefreshesWindowsAtSettlement(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE groups SET weekly_limit_usd = 1, monthly_limit_usd = 1 WHERE id = $1`, groupID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `
		UPDATE user_subscriptions
		SET starts_at = NOW() - interval '40 days', expires_at = NOW() + interval '90 days',
		    daily_window_start = NOW() - interval '1 day', weekly_window_start = NOW() - interval '8 days',
		    monthly_window_start = NOW() - interval '31 days',
		    daily_usage_usd = 0.9, weekly_usage_usd = 0.9, monthly_usage_usd = 0.9
		WHERE id = $1
	`, subID)
	require.NoError(t, err)

	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	result, err := repo.Apply(ctx, hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6))
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeSubscription, result.BillingType)
	var daily, weekly, monthly float64
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		`SELECT daily_usage_usd, weekly_usage_usd, monthly_usage_usd FROM user_subscriptions WHERE id = $1`, subID,
	).Scan(&daily, &weekly, &monthly))
	require.InDelta(t, 0.6, daily, 0.00000001)
	require.InDelta(t, 0.6, weekly, 0.00000001)
	require.InDelta(t, 0.6, monthly, 0.00000001)
}

func TestUsageBillingRepositoryApply_HybridWalletWithoutSelectedSubscription(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	cmd := hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6)
	cmd.SubscriptionID = nil // Admission selected the wallet for this request.
	cmd.BillingType = service.BillingTypeBalance
	cmd.SubscriptionCost = 0
	cmd.BalanceCost = 0.6
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	result, err := repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeBalance, result.BillingType)
	require.Nil(t, result.SubscriptionID)
	var daily, balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd FROM user_subscriptions WHERE id = $1`, subID).Scan(&daily))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id = $1`, userID).Scan(&balance))
	require.Zero(t, daily)
	require.InDelta(t, 99.4, balance, 0.00000001)
}

func TestUsageBillingRepositoryApply_HybridSuspendedSubscriptionDoesNotChargeWallet(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET status = 'suspended' WHERE id = $1`, subID)
	require.NoError(t, err)
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	_, err = repo.Apply(ctx, hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6))
	require.ErrorIs(t, err, service.ErrSubscriptionSuspended)
	var balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id = $1`, userID).Scan(&balance))
	require.InDelta(t, 100.0, balance, 0.00000001)
}

func TestUsageBillingRepositoryApply_HybridArchiveCleanupKeepsSettledSource(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id = $1`, subID).Scan(&groupID))
	cmd := hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.6)
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	result, err := repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeSubscription, result.BillingType)

	_, err = integrationDB.ExecContext(ctx, `UPDATE usage_billing_dedup SET created_at = NOW() - interval '2 days' WHERE request_id = $1 AND api_key_id = $2`, cmd.RequestID, keyID)
	require.NoError(t, err)
	require.NoError(t, newDashboardAggregationRepositoryWithSQL(integrationDB).CleanupUsageBillingDedup(ctx, time.Now().Add(-24*time.Hour)))
	var storedType int8
	var storedSubID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		`SELECT billing_type, subscription_id FROM usage_billing_dedup_archive WHERE request_id = $1 AND api_key_id = $2`,
		cmd.RequestID, keyID,
	).Scan(&storedType, &storedSubID))
	require.Equal(t, service.BillingTypeSubscription, storedType)
	require.Equal(t, subID, storedSubID)

	replay, err := repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.False(t, replay.Applied)
	require.Equal(t, service.BillingTypeSubscription, replay.BillingType)
	require.NotNil(t, replay.SubscriptionID)
	require.Equal(t, subID, *replay.SubscriptionID)
}

func TestUsageBillingRepositoryApply_ExpiredBundleProducesUnsettledReceiptUntilPaid(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET group_expires_at=jsonb_build_object($2::text,NOW() - interval '1 hour') WHERE id=$1`, subID, fmt.Sprint(groupID))
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET balance=0 WHERE id=$1`, userID)
	require.NoError(t, err)
	subRepo := NewUserSubscriptionRepository(testEntClient(t))
	_, err = subRepo.GetActiveByUserIDAndGroupID(ctx, userID, groupID)
	require.ErrorIs(t, err, service.ErrSubscriptionNotFound)
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	requestID := uuid.NewString()
	cmd := hybridBillingCommand(userID, keyID, subID, groupID, requestID, 0.5)
	_, err = repo.Apply(ctx, cmd)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	quoted := hybridBillingCommand(userID, keyID, subID, groupID, requestID, 0.5)
	recorder := repo.(service.UsageBillingUnsettledRecorder)
	require.NoError(t, recorder.RecordUnsettledUsage(ctx, quoted, err.Error()))
	require.NoError(t, recorder.RecordUnsettledUsage(ctx, quoted, err.Error()))
	count := func(table string) int {
		var n int
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE request_id = $1", requestID).Scan(&n))
		return n
	}
	require.Equal(t, 1, count("usage_billing_unsettled"))
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET balance=5 WHERE id=$1`, userID)
	require.NoError(t, err)
	result, err := repo.Apply(ctx, hybridBillingCommand(userID, keyID, subID, groupID, requestID, 0.5))
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeBalance, result.BillingType)
	require.Equal(t, 0, count("usage_billing_unsettled"))
	require.Equal(t, 1, count("usage_billing_shortfalls"))
}

func TestUnsettledRetryUpdatesUsageLog(t *testing.T) {
	for _, path := range []string{"batch", "best_effort", "transaction"} {
		t.Run(path, func(t *testing.T) {
			verifyUnsettledRetryUsageLog(t, path, 2, false)
			verifyUnsettledRetryUsageLog(t, path, 1.5, false)
			verifyUnsettledRetryUsageLog(t, path, 1.5, true)
		})
	}
}

func verifyUnsettledRetryUsageLog(t *testing.T, path string, retryCost float64, delayedLog bool) {
	t.Helper()
	ctx := context.Background()
	client := testEntClient(t)
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	account := mustCreateAccount(t, client, &service.Account{Name: "review-usage-" + uuid.NewString(), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	repo := NewUsageBillingRepository(client, integrationDB)
	logs := NewUsageLogRepository(client, integrationDB)
	id := uuid.NewString()
	original := hybridBillingCommand(userID, keyID, subID, groupID, id, 2)
	original.AccountID = account.ID
	_, err := integrationDB.ExecContext(ctx, `UPDATE users SET balance=0 WHERE id=$1`, userID)
	require.NoError(t, err)
	attempt := *original
	_, err = repo.Apply(ctx, &attempt)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	require.NoError(t, repo.(service.UsageBillingUnsettledRecorder).RecordUnsettledUsage(ctx, original, err.Error()))
	entry := &service.UsageLog{RequestID: id, APIKeyID: keyID, UserID: userID, AccountID: account.ID, Model: "gpt-test", ActualCost: 0, BillingType: service.BillingTypeSubscription, TotalCost: 2, RateMultiplier: 1, SubscriptionID: &subID}
	write := func() {
		switch path {
		case "best_effort":
			require.NoError(t, logs.(*usageLogRepository).CreateBestEffort(ctx, entry))
		case "transaction":
			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			_, err = logs.Create(dbent.NewTxContext(ctx, tx), entry)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
		default:
			_, err := logs.Create(ctx, entry)
			require.NoError(t, err)
		}
	}
	if !delayedLog {
		write()
	}
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET balance=10 WHERE id=$1`, userID)
	require.NoError(t, err)
	retry := *original
	retry.HybridCostUSD, retry.SubscriptionCost = retryCost, retryCost
	retry.RateMultiplier = 2
	charge, err := repo.Apply(ctx, &retry)
	require.NoError(t, err)
	require.True(t, charge.Applied)
	require.Equal(t, 10-retryCost, *charge.NewBalance)
	if delayedLog {
		write() // The failed attempt's log reaches storage after settlement.
	}
	var billed float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT actual_cost FROM usage_logs WHERE request_id=$1`, id).Scan(&billed))
	require.Equal(t, retryCost, billed, "the committed debit must repair the log even if the subsequent log write is lost")
	var open int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_unsettled WHERE request_id=$1`, id).Scan(&open))
	require.Zero(t, open)
	entry.ActualCost, entry.BillingType, entry.SubscriptionID = retryCost, service.BillingTypeBalance, nil
	entry.RateMultiplier = 2
	write()
	var displayed, rate float64
	var billingType int8
	var subscriptionID *int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT actual_cost, rate_multiplier, billing_type, subscription_id FROM usage_logs WHERE request_id=$1`, id).Scan(&displayed, &rate, &billingType, &subscriptionID))
	require.Equal(t, retryCost, displayed, "usage log must reconcile when wallet debit commits")
	require.Equal(t, service.BillingTypeBalance, billingType)
	require.Nil(t, subscriptionID)
	require.Equal(t, 2.0, rate)
	entry.ActualCost = 9
	write()
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT actual_cost FROM usage_logs WHERE request_id=$1`, id).Scan(&displayed))
	require.Equal(t, retryCost, displayed)
}

func TestUsageBillingRepositoryApply_RetryWaitsForUncommittedUsageLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := testEntClient(t)
	userID, keyID, _ := createHybridBillingFixture(t)
	account := mustCreateAccount(t, client, &service.Account{Name: "late-log-" + uuid.NewString(), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	id := uuid.NewString()
	cmd := &service.UsageBillingCommand{RequestID: id, UserID: userID, APIKeyID: keyID, BalanceCost: 1.5}
	repo := NewUsageBillingRepository(client, integrationDB)
	require.NoError(t, repo.(service.UsageBillingUnsettledRecorder).RecordUnsettledUsage(ctx, cmd, "previous settlement failed"))
	log := &service.UsageLog{RequestID: id, UserID: userID, APIKeyID: keyID, AccountID: account.ID, Model: "gpt-test", RateMultiplier: 1}
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	inserted, err := NewUsageLogRepository(client, integrationDB).Create(dbent.NewTxContext(ctx, tx), log)
	require.NoError(t, err)
	require.True(t, inserted)
	// The retry must block on the uncommitted log writer's receipt lock.
	done := make(chan error, 1)
	go func() {
		_, err := repo.ApplyBatch(ctx, []*service.UsageBillingCommand{cmd})
		done <- err
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := integrationDB.QueryRowContext(ctx, `
   SELECT EXISTS (
    SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
      AND wait_event_type = 'Lock' AND query LIKE '%UPDATE usage_billing_shortfalls s%'
   )`).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	var actual float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT actual_cost FROM usage_logs WHERE request_id=$1`, id).Scan(&actual))
	require.Equal(t, 1.5, actual)
}

func TestUsageBillingRepositoryApply_HybridConcurrentPlatformCap(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	limit := 1.0
	quota := NewUserPlatformQuotaRepository(client)
	require.NoError(t, quota.BulkInsertInitial(ctx, []UserPlatformQuotaRecord{{UserID: userID, Platform: service.PlatformOpenAI, DailyLimitUSD: &limit}}))
	repo := NewUsageBillingRepository(client, integrationDB)
	cmd := func() *service.UsageBillingCommand {
		c := hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.75)
		c.QuotaPlatform = service.PlatformOpenAI
		return c
	}
	first, err := repo.Apply(ctx, cmd())
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeSubscription, first.BillingType)
	start := make(chan struct{})
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, err := repo.Apply(ctx, cmd())
			done <- err
		}()
	}
	close(start)
	successful := 0
	for i := 0; i < 2; i++ {
		if err := <-done; err == nil {
			successful++
		} else {
			require.ErrorIs(t, err, service.ErrUserPlatformDailyQuotaExhausted)
		}
	}
	require.Equal(t, 1, successful)
	record, err := quota.GetByUserPlatform(ctx, userID, service.PlatformOpenAI)
	require.NoError(t, err)
	require.Equal(t, 0.75, record.DailyUsageUSD)
	var balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	require.Equal(t, 99.25, balance)
	// Even a full wallet quota must not block a charge covered by a subscription.
	eligible := cmd()
	eligible.HybridCostUSD, eligible.SubscriptionCost = 0.25, 0.25
	result, err := repo.Apply(ctx, eligible)
	require.NoError(t, err)
	require.Equal(t, service.BillingTypeSubscription, result.BillingType)
	require.NoError(t, quota.BatchSnapshotUsage(ctx, []UserPlatformQuotaSnapshot{{
		UserID: userID, Platform: service.PlatformOpenAI, DailyWindowStart: *record.DailyWindowStart, WeeklyWindowStart: *record.WeeklyWindowStart, MonthlyWindowStart: *record.MonthlyWindowStart,
	}}, time.Now()))
	record, err = quota.GetByUserPlatform(ctx, userID, service.PlatformOpenAI)
	require.NoError(t, err)
	require.Equal(t, 0.75, record.DailyUsageUSD)
}
func TestUsageBillingRepositoryApply_ExpiredStrictSubscriptionLeavesUsageUncharged(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET expires_at=NOW() - INTERVAL '1 minute' WHERE id=$1`, subID)
	require.NoError(t, err)
	repo := NewUsageBillingRepository(testEntClient(t), integrationDB)
	cmd := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: userID, APIKeyID: keyID, SubscriptionID: &subID, SubscriptionGroupID: groupID, SubscriptionCost: 0.5}
	_, err = repo.Apply(ctx, cmd)
	require.ErrorIs(t, err, service.ErrSubscriptionExpired)
	_, err = repo.ApplyBatch(ctx, []*service.UsageBillingCommand{cmd})
	require.ErrorIs(t, err, service.ErrSubscriptionExpired)
	var used float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd FROM user_subscriptions WHERE id=$1`, subID).Scan(&used))
	require.Zero(t, used)
}

func TestUsageBillingRepositoryApply_FailedAttemptKeepsSubscriptionCandidate(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE users SET balance=0 WHERE id=$1`, userID)
	require.NoError(t, err)
	repo := NewUsageBillingRepository(client, integrationDB)
	c := hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.75)
	_, err = integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET daily_usage_usd=0.75 WHERE id=$1`, subID)
	require.NoError(t, err)
	_, err = repo.Apply(ctx, c)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	_, err = integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET daily_usage_usd=0 WHERE id=$1`, subID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET balance=10 WHERE id=$1`, userID)
	require.NoError(t, err)
	result, err := repo.Apply(ctx, c)
	require.NoError(t, err)
	require.Nil(t, result.NewBalance)
	require.Equal(t, service.BillingTypeSubscription, result.BillingType)
}

func TestUsageBillingRepositoryApply_ConcurrentWalletAndFallbackSharePlatformQuota(t *testing.T) {
	ctx := context.Background()
	userID, keyID, subID := createHybridBillingFixture(t)
	client := testEntClient(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	limit := 1.0
	quota := NewUserPlatformQuotaRepository(client)
	require.NoError(t, quota.BulkInsertInitial(ctx, []UserPlatformQuotaRecord{{UserID: userID, Platform: service.PlatformOpenAI, DailyLimitUSD: &limit}}))
	repo := NewUsageBillingRepository(client, integrationDB)
	regular := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: userID, APIKeyID: keyID, QuotaPlatform: service.PlatformOpenAI, BalanceCost: 0.75}
	fallback := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: userID, APIKeyID: keyID, QuotaPlatform: service.PlatformOpenAI, HybridGroupID: groupID, HybridCostUSD: 0.75}
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		_, err := repo.ApplyBatch(ctx, []*service.UsageBillingCommand{regular})
		results <- err
	}()
	go func() {
		<-start
		_, err := repo.Apply(ctx, fallback)
		results <- err
	}()
	close(start)
	first, second := <-results, <-results
	if first == nil {
		require.ErrorIs(t, second, service.ErrUserPlatformDailyQuotaExhausted)
	} else {
		require.ErrorIs(t, first, service.ErrUserPlatformDailyQuotaExhausted)
		require.NoError(t, second)
	}
	var balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	require.Equal(t, 99.25, balance)
	record, err := quota.GetByUserPlatform(ctx, userID, service.PlatformOpenAI)
	require.NoError(t, err)
	require.Equal(t, 0.75, record.DailyUsageUSD)
}

func TestUsageBillingRepositoryApply_MixedFundingSharesPlatformQuota(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	userID, keyID, subID := createHybridBillingFixture(t)
	var groupID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT group_id FROM user_subscriptions WHERE id=$1`, subID).Scan(&groupID))
	limit := 1.0
	quota := NewUserPlatformQuotaRepository(client)
	require.NoError(t, quota.BulkInsertInitial(ctx, []UserPlatformQuotaRecord{{UserID: userID, Platform: service.PlatformOpenAI, DailyLimitUSD: &limit}}))
	repo := NewUsageBillingRepository(client, integrationDB)
	standard := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: userID, APIKeyID: keyID, QuotaPlatform: service.PlatformOpenAI, BalanceCost: 0.75}
	_, err := repo.Apply(ctx, standard)
	require.NoError(t, err)
	hybrid := hybridBillingCommand(userID, keyID, subID, groupID, uuid.NewString(), 0.75)
	hybrid.SubscriptionID = nil
	hybrid.SubscriptionCost = 0
	hybrid.QuotaPlatform = service.PlatformOpenAI
	_, err = repo.Apply(ctx, hybrid)
	require.ErrorIs(t, err, service.ErrUserPlatformDailyQuotaExhausted)
	var balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	require.Equal(t, 99.25, balance)
	record, err := quota.GetByUserPlatform(ctx, userID, service.PlatformOpenAI)
	require.NoError(t, err)
	require.Equal(t, 0.75, record.DailyUsageUSD)
	second := *standard
	second.RequestID = uuid.NewString()
	second.BalanceCost = 0.25
	batch, err := repo.ApplyBatch(ctx, []*service.UsageBillingCommand{standard, &second})
	require.NoError(t, err)
	require.False(t, batch[0].Result.Applied)
	require.True(t, batch[1].Result.PlatformQuotaSettled)
	record, err = quota.GetByUserPlatform(ctx, userID, service.PlatformOpenAI)
	require.NoError(t, err)
	require.Equal(t, 1.0, record.DailyUsageUSD)
	another := *standard
	another.RequestID = uuid.NewString()
	_, err = repo.ApplyBatch(ctx, []*service.UsageBillingCommand{&another})
	require.ErrorIs(t, err, service.ErrUserPlatformDailyQuotaExhausted)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	require.Equal(t, 99.0, balance)
}
