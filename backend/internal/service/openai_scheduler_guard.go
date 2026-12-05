package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	openAISchedulerGuardTTFT         = 15 * time.Second
	openAISchedulerGuardCooldown     = 10 * time.Minute
	openAISchedulerGuardRedisTimeout = 500 * time.Millisecond
)

type OpenAISchedulerGuardCache interface {
	OpenAISchedulerGuardAccounts(ctx context.Context) (cooling, recovering []int64, err error)
	AdmitOpenAISchedulerGuardAccount(ctx context.Context, accountID int64, owner string) (allowed, claimed bool, err error)
	ObserveOpenAISchedulerGuardOutput(ctx context.Context, accountID int64, owner string, cooldown time.Duration) error
	ReleaseOpenAISchedulerGuardProbe(ctx context.Context, accountID int64, owner string) error
}

type openAISchedulerGuardPool struct {
	cooling, recovering []int64
}

func (p openAISchedulerGuardPool) exclude(excluded map[int64]struct{}, allowRecovery bool) map[int64]struct{} {
	ids := make(map[int64]struct{}, len(excluded)+len(p.cooling)+len(p.recovering))
	maps.Copy(ids, excluded)
	for _, id := range p.cooling {
		ids[id] = struct{}{}
	}
	if !allowRecovery {
		for _, id := range p.recovering {
			ids[id] = struct{}{}
		}
	}
	return ids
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

func (s *OpenAIGatewayService) selectWithOpenAISchedulerGuard(
	ctx context.Context, excluded map[int64]struct{},
	selectAccount func(map[int64]struct{}) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error),
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return nil, OpenAIAccountScheduleDecision{}, fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	cooling, recovering, err := cache.OpenAISchedulerGuardAccounts(readCtx)
	cancel()
	if err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_read_failed", "error", err)
		return nil, OpenAIAccountScheduleDecision{}, fmt.Errorf("%w: scheduler cooldown unavailable", ErrNoAvailableAccounts)
	}
	if len(cooling) == 0 && len(recovering) == 0 {
		return selectAccount(excluded)
	}
	pool := openAISchedulerGuardPool{cooling: cooling, recovering: recovering}
	result, decision, err := selectAccount(pool.exclude(excluded, false))
	if len(recovering) == 0 || (!errors.Is(err, ErrNoAvailableAccounts) && !errors.Is(err, ErrNoAvailableCompactAccounts)) {
		return result, decision, err
	}
	return selectAccount(pool.exclude(excluded, true))
}

type openAISchedulerGuardOwnerKey struct{}

// WithOpenAISchedulerGuardOwner gives each gateway request a server-generated lease owner.
func (s *OpenAIGatewayService) WithOpenAISchedulerGuardOwner(ctx context.Context) context.Context {
	if !s.OpenAISchedulerGuardEnabled() || openAISchedulerGuardOwner(ctx) != "" {
		return ctx
	}
	return context.WithValue(ctx, openAISchedulerGuardOwnerKey{}, uuid.NewString())
}

func openAISchedulerGuardOwner(ctx context.Context) string {
	owner, _ := ctx.Value(openAISchedulerGuardOwnerKey{}).(string)
	return owner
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

// ObserveOpenAISchedulerGuardOutput receives only the first semantic output in an upstream attempt.
func (s *OpenAIGatewayService) ObserveOpenAISchedulerGuardOutput(ctx context.Context, account *Account, elapsed time.Duration) {
	if elapsed < 0 || !s.OpenAISchedulerGuardForAccount(account) || ctx.Err() != nil {
		return
	}
	cache := s.openAISchedulerGuardCache()
	if cache == nil {
		return
	}
	var cooldown time.Duration
	if elapsed > openAISchedulerGuardTTFT {
		cooldown = openAISchedulerGuardCooldown
	}
	writeCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	defer cancel()
	if err := cache.ObserveOpenAISchedulerGuardOutput(writeCtx, account.ID, openAISchedulerGuardOwner(ctx), cooldown); err != nil {
		slog.WarnContext(ctx, "openai_scheduler_guard_observe_failed", "account_id", account.ID, "error", err)
	}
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
