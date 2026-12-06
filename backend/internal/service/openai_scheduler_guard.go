package service

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	openAISchedulerGuardTTFT         = 15 * time.Second
	openAISchedulerGuardCooldown     = 10 * time.Minute
	openAISchedulerGuardRedisTimeout = 500 * time.Millisecond
	openAISchedulerGuardMaxSlots     = 2
)

type OpenAISchedulerGuardCache interface {
	OpenAISchedulerGuardAccounts(ctx context.Context) (cooling, recovering []int64, err error)
	OpenAISchedulerGuardBusyProbes(ctx context.Context, recovering []int64, owner string) ([]int64, error)
	AdmitOpenAISchedulerGuardAccount(ctx context.Context, accountID int64, owner string) (allowed, claimed bool, err error)
	ObserveOpenAISchedulerGuardOutput(ctx context.Context, accountID int64, owner string, cooldown time.Duration) error
	ReleaseOpenAISchedulerGuardProbe(ctx context.Context, accountID int64, owner string) error
}

func (s *OpenAIGatewayService) OpenAISchedulerGuardEnabled() bool {
	return s != nil && s.pluginManager.OpenAISchedulerGuardEnabled()
}

// OpenAIAccountConcurrencyLimit is shared by initial selection and later WS turns.
func (s *OpenAIGatewayService) OpenAIAccountConcurrencyLimit(account *Account) int {
	if account == nil {
		return 0
	}
	if s.OpenAISchedulerGuardForAccount(account) && (account.Concurrency <= 0 || account.Concurrency > openAISchedulerGuardMaxSlots) {
		return openAISchedulerGuardMaxSlots
	}
	return account.Concurrency
}

func (s *OpenAIGatewayService) openAISchedulerGuardCache() OpenAISchedulerGuardCache {
	if s.concurrencyService == nil {
		return nil
	}
	cache, _ := s.concurrencyService.cache.(OpenAISchedulerGuardCache)
	return cache
}

func (s *OpenAIGatewayService) selectWithOpenAISchedulerGuard(
	ctx context.Context, groupID *int64, sessionHash string, excluded map[int64]struct{},
	selectAccount func(map[int64]struct{}) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error),
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return nil, OpenAIAccountScheduleDecision{}, fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	cooling, recovering, err := cache.OpenAISchedulerGuardAccounts(readCtx)
	if err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_read_failed", "error", err)
		return nil, OpenAIAccountScheduleDecision{}, fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)
	}
	var probing []int64
	if len(recovering) != 0 {
		probing, err = cache.OpenAISchedulerGuardBusyProbes(readCtx, recovering, openAISchedulerGuardOwner(ctx))
		if err != nil {
			// Terminal admission still checks the lease if the prefilter fails.
			slog.WarnContext(ctx, "openai_scheduler_guard_probe_read_failed", "error", err)
		}
	}
	cancel()
	if len(cooling)+len(probing) == 0 {
		return selectAccount(excluded)
	}
	if sticky := openAISchedulerStickyWritebackFromContext(ctx); sticky != nil && sticky.coolingAccountID == 0 && len(cooling) > 0 {
		if id, err := s.getStickySessionAccountID(ctx, groupID, sessionHash); err == nil && slices.Contains(cooling, id) {
			sticky.coolingAccountID = id
		}
	}
	filtered := make(map[int64]struct{}, len(excluded)+len(cooling)+len(probing))
	maps.Copy(filtered, excluded)
	for _, id := range cooling {
		filtered[id] = struct{}{}
	}
	for _, id := range probing {
		filtered[id] = struct{}{}
	}
	return selectAccount(filtered)
}

type openAISchedulerStickyWritebackKey struct{}

type openAISchedulerStickyWriteback struct {
	coolingAccountID int64
}

func openAISchedulerStickyWritebackFromContext(ctx context.Context) *openAISchedulerStickyWriteback {
	state, _ := ctx.Value(openAISchedulerStickyWritebackKey{}).(*openAISchedulerStickyWriteback)
	return state
}

// WithOpenAISchedulerStickyWriteback defers binding a selected account until
// it has served the Responses request. The existing binding stays readable.
func (s *OpenAIGatewayService) WithOpenAISchedulerStickyWriteback(ctx context.Context, sessionHash string) context.Context {
	if sessionHash == "" || !s.OpenAISchedulerGuardEnabled() || preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return ctx
	}
	if _, ok := s.cache.(GatewayStickySessionCompareCache); !ok {
		return ctx
	}
	return context.WithValue(ctx, openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{})
}

// CommitOpenAISchedulerStickyAccount keeps the account that actually served
// the conversation without overwriting an unrelated concurrent binding.
func (s *OpenAIGatewayService) CommitOpenAISchedulerStickyAccount(ctx context.Context, groupID *int64, sessionHash string, selection *AccountSelectionResult, forwardFailedAccountIDs []int64) error {
	sticky := openAISchedulerStickyWritebackFromContext(ctx)
	if sticky == nil || selection == nil || selection.Account == nil {
		return nil
	}
	replaceable := forwardFailedAccountIDs
	// The replacement passed admission and served the request. A prior binding
	// is replaceable after an account failure or exclusion by shared cooldown.
	if sticky.coolingAccountID > 0 {
		replaceable = append(replaceable, sticky.coolingAccountID)
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAISchedulerGuardRedisTimeout)
	defer cancel()
	return s.compareAndBindOpenAIStickySession(writeCtx, groupID, sessionHash, selection.Account.ID, replaceable)
}

type openAISchedulerGuardOwnerKey struct{}

type openAISchedulerGuardRequest struct {
	owner          string
	probeAccountID atomic.Int64
}

// WithOpenAISchedulerGuardOwner gives each gateway request a server-generated lease owner.
func (s *OpenAIGatewayService) WithOpenAISchedulerGuardOwner(ctx context.Context) context.Context {
	if !s.OpenAISchedulerGuardEnabled() || openAISchedulerGuardRequestFromContext(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, openAISchedulerGuardOwnerKey{}, &openAISchedulerGuardRequest{owner: uuid.NewString()})
}

func openAISchedulerGuardRequestFromContext(ctx context.Context) *openAISchedulerGuardRequest {
	request, _ := ctx.Value(openAISchedulerGuardOwnerKey{}).(*openAISchedulerGuardRequest)
	return request
}

func openAISchedulerGuardOwner(ctx context.Context) string {
	if request := openAISchedulerGuardRequestFromContext(ctx); request != nil {
		return request.owner
	}
	return ""
}

func (s *OpenAIGatewayService) openAISchedulerGuardVeto(ctx context.Context, account *Account) (bool, string) {
	if account == nil || !account.IsOpenAI() || !s.OpenAISchedulerGuardEnabled() {
		return false, ""
	}
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return true, "scheduler_guard_unavailable"
	}
	owner := openAISchedulerGuardOwner(ctx)
	checkCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	allowed, claimed, err := cache.AdmitOpenAISchedulerGuardAccount(checkCtx, account.ID, owner)
	cancel()
	if err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_admission_failed", "account_id", account.ID, "error", err)
		return true, "scheduler_guard_unavailable"
	}
	if !allowed {
		return true, "scheduler_guard_cooling_or_recovering"
	}
	if claimed {
		if request := openAISchedulerGuardRequestFromContext(ctx); request != nil {
			request.probeAccountID.Store(account.ID)
		}
		context.AfterFunc(ctx, func() {
			releaseCtx, cancel := context.WithTimeout(context.Background(), openAISchedulerGuardRedisTimeout)
			defer cancel()
			if err := cache.ReleaseOpenAISchedulerGuardProbe(releaseCtx, account.ID, owner); err != nil {
				slog.Warn("openai_scheduler_guard_release_failed", "account_id", account.ID, "error", err)
			}
		})
	}
	return false, ""
}

// CompleteOpenAISchedulerGuardBufferedProbe confirms recovery after a successful
// buffered response. Buffered responses have no first-output latency sample.
func (s *OpenAIGatewayService) CompleteOpenAISchedulerGuardBufferedProbe(ctx context.Context, account *Account) {
	request := openAISchedulerGuardRequestFromContext(ctx)
	if request == nil || account == nil || account.ID <= 0 || !request.probeAccountID.CompareAndSwap(account.ID, 0) {
		return
	}
	if err := s.updateOpenAISchedulerGuardCooldown(context.WithoutCancel(ctx), account.ID, 0); err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_buffered_probe_failed", "account_id", account.ID, "error", err)
	}
}

// ObserveOpenAISchedulerGuardOutput receives only the first semantic output in an upstream attempt.
func (s *OpenAIGatewayService) ObserveOpenAISchedulerGuardOutput(ctx context.Context, account *Account, elapsed time.Duration) {
	if elapsed < 0 || !s.OpenAISchedulerGuardForAccount(account) || ctx.Err() != nil {
		return
	}
	var cooldown time.Duration
	if elapsed > openAISchedulerGuardTTFT {
		cooldown = openAISchedulerGuardCooldown
	}
	if err := s.updateOpenAISchedulerGuardCooldown(ctx, account.ID, cooldown); err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_observe_failed", "account_id", account.ID, "error", err)
	}
}

func (s *OpenAIGatewayService) updateOpenAISchedulerGuardCooldown(ctx context.Context, accountID int64, cooldown time.Duration) error {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return fmt.Errorf("scheduler cooldown unavailable")
	}
	writeCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	return cache.ObserveOpenAISchedulerGuardOutput(writeCtx, accountID, openAISchedulerGuardOwner(ctx), cooldown)
}

// firstOpenAISchedulerGuardOutput records the first actual model output once.
func (s *OpenAIGatewayService) firstOpenAISchedulerGuardOutput(ctx context.Context, account *Account, started time.Time) func(string, bool) {
	seen := false
	enabled := s.OpenAISchedulerGuardForAccount(account)
	return func(payload string, chat bool) {
		if !enabled || seen {
			return
		}
		if chat {
			seen = openAIChatPayloadHasGuardOutput(payload)
		} else {
			seen = openAIResponsesPayloadHasGuardOutput(payload, "")
		}
		if seen {
			s.ObserveOpenAISchedulerGuardOutput(ctx, account, time.Since(started))
		}
	}
}

func openAIResponsesPayloadHasGuardOutput(payload, eventType string) bool {
	if strings.HasSuffix(eventType, ".delta") || eventType == "" {
		if delta := gjson.Get(payload, "delta"); delta.Type == gjson.String && strings.TrimSpace(delta.String()) == "" {
			return false
		}
	}
	return openAIStreamDataStartsVisibleOutput(payload, eventType)
}

func openAIChatPayloadHasGuardOutput(payload string) bool {
	for _, choice := range gjson.Get(payload, "choices").Array() {
		for _, name := range []string{"delta.content", "delta.refusal", "delta.reasoning_content", "delta.reasoning", "message.content"} {
			if strings.TrimSpace(choice.Get(name).String()) != "" {
				return true
			}
		}
		if len(choice.Get("delta.tool_calls").Array()) > 0 || choice.Get("delta.function_call").IsObject() {
			return true
		}
	}
	return false
}
