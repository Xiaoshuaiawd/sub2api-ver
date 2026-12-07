package service

import (
	"context"
	"errors"
)

// Only authoritative account identity or group changes invalidate the binding.
func (s *defaultOpenAIAccountScheduler) resolveGuardedStickyAccount(ctx context.Context, req OpenAIAccountScheduleRequest, accountID int64) (*Account, bool) {
	var account *Account
	var err error
	if s.service.accountRepo != nil {
		account, err = s.service.accountRepo.GetByID(ctx, accountID)
	} else if s.service.schedulerSnapshot != nil {
		account, err = s.service.schedulerSnapshot.GetAccount(ctx, accountID)
	}
	if err != nil || account == nil {
		return nil, errors.Is(err, ErrAccountNotFound)
	}
	if !account.IsOpenAI() || !s.service.openAIAccountMatchesSchedulingGroup(account, req.GroupID) {
		return nil, true
	}
	if !isOpenAICompatibleAccountEligibleForRequestBeforeProfit(ctx, account, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability) ||
		!s.isAccountRequestCompatible(ctx, account, req) || !s.isAccountTransportCompatible(account, req.RequiredTransport) ||
		s.service.isOpenAIAccountBlockedBySchedulingThreshold(ctx, account) {
		return nil, false
	}
	return account, false
}

func (s *OpenAIGatewayService) deleteOpenAIStickyBindingIfMatch(ctx context.Context, groupID *int64, sessionHash string, accountID int64) {
	cache, ok := s.cache.(interface {
		DeleteSessionAccountIDIfMatch(context.Context, int64, string, int64) error
	})
	if !ok {
		return
	}
	group := derefGroupID(groupID)
	_ = cache.DeleteSessionAccountIDIfMatch(ctx, group, s.openAISessionCacheKey(sessionHash), accountID)
	if s.openAISessionHashReadOldFallbackEnabled() || s.openAISessionHashDualWriteOldEnabled() {
		if key := s.openAILegacySessionCacheKey(ctx, sessionHash); key != "" {
			_ = cache.DeleteSessionAccountIDIfMatch(ctx, group, key, accountID)
		}
	}
}
