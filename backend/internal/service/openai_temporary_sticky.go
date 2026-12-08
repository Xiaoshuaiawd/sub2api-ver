package service

import (
	"context"
	"fmt"
	"math"

	"go.uber.org/zap"
)

type openAITemporaryStickyBinding struct {
	key                 string
	primaryID           int64
	replaceableID       int64
	replaceableRevision string
}

// selectTemporaryStickyAccount only runs after the primary account was bypassed.
// The Redis key also identifies that primary so a concurrent permanent move
// cannot inherit an unrelated temporary binding.
func (s *defaultOpenAIAccountScheduler) selectTemporaryStickyAccount(ctx context.Context, req OpenAIAccountScheduleRequest, primaryID int64) (*AccountSelectionResult, openAITemporaryStickyBinding) {
	state := openAISchedulerStickyWritebackFromContext(ctx)
	cache, ok := s.service.cache.(GatewayTemporaryStickySessionCache)
	if !ok || state == nil || state.apiKeyID <= 0 || primaryID <= 0 || req.SessionHash == "" || req.GuardianParentAccountID > 0 {
		return nil, openAITemporaryStickyBinding{}
	}
	group := derefGroupID(req.GroupID)
	binding := openAITemporaryStickyBinding{
		key:       fmt.Sprintf("openai:temporary:%d:%d:%s:%s", state.apiKeyID, primaryID, req.SessionHash, req.RequestedModel),
		primaryID: primaryID,
	}
	// A retry after 429 or overload goes straight to idle-account ranking.
	// It can still seed a missing temporary binding once the response succeeds.
	if req.idleFailover {
		return nil, binding
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	accountID, revision, err := cache.GetTemporarySessionAccount(readCtx, group, binding.key)
	cancel()
	logOpenAIPromptCacheSticky(ctx, req.GroupID, req.SessionHash, "lookup_temporary", openAIStickyLookupOutcome(accountID, err), accountID,
		zap.Int64("primary_account_id", primaryID))
	if err != nil || accountID <= 0 {
		return nil, binding
	}
	if _, excluded := req.ExcludedIDs[accountID]; excluded || accountID == primaryID {
		binding.replaceableID, binding.replaceableRevision = accountID, revision
		return nil, binding
	}
	if reason := s.service.guardedStickyAccountUnavailableReason(ctx, accountID); reason != "" {
		if reason == "cooling_or_probe_busy" {
			binding.replaceableID, binding.replaceableRevision = accountID, revision
		}
		logOpenAIPromptCacheSticky(ctx, req.GroupID, req.SessionHash, "temporary_eligibility", reason, accountID)
		return nil, binding
	}
	account, _, reason := s.resolveGuardedStickyAccount(ctx, req, accountID)
	if account == nil {
		if reason != "account_read_unavailable" {
			binding.replaceableID, binding.replaceableRevision = accountID, revision
		}
		logOpenAIPromptCacheSticky(ctx, req.GroupID, req.SessionHash, "temporary_eligibility", reason, accountID)
		return nil, binding
	}
	escapeCfg := s.service.openAIStickyEscapeConfig()
	escapeCfg.ttftMs = math.Inf(1) // Slow-output cooldown is shared across instances.
	if reason, _, _, escape := s.shouldEscapeStickyAccount(accountID, escapeCfg); escape && !req.DisableStickyEscape {
		binding.replaceableID, binding.replaceableRevision = accountID, revision
		logOpenAIPromptCacheSticky(ctx, req.GroupID, req.SessionHash, "temporary_eligibility", reason, accountID)
		return nil, binding
	}
	result, acquireErr := s.service.tryAcquireOpenAIWarmAccountSlot(ctx, accountID, account.Concurrency)
	if acquireErr != nil {
		logOpenAIPromptCacheSticky(ctx, req.GroupID, req.SessionHash, "temporary_eligibility", "slot_acquire_error", accountID)
		return nil, binding
	}
	if result == nil || !result.Acquired {
		// An occupied slot is temporary. Borrow another account for this turn
		// while keeping the known warm fallback for the next one.
		logOpenAIPromptCacheSticky(ctx, req.GroupID, req.SessionHash, "temporary_eligibility", "concurrency_full", accountID)
		return nil, binding
	}
	rememberOpenAIWarmAccount(ctx, accountID)
	return attachSelectionProfitGate(ctx, &AccountSelectionResult{
		Account: account, Acquired: true, ReleaseFunc: result.ReleaseFunc,
	}), binding
}

func (s *OpenAIGatewayService) commitOpenAITemporaryStickyAccount(ctx context.Context, groupID *int64, sessionHash string, selection *AccountSelectionResult) error {
	binding := selection.openAITemporarySticky
	if binding.key == "" {
		return nil
	}
	cache, ok := s.cache.(GatewayTemporaryStickySessionCache)
	if !ok {
		return nil
	}
	var replaceable []int64
	if binding.replaceableID > 0 {
		replaceable = []int64{binding.replaceableID}
	}
	accountID := selection.Account.ID
	bound, err := cache.CompareAndBindTemporarySessionAccount(ctx, derefGroupID(groupID), binding.key, accountID, binding.replaceableRevision, openAISchedulerGuardCooldown)
	logOpenAIStickyWrite(ctx, groupID, sessionHash, "compare_and_bind_temporary", bound, err, accountID, openAISchedulerGuardCooldown, replaceable)
	return err
}
