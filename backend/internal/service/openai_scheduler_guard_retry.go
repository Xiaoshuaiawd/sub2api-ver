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
	default:
		return true
	}
}
