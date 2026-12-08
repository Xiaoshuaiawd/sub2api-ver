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

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const (
	openAISchedulerGuardTTFT          = 20 * time.Second
	openAISchedulerGuardCooldown      = 10 * time.Minute
	openAISchedulerGuardOverloadPause = 30 * time.Second
	openAISchedulerGuardRedisTimeout  = 500 * time.Millisecond
)

type OpenAISchedulerGuardCache interface {
	OpenAISchedulerGuardAccountAvailable(context.Context, int64, string) (bool, error)
	OpenAISchedulerGuardAccounts(ctx context.Context) (cooling, recovering []int64, err error)
	OpenAISchedulerGuardBusyProbes(ctx context.Context, recovering []int64, owner string) ([]int64, error)
	AdmitOpenAISchedulerGuardAccount(ctx context.Context, accountID int64, owner string) (allowed, claimed bool, err error)
	ObserveOpenAISchedulerGuardOutput(ctx context.Context, accountID int64, owner string, cooldown time.Duration) error
	ReleaseOpenAISchedulerGuardProbe(ctx context.Context, accountID int64, owner string) error
}

type OpenAICacheAffinityCache interface {
	OpenAISchedulerGuardNewSessionAccounts(context.Context) (cooling, recovering []int64, err error)
	AdmitOpenAISchedulerGuardNewSessionAccount(context.Context, int64, string) (allowed, claimed bool, err error)
	ObserveOpenAISchedulerGuardLatency(context.Context, int64, string, bool) (hard bool, err error)
}

// Only the HTTP Responses scope can prove primary/temporary session affinity.
// WS, previous_response_id, image and compact paths retain their existing guard.
func (s *OpenAIGatewayService) preserveOpenAICacheAffinity(ctx context.Context) bool {
	if s == nil || s.cfg == nil || !s.cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity || !s.OpenAISchedulerGuardEnabled() || openAISchedulerStickyWritebackFromContext(ctx) == nil {
		return false
	}
	_, ok := s.openAISchedulerGuardCache().(OpenAICacheAffinityCache)
	return ok
}

func (s *OpenAIGatewayService) OpenAISchedulerGuardEnabled() bool {
	return s != nil && s.pluginManager.OpenAISchedulerGuardEnabled()
}

func (s *OpenAIGatewayService) openAISchedulerGuardCache() OpenAISchedulerGuardCache {
	if s.concurrencyService == nil {
		return nil
	}
	cache, _ := s.concurrencyService.cache.(OpenAISchedulerGuardCache)
	return cache
}

func (s *OpenAIGatewayService) openAISchedulerGuardExclusions(ctx context.Context, excluded map[int64]struct{}) (map[int64]struct{}, error) {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return nil, fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	var cooling, recovering []int64
	var err error
	if s.preserveOpenAICacheAffinity(ctx) {
		cooling, recovering, err = cache.(OpenAICacheAffinityCache).OpenAISchedulerGuardNewSessionAccounts(readCtx)
	} else {
		cooling, recovering, err = cache.OpenAISchedulerGuardAccounts(readCtx)
	}
	if err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_read_failed", "error", err)
		return nil, fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)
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
		return excluded, nil
	}
	filtered := make(map[int64]struct{}, len(excluded)+len(cooling)+len(probing))
	maps.Copy(filtered, excluded)
	for _, id := range cooling {
		filtered[id] = struct{}{}
	}
	for _, id := range probing {
		filtered[id] = struct{}{}
	}
	return filtered, nil
}

// OpenAI sticky lookups only need to read the bound account's cooldown.
func (s *OpenAIGatewayService) guardedStickyAccountUnavailableReason(ctx context.Context, accountID int64) string {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return "cooldown_store_unavailable"
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	available, err := cache.OpenAISchedulerGuardAccountAvailable(readCtx, accountID, openAISchedulerGuardOwner(ctx))
	if err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_sticky_read_failed", "account_id", accountID, "error", err)
		return "cooldown_read_error"
	}
	if !available {
		return "cooling_or_probe_busy"
	}
	return ""
}

type openAISchedulerStickyWritebackKey struct{}

type openAISchedulerStickyWriteback struct {
	apiKeyID      int64
	warmAccountID atomic.Int64
	warmWaitUntil atomic.Int64
}

func openAISchedulerStickyWritebackFromContext(ctx context.Context) *openAISchedulerStickyWriteback {
	state, _ := ctx.Value(openAISchedulerStickyWritebackKey{}).(*openAISchedulerStickyWriteback)
	return state
}

// WithOpenAISchedulerStickyWriteback defers binding a selected account until
// it has served the Responses request. The existing binding stays readable.
func (s *OpenAIGatewayService) WithOpenAISchedulerStickyWriteback(ctx context.Context, sessionHash string, apiKeyID int64) context.Context {
	if sessionHash == "" || !s.OpenAISchedulerGuardEnabled() || preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return ctx
	}
	if _, ok := s.cache.(GatewayStickySessionCompareCache); !ok {
		return ctx
	}
	return context.WithValue(ctx, openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{apiKeyID: apiKeyID})
}

// CommitOpenAISchedulerStickyAccount binds a successful account for a new
// session or replaces an existing binding after an eligible account failure.
func (s *OpenAIGatewayService) CommitOpenAISchedulerStickyAccount(ctx context.Context, groupID *int64, sessionHash string, selection *AccountSelectionResult, replaceableAccountIDs []int64) error {
	if openAISchedulerStickyWritebackFromContext(ctx) == nil || selection == nil || selection.Account == nil {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAISchedulerGuardRedisTimeout)
	defer cancel()
	binding := selection.openAITemporarySticky
	if binding.key != "" && !slices.Contains(replaceableAccountIDs, binding.primaryID) {
		// A temporary success must not become primary when the modern key is
		// missing or expired and the primary binding only exists as legacy state.
		return s.commitOpenAITemporaryStickyAccount(writeCtx, groupID, sessionHash, selection)
	}
	return s.compareAndBindOpenAIStickySession(writeCtx, groupID, sessionHash, selection.Account.ID, replaceableAccountIDs)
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
	var allowed, claimed bool
	var err error
	state := openAISchedulerStickyWritebackFromContext(ctx)
	if s.preserveOpenAICacheAffinity(ctx) && state.warmAccountID.Load() != account.ID {
		allowed, claimed, err = cache.(OpenAICacheAffinityCache).AdmitOpenAISchedulerGuardNewSessionAccount(checkCtx, account.ID, owner)
	} else {
		allowed, claimed, err = cache.AdmitOpenAISchedulerGuardAccount(checkCtx, account.ID, owner)
	}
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
	if err := s.updateOpenAISchedulerGuardCooldown(context.WithoutCancel(ctx), account.ID, 0, "buffered_probe_success"); err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_buffered_probe_failed", "account_id", account.ID, "error", err)
	}
}

// ObserveOpenAISchedulerGuardOutput receives only the first semantic output in an upstream attempt.
func (s *OpenAIGatewayService) ObserveOpenAISchedulerGuardOutput(ctx context.Context, account *Account, elapsed time.Duration) {
	if elapsed < 0 || !s.OpenAISchedulerGuardForAccount(account) || ctx.Err() != nil {
		return
	}
	if s.preserveOpenAICacheAffinity(ctx) {
		writeCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
		defer cancel()
		slow := elapsed >= openAISchedulerGuardTTFT
		hard, err := s.openAISchedulerGuardCache().(OpenAICacheAffinityCache).ObserveOpenAISchedulerGuardLatency(writeCtx, account.ID, openAISchedulerGuardOwner(ctx), slow)
		if slow || err != nil {
			logger.FromContext(ctx).Info("openai.prompt_cache_trace_latency_guard", zap.Int64("account_id", account.ID),
				zap.Int64("actual_first_output_ms", elapsed.Milliseconds()), zap.Bool("hard_cooldown", hard), zap.Bool("write_error", err != nil))
		}
		return
	}
	var cooldown time.Duration
	if elapsed >= openAISchedulerGuardTTFT {
		cooldown = openAISchedulerGuardCooldown
	}
	if err := s.updateOpenAISchedulerGuardCooldown(ctx, account.ID, cooldown, "first_output"); err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_observe_failed", "account_id", account.ID, "error", err)
	}
}

func (s *OpenAIGatewayService) updateOpenAISchedulerGuardCooldown(ctx context.Context, accountID int64, cooldown time.Duration, reason string) error {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return fmt.Errorf("scheduler cooldown unavailable")
	}
	writeCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	err := cache.ObserveOpenAISchedulerGuardOutput(writeCtx, accountID, openAISchedulerGuardOwner(ctx), cooldown)
	if openAIPromptCacheTraceEnabled(ctx) && (cooldown > 0 || reason == "buffered_probe_success" || err != nil) {
		requestID, _ := ctx.Value(ctxkey.RequestID).(string)
		logger.FromContext(ctx).Info("openai.prompt_cache_trace_cooldown",
			zap.String("request_id", requestID), zap.Int64("account_id", accountID), zap.String("reason", reason),
			zap.Int64("cooldown_ms", cooldown.Milliseconds()), zap.Bool("write_error", err != nil))
	}
	return err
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
