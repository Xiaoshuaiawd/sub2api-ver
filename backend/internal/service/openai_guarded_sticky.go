package service

import (
	"context"
	"errors"
)

// Only authoritative account identity or group changes invalidate the binding.
func (s *defaultOpenAIAccountScheduler) resolveGuardedStickyAccount(ctx context.Context, req OpenAIAccountScheduleRequest, accountID int64) (*Account, bool, string) {
	var account *Account
	var err error
	if s.service.accountRepo != nil {
		account, err = s.service.accountRepo.GetByID(ctx, accountID)
	} else if s.service.schedulerSnapshot != nil {
		account, err = s.service.schedulerSnapshot.GetAccount(ctx, accountID)
	}
	if errors.Is(err, ErrAccountNotFound) {
		return nil, true, "account_removed"
	}
	if err != nil || account == nil {
		return nil, false, "account_read_unavailable"
	}
	if !account.IsOpenAI() {
		return nil, true, "platform_changed"
	}
	if !s.service.openAIAccountMatchesSchedulingGroup(account, req.GroupID) {
		return nil, true, "group_changed"
	}
	if reason := openAICompatibleAccountEligibilityFailureReasonBeforeProfit(ctx, account, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability); reason != "" {
		return nil, false, reason
	}
	if compatible, reason := s.isAccountRequestCompatibleReason(ctx, account, req); !compatible {
		return nil, false, reason
	}
	if !s.isAccountTransportCompatible(account, req.RequiredTransport) {
		return nil, false, "transport_mismatch"
	}
	if s.service.isOpenAIAccountBlockedBySchedulingThreshold(ctx, account) {
		return nil, false, "scheduling_threshold"
	}
	return account, false, ""
}

func (s *OpenAIGatewayService) deleteOpenAIStickyBindingIfMatch(ctx context.Context, groupID *int64, sessionHash string, accountID int64) {
	cache, ok := s.cache.(interface {
		DeleteSessionAccountIDIfMatch(context.Context, int64, string, int64) error
	})
	if !ok {
		return
	}
	group := derefGroupID(groupID)
	err := cache.DeleteSessionAccountIDIfMatch(ctx, group, s.openAISessionCacheKey(sessionHash), accountID)
	outcome := "completed"
	if err != nil {
		outcome = "write_error"
	}
	logOpenAIPromptCacheSticky(ctx, groupID, sessionHash, "delete_primary_if_match", outcome, accountID)
	if s.openAISessionHashReadOldFallbackEnabled() || s.openAISessionHashDualWriteOldEnabled() {
		if key := s.openAILegacySessionCacheKey(ctx, sessionHash); key != "" {
			_ = cache.DeleteSessionAccountIDIfMatch(ctx, group, key, accountID)
		}
	}
}
