package service

import (
	"context"
	"net/http"
)

type openAIIdleFailoverKey struct{}

// WithOpenAIIdleFailover asks the guarded scheduler to select an immediately
// available idle account on the next attempt.
func WithOpenAIIdleFailover(ctx context.Context, failure *UpstreamFailoverError) context.Context {
	if failure == nil || !failure.ShouldRetryNextAccount() || failure.IsCredentialFailure() {
		return ctx
	}
	if failure.StatusCode == http.StatusTooManyRequests || failure.IsOpenAICapacityShed() {
		return context.WithValue(ctx, openAIIdleFailoverKey{}, true)
	}
	return ctx
}

// OpenAISchedulerGuardForAccount reports whether the guard applies to the
// selected upstream account, including in groups with mixed providers.
func (s *OpenAIGatewayService) OpenAISchedulerGuardForAccount(account *Account) bool {
	return account != nil && account.Platform == PlatformOpenAI && s.OpenAISchedulerGuardEnabled()
}

// ShouldReplaceOpenAISchedulerStickyAccount limits lasting session moves to
// account failures that are more than temporary capacity or rate-limit errors.
// It only takes effect on ordinary HTTP Responses requests, the ones that carry
// write-back state; every other request rebinds a session to the account that
// completed a failover.
//
// In cache-first mode a transport fault or upstream 5xx/408 is transient too: the
// failed turn borrows another account, and the session keeps its primary binding
// so the next turn returns to the account that still holds its prompt cache.
// An account that keeps failing leaves the session's path through the transport
// cooldown, the per-model transient cooldown (API-key accounts), temporary-
// unschedulable rules and this node's error-rate sticky escape; the session then
// follows its temporary binding. Other 4xx answers, such as an unknown model or an
// account-scoped body limit, repeat on every turn, so they still rebind.
func (s *OpenAIGatewayService) ShouldReplaceOpenAISchedulerStickyAccount(account *Account, failure *UpstreamFailoverError) bool {
	if !s.OpenAISchedulerGuardForAccount(account) || !failure.ShouldReportAccountScheduleFailure() {
		return false
	}
	if failure.IsCredentialFailure() {
		return true
	}
	if failure.Reason == openAIFirstOutputTimeoutReason {
		return false
	}
	switch failure.StatusCode {
	case http.StatusServiceUnavailable, 529:
		return false
	case http.StatusTooManyRequests:
		if !account.IsOpenAIOAuthLike() {
			return false
		}
		disposition, _ := classifyOpenAIOAuth429(failure.ResponseHeaders, failure.ResponseBody)
		return disposition != openAIOAuth429Transient
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
		return true
	default:
		if failure.StatusCode >= http.StatusInternalServerError || failure.StatusCode == http.StatusRequestTimeout {
			return !s.preserveOpenAICacheAffinity()
		}
		return true
	}
}
