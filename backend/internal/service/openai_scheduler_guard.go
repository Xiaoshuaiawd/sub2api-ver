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

// OpenAICacheAffinityCache is the guard storage used in cache-first mode.
type OpenAICacheAffinityCache interface {
	// OpenAISchedulerGuardNewSessionAccounts lists the accounts a new session
	// should avoid: hard cooldowns plus slow-output marks.
	OpenAISchedulerGuardNewSessionAccounts(context.Context) (cooling, recovering []int64, err error)
	// ObserveOpenAISchedulerGuardLatency records a request's first real output.
	// A slow output only marks the account for new-session placement.
	ObserveOpenAISchedulerGuardLatency(ctx context.Context, accountID int64, owner string, slow bool) error
	// ObserveOpenAISchedulerGuardTimeout records a request that timed out with no
	// output. It marks the account for new-session placement, and re-arms the hard
	// cooldown when the request was the account's recovery probe.
	ObserveOpenAISchedulerGuardTimeout(ctx context.Context, accountID int64, owner string, cooldown time.Duration) error
}

// errOpenAISchedulerGuardUnavailable is returned when the cooldown state cannot be
// read for a new placement. It still matches ErrNoAvailableAccounts, but callers
// must not retry: the retry would hit the same unreadable store.
var errOpenAISchedulerGuardUnavailable = fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)

// preserveOpenAICacheAffinity reports whether the guard runs cache-first.
//
// A session's prompt cache lives on the account that served it, so moving a warm
// session costs a full cold prefill. In this mode the guard therefore:
//   - treats slow first output as a placement hint for new sessions only, on every
//     transport, and never lets latency evict a session that is already bound;
//   - keeps a warm session on its account when the guard state cannot be read;
//   - on ordinary HTTP Responses requests (the ones that carry write-back state:
//     no previous_response_id, not compact, image or native v2), lets transient
//     failures borrow another account for one turn instead of rebinding the
//     session for good. Everything else rebinds on a successful failover, as before.
//
// Hard cooldowns still come from upstream errors (429, overload) and still move
// warm sessions, because those accounts cannot serve the request at all. A first
// output timeout is also a failure: it re-arms a failed recovery probe, but a
// timeout on an ordinary request only marks the account for new placements.
// gateway.openai_scheduler.preserve_cache_affinity=false restores the previous
// behavior, where one slow output cools the whole account for ten minutes.
func (s *OpenAIGatewayService) preserveOpenAICacheAffinity() bool {
	if s == nil || s.cfg == nil || !s.cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity || !s.OpenAISchedulerGuardEnabled() {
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

// openAISchedulerGuardExclusions adds the accounts the guard keeps out of new
// placements to excluded. avoidSlow also excludes accounts marked for a recent
// slow first output; callers retry without it when that leaves nothing, because
// a slow pool is better than an unavailable one.
func (s *OpenAIGatewayService) openAISchedulerGuardExclusions(ctx context.Context, excluded map[int64]struct{}, avoidSlow bool) (map[int64]struct{}, error) {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return nil, errOpenAISchedulerGuardUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	var cooling, recovering []int64
	var err error
	if avoidSlow && s.preserveOpenAICacheAffinity() {
		cooling, recovering, err = cache.(OpenAICacheAffinityCache).OpenAISchedulerGuardNewSessionAccounts(readCtx)
	} else {
		cooling, recovering, err = cache.OpenAISchedulerGuardAccounts(readCtx)
	}
	if err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_read_failed", "error", err)
		return nil, errOpenAISchedulerGuardUnavailable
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
		if s.preserveOpenAICacheAffinity() {
			// The cooldown is advisory. A slow or failed read must not move a warm
			// session off the account that holds its prompt cache; terminal admission
			// and the upstream response still handle a genuinely unusable account.
			return ""
		}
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

// ProvisionalBindOpenAISchedulerStickyAccount writes a short-lived placeholder
// binding immediately after a new session is assigned to an account, before the
// slot is acquired. Concurrent requests that arrive during the slot-wait window
// (up to 1.5 s for warm accounts) read the placeholder and route to the same
// account, avoiding a cold prefill on the second request.
//
// The binding is overwritten by CommitOpenAISchedulerStickyAccount on success.
// A failed or cancelled request lets it expire on its own (TTL = 30 s), so a
// permanent bad binding is never written. The call is best-effort: Redis errors
// are logged and ignored.
func (s *OpenAIGatewayService) ProvisionalBindOpenAISchedulerStickyAccount(ctx context.Context, groupID *int64, sessionHash string, selection *AccountSelectionResult) {
	if openAISchedulerStickyWritebackFromContext(ctx) == nil || selection == nil || selection.Account == nil {
		return
	}
	if sessionHash == "" || selection.PreservesStickyBinding() {
		return
	}
	cache, ok := s.cache.(GatewayStickySessionCompareCache)
	if !ok {
		return
	}
	const provisionalTTL = 30 * time.Second
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAISchedulerGuardRedisTimeout)
	defer cancel()
	bound, err := cache.CompareAndBindSessionAccountID(writeCtx, derefGroupID(groupID), s.openAISessionCacheKey(sessionHash), selection.Account.ID, nil, provisionalTTL)
	logOpenAIStickyWrite(ctx, groupID, sessionHash, "provisional_bind", bound, err, selection.Account.ID, provisionalTTL, nil)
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

// openAISchedulerGuardVeto is the terminal admission check, run once a slot is
// held. It only enforces hard cooldowns and the recovery-probe lease. Slow-output
// marks steer new-session placement at selection time instead: applying them here
// as well would reject a warm session on its own account.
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
		if s.preserveOpenAICacheAffinity() {
			// Unreadable guard state must not reroute a session away from its warm
			// account. A genuinely cooling account answers with an error that fails
			// over normally.
			return false, ""
		}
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
	if s.preserveOpenAICacheAffinity() {
		writeCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
		defer cancel()
		slow := elapsed >= openAISchedulerGuardTTFT
		err := s.openAISchedulerGuardCache().(OpenAICacheAffinityCache).ObserveOpenAISchedulerGuardLatency(writeCtx, account.ID, openAISchedulerGuardOwner(ctx), slow)
		if slow || err != nil {
			logger.FromContext(ctx).Info("openai.prompt_cache_trace_latency_guard", zap.Int64("account_id", account.ID),
				zap.Int64("actual_first_output_ms", elapsed.Milliseconds()), zap.Bool("slow", slow), zap.Bool("write_error", err != nil))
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

// ObserveOpenAISchedulerGuardFirstOutputTimeout records a request that produced no
// output before the configured first-output deadline. Unlike a slow output it is a
// failure, so it must never settle a recovery probe. In cache-first mode a failed
// probe re-arms the hard cooldown and any other timeout only steers new sessions
// away; the legacy mode keeps the account-wide cooldown.
func (s *OpenAIGatewayService) ObserveOpenAISchedulerGuardFirstOutputTimeout(ctx context.Context, account *Account, elapsed time.Duration) {
	if elapsed < openAISchedulerGuardTTFT {
		return
	}
	if !s.preserveOpenAICacheAffinity() {
		s.ObserveOpenAISchedulerGuardOutput(ctx, account, elapsed)
		return
	}
	if !s.OpenAISchedulerGuardForAccount(account) || ctx.Err() != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	err := s.openAISchedulerGuardCache().(OpenAICacheAffinityCache).ObserveOpenAISchedulerGuardTimeout(writeCtx, account.ID, openAISchedulerGuardOwner(ctx), openAISchedulerGuardCooldown)
	logger.FromContext(ctx).Info("openai.prompt_cache_trace_latency_guard", zap.Int64("account_id", account.ID),
		zap.Int64("elapsed_ms", elapsed.Milliseconds()), zap.Bool("first_output_timeout", true), zap.Bool("write_error", err != nil))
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
