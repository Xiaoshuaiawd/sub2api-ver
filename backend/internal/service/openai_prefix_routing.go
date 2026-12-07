package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type OpenAISharedPrefixRoutingCache interface {
	GetSharedPrefixSession(ctx context.Context, scope string) (string, error)
	ClaimSharedPrefixSession(ctx context.Context, scope, route string, ttl time.Duration) (string, error)
}

type openAISharedPrefixRoutingKey struct{}

type openAISharedPrefixRouting struct {
	scope               string
	route               string
	replaceRevision     string
	primaryLookupFailed bool
	active              bool
	aliasExists         bool
}

func openAIPrefixRoutingFromContext(ctx context.Context) *openAISharedPrefixRouting {
	state, _ := ctx.Value(openAISharedPrefixRoutingKey{}).(*openAISharedPrefixRouting)
	return state
}

// PrepareOpenAISharedPrefixRouting keeps each caller's session and cache key
// intact while a scoped routing ID steers equivalent prefixes to warm servers.
func (s *OpenAIGatewayService) PrepareOpenAISharedPrefixRouting(c *gin.Context, body []byte, sessionHash string) {
	if s.cfg == nil || s.cfg.Gateway.OpenAISharedPrefixRoutingPercent <= 0 || !s.OpenAISchedulerGuardEnabled() ||
		sessionHash == "" || explicitOpenAIHeaderSessionID(c) != "" {
		return
	}
	apiKeyID := getAPIKeyIDFromContext(c)
	allowed := s.cfg.Gateway.OpenAISharedPrefixRoutingAPIKeyIDs
	if apiKeyID <= 0 || len(allowed) == 0 || !slices.Contains(allowed, apiKeyID) {
		return
	}
	sum := sha256.Sum256([]byte(sessionHash))
	bucket := binary.BigEndian.Uint64(sum[:8])
	if int(bucket%100) >= s.cfg.Gateway.OpenAISharedPrefixRoutingPercent {
		return
	}
	cache, ok := s.cache.(OpenAISharedPrefixRoutingCache)
	if !ok {
		return
	}
	request := parseRawJSONView(body)
	if len(body) >= 65536 {
		logger.FromContext(c.Request.Context()).Info("openai.prefix_routing_candidate",
			zap.Int64("api_key_id", apiKeyID),
			zap.Bool("store_false", request.Get("store").Type == gjson.False),
			zap.Bool("has_conversation", request.Get("conversation").Exists()),
			zap.Bool("has_previous_response", request.Get("previous_response_id").String() != ""),
			zap.Bool("has_metadata_session", request.Get("client_metadata.session_id").String() != ""),
			zap.Bool("input_string", request.Get("input").Type == gjson.String),
			zap.Int64("input_items", request.Get("input.#").Int()),
			zap.Int64("first_content_parts", request.Get("input.0.content.#").Int()),
			zap.String("first_part_type", request.Get("input.0.content.0.type").String()),
			zap.String("second_part_type", request.Get("input.0.content.1.type").String()),
			zap.Bool("functions_present", request.Get("functions").Exists()),
			zap.Int64("tools", request.Get("tools.#").Int()),
			zap.Bool("has_turn_state", c.GetHeader(openAICodexTurnStateHeader) != ""))
	}
	if request.Get("store").Type != gjson.False || request.Get("background").Bool() ||
		request.Get("previous_response_id").String() != "" || request.Get("conversation").Exists() ||
		request.Get("client_metadata.session_id").String() != "" {
		return
	}
	scope := fmt.Sprintf("%d:%d:%s:%s", apiKeyID, getOpenAIGroupIDFromContext(c), request.Get("model").String(), sessionHash)
	readCtx, cancel := context.WithTimeout(c.Request.Context(), openAISchedulerGuardRedisTimeout)
	route, err := cache.GetSharedPrefixSession(readCtx, scope)
	cancel()
	if err != nil {
		return
	}
	aliasExists := route != ""
	if route == "" {
		if c.GetHeader(openAICodexTurnStateHeader) != "" || request.Get("tools.#").Int() != 0 || request.Get("functions").Exists() {
			return
		}
		input := request.Get("input")
		text := ""
		if input.Type == gjson.String {
			text = input.String()
		} else if input.IsArray() && input.Get("#").Int() == 1 {
			item := input.Get("0")
			if item.Get("role").String() != "user" {
				return
			}
			content := item.Get("content")
			if content.IsArray() {
				statelessParts := true
				content.ForEach(func(index, part gjson.Result) bool {
					switch part.Get("type").String() {
					case "input_text":
						statelessParts = part.Get("text").Type == gjson.String
					case "input_image":
						// Image suffixes are always sent in full. They may differ
						// while the earlier text prefix remains cacheable.
						statelessParts = index.Int() > 0 && part.Get("image_url").Type == gjson.String && part.Get("image_url").String() != ""
					default:
						statelessParts = false
					}
					return statelessParts
				})
				if !statelessParts {
					return
				}
			}
			text = openAIPreludeContentText(item).String()
		}
		if len(text) < 65536 {
			return
		}
		prefix := sha256.New()
		for _, name := range []string{"model", "instructions", "reasoning", "text", "parallel_tool_calls", "tool_choice", "context_management", "prompt_cache_options", "prompt_cache_retention"} {
			_, _ = io.WriteString(prefix, hashOpenAICanonicalTraceValue(request.Get(name).Raw))
			_, _ = prefix.Write([]byte{0})
		}
		_, _ = io.WriteString(prefix, text[:65536])
		route = fmt.Sprintf("%d:%d:%x:%d", apiKeyID, getOpenAIGroupIDFromContext(c), prefix.Sum(nil), binary.BigEndian.Uint64(sum[8:16])%4)
		if s.cfg.Gateway.OpenAISharedPrefixMessageBoundary && request.Get("instructions").String() == "" &&
			!request.Get("input.0.id").Exists() && len(openAISharedPrefixTextBoundaries(text)) > 0 {
			route = "message-boundary-v1:" + route
		}
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), openAISharedPrefixRoutingKey{}, &openAISharedPrefixRouting{scope: scope, route: route, active: aliasExists, aliasExists: aliasExists}))
}

func (s *OpenAIGatewayService) activateSharedPrefixRouting(ctx context.Context, state *openAISharedPrefixRouting, accountID int64, lookupErr error) {
	state.primaryLookupFailed = lookupErr != nil && !errors.Is(lookupErr, ErrStickySessionNotFound)
	if state.aliasExists || state.primaryLookupFailed || accountID > 0 {
		return
	}
	cache, ok := s.cache.(OpenAISharedPrefixRoutingCache)
	if !ok {
		return
	}
	claimCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	route, err := cache.ClaimSharedPrefixSession(claimCtx, state.scope, state.route, s.openAIWSSessionStickyTTL())
	cancel()
	if err != nil || route == "" {
		state.primaryLookupFailed = true
		return
	}
	state.route, state.active, state.aliasExists = route, true, true
}

func (s *defaultOpenAIAccountScheduler) selectBySharedPrefix(ctx context.Context, req OpenAIAccountScheduleRequest) *AccountSelectionResult {
	state := openAIPrefixRoutingFromContext(ctx)
	cache, ok := s.service.cache.(GatewayTemporaryStickySessionCache)
	if state == nil || !state.active || !ok || state.primaryLookupFailed || req.StickyAccountID > 0 || req.GuardianParentAccountID > 0 || req.PreviousResponseID != "" || req.idleFailover || len(req.ExcludedIDs) > 0 {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, openAISchedulerGuardRedisTimeout)
	accountID, revision, err := cache.GetTemporarySessionAccount(readCtx, derefGroupID(req.GroupID), "openai:prefix-routing:"+state.route)
	cancel()
	if err != nil || accountID <= 0 {
		return nil
	}
	prefixReq := req
	prefixReq.StickyAccountID, prefixReq.PreserveStickyBinding = accountID, true
	selection, escaped, err := s.selectBySessionHash(ctx, prefixReq)
	if err != nil {
		return nil
	}
	if escaped {
		// A busy account's warm binding remains available for later requests.
		if reason := s.service.guardedStickyAccountUnavailableReason(ctx, accountID); reason == "cooling_or_probe_busy" {
			state.replaceRevision = revision
		}
	}
	if selection == nil && state.replaceRevision == "" {
		if account, _, reason := s.resolveGuardedStickyAccount(ctx, req, accountID); account == nil && reason != "account_read_unavailable" {
			state.replaceRevision = revision
		}
	}
	return selection
}

func (s *OpenAIGatewayService) CommitOpenAISharedPrefixRouting(ctx context.Context, groupID *int64, accountID int64) {
	state := openAIPrefixRoutingFromContext(ctx)
	cache, ok := s.cache.(OpenAISharedPrefixRoutingCache)
	accounts, accountsOK := s.cache.(GatewayTemporaryStickySessionCache)
	if state == nil || !state.active || !ok || !accountsOK {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAISchedulerGuardRedisTimeout)
	defer cancel()
	if _, err := cache.ClaimSharedPrefixSession(writeCtx, state.scope, state.route, s.openAIWSSessionStickyTTL()); err != nil {
		logger.FromContext(ctx).Warn("openai.prefix_routing_alias_write_failed", zap.Error(err))
	}
	if _, err := accounts.CompareAndBindTemporarySessionAccount(writeCtx, derefGroupID(groupID), "openai:prefix-routing:"+state.route, accountID, state.replaceRevision, openAISchedulerGuardCooldown); err != nil {
		logger.FromContext(ctx).Warn("openai.prefix_routing_account_write_failed", zap.Error(err))
	}
}

func applyOpenAISharedPrefixRoutingHeader(ctx context.Context, headers http.Header, account *Account, apiKeyID int64, model string) {
	state := openAIPrefixRoutingFromContext(ctx)
	if state == nil || !state.active || account == nil || !account.UsesOpenAICodexProtocol() {
		return
	}
	headers.Set("session_id", isolateOpenAIUpstreamSessionID(apiKeyID, account, "prefix-routing:"+state.route+":"+strings.TrimSpace(model)))
}
