package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const (
	openAIPromptCacheTraceMinBodyBytes    = 64 << 10
	openAIPromptCacheTraceMaxItems        = 1024
	openAIPromptCacheTraceCanonicalBudget = 2 << 20
)

type openAIPromptCacheTraceKey struct{}

func openAIPromptCacheTraceEnabled(ctx context.Context) bool {
	return ctx != nil && ctx.Value(openAIPromptCacheTraceKey{}) == true
}

// TraceOpenAIPromptCacheIngress records the client body before gateway rewrites.
// The context only retains the trace flag, never client prompts or identifiers.
func TraceOpenAIPromptCacheIngress(c *gin.Context, body []byte, stickySessionHash string) {
	if len(body) < openAIPromptCacheTraceMinBodyBytes {
		return
	}
	ctx := c.Request.Context()
	log := logger.FromContext(ctx)
	if !log.Core().Enabled(zap.InfoLevel) {
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(ctx, openAIPromptCacheTraceKey{}, true))
	if entry := log.Check(zap.InfoLevel, "openai.prompt_cache_trace_ingress"); entry != nil {
		requestID, _ := ctx.Value(ctxkey.RequestID).(string)
		fields := []zap.Field{
			zap.String("request_id", requestID),
			zap.Int64("api_key_id", getAPIKeyIDFromContext(c)),
			zap.String("sticky_session_sha256", hashOpenAIPromptCacheTraceValue(stickySessionHash)),
			zap.String("client_session_sha256", hashOpenAIPromptCacheTraceValue(explicitOpenAIHeaderSessionID(c))),
		}
		entry.Write(appendOpenAIPromptCacheTraceSnapshot(fields, c.Request.Header, body)...)
	}
}

func recordOpenAIPromptCacheTraceAttempt(c *gin.Context, upstream *http.Request, body []byte, response *http.Response, transportErr error, start time.Time, transport string) {
	if c == nil || c.Request == nil || !openAIPromptCacheTraceEnabled(c.Request.Context()) {
		return
	}
	value, _ := c.Get(openAIPromptCacheDiagnosticKey)
	diagnostic, ok := value.(*openAIPromptCacheDiagnostic)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if entry := logger.FromContext(ctx).Check(zap.InfoLevel, "openai.prompt_cache_trace_attempt"); entry != nil {
		requestID, _ := ctx.Value(ctxkey.RequestID).(string)
		fields := []zap.Field{
			zap.String("request_id", requestID),
			zap.Int64("account_id", diagnostic.accountID),
			zap.Int("upstream_attempt", diagnostic.attempt),
			zap.String("transport", transport),
			zap.Bool("transport_error", transportErr != nil),
			zap.Int64("upstream_headers_ms", time.Since(start).Milliseconds()),
		}
		if state := openAIPrefixRoutingFromContext(ctx); state != nil {
			fields = append(fields, zap.Bool("shared_prefix_routing_active", state.active))
			if state.active {
				fields = append(fields, zap.String("shared_prefix_route_sha256", hashOpenAIPromptCacheTraceValue(state.route)))
			}
		}
		if response != nil {
			fields = append(fields, zap.Int("upstream_status", response.StatusCode),
				zap.String("upstream_http_protocol", response.Proto),
				zap.String("upstream_request_id", response.Header.Get("x-request-id")))
		}
		entry.Write(appendOpenAIPromptCacheTraceSnapshot(fields, upstream.Header, body)...)
	}
}

// TraceOpenAIPromptCacheForwardResult captures stream outcomes that are only
// known after HTTP headers have arrived, including failover on a terminal event.
func TraceOpenAIPromptCacheForwardResult(c *gin.Context, accountID int64, start time.Time, result *OpenAIForwardResult, forwardErr error, spacePreludeMs *int) {
	ctx := c.Request.Context()
	if !openAIPromptCacheTraceEnabled(ctx) {
		return
	}
	entry := logger.FromContext(ctx).Check(zap.InfoLevel, "openai.prompt_cache_trace_forward_result")
	if entry == nil {
		return
	}
	requestID, _ := ctx.Value(ctxkey.RequestID).(string)
	fields := []zap.Field{
		zap.String("request_id", requestID),
		zap.Int64("account_id", accountID),
		zap.Int64("forward_duration_ms", time.Since(start).Milliseconds()),
		zap.Bool("forward_error", forwardErr != nil),
	}
	value, _ := c.Get(openAIPromptCacheDiagnosticKey)
	if diagnostic, ok := value.(*openAIPromptCacheDiagnostic); ok && diagnostic.accountID == accountID {
		fields = append(fields, zap.Int("upstream_attempt", diagnostic.attempt))
	}
	if result != nil {
		fields = append(fields, zap.Bool("client_disconnected", result.ClientDisconnect), zap.Intp("first_token_ms", result.FirstTokenMs))
	}
	if spacePreludeMs != nil {
		fields = append(fields, zap.Int("space_prelude_ms", *spacePreludeMs))
	}
	var failover *UpstreamFailoverError
	if errors.As(forwardErr, &failover) {
		fields = append(fields, zap.Int("failover_status", failover.StatusCode), zap.String("failover_stage", string(failover.Stage)),
			zap.String("failover_scope", string(failover.Scope)))
	}
	entry.Write(fields...)
}

// TraceOpenAIPromptCacheSelection joins the scheduler result to the ingress and upstream attempts.
func TraceOpenAIPromptCacheSelection(ctx context.Context, sessionHash string, decision OpenAIAccountScheduleDecision, selection *AccountSelectionResult, excluded int, selectErr error) {
	if !openAIPromptCacheTraceEnabled(ctx) {
		return
	}
	requestID, _ := ctx.Value(ctxkey.RequestID).(string)
	logger.FromContext(ctx).Info("openai.prompt_cache_trace_selection",
		zap.String("request_id", requestID),
		zap.String("sticky_session_sha256", hashOpenAIPromptCacheTraceValue(sessionHash)),
		zap.Int64("account_id", decision.SelectedAccountID),
		zap.String("layer", decision.Layer),
		zap.Bool("sticky_session_hit", decision.StickySessionHit),
		zap.Bool("sticky_previous_hit", decision.StickyPreviousHit),
		zap.Int("candidate_count", decision.CandidateCount),
		zap.Int("top_k", decision.TopK),
		zap.Int64("selection_latency_ms", decision.LatencyMs),
		zap.Int("excluded_account_count", excluded),
		zap.Bool("selection_error", selectErr != nil),
		zap.Bool("slot_acquired", selection != nil && selection.Acquired),
		zap.Bool("wait_plan", selection != nil && selection.WaitPlan != nil),
		zap.Bool("preserve_binding", selection != nil && selection.preserveStickyBinding),
	)
}

func logOpenAIPromptCacheSticky(ctx context.Context, groupID *int64, sessionHash, operation, outcome string, accountID int64, fields ...zap.Field) {
	if !openAIPromptCacheTraceEnabled(ctx) {
		return
	}
	if entry := logger.FromContext(ctx).Check(zap.InfoLevel, "openai.prompt_cache_trace_sticky"); entry != nil {
		requestID, _ := ctx.Value(ctxkey.RequestID).(string)
		entry.Write(append(fields,
			zap.String("request_id", requestID),
			zap.Int64("group_id", derefGroupID(groupID)),
			zap.String("sticky_session_sha256", hashOpenAIPromptCacheTraceValue(sessionHash)),
			zap.String("operation", operation),
			zap.String("outcome", outcome),
			zap.Int64("account_id", accountID),
		)...)
	}
}

func appendOpenAIPromptCacheTraceSnapshot(fields []zap.Field, headers http.Header, body []byte) []zap.Field {
	fields = append(fields,
		zap.Int("body_bytes", len(body)),
		zap.String("session_id_sha256", hashOpenAIPromptCacheTraceValue(headers.Get("session_id"))),
		zap.String("conversation_id_sha256", hashOpenAIPromptCacheTraceValue(headers.Get("conversation_id"))),
		zap.String("codex_session_id_sha256", hashOpenAIPromptCacheTraceValue(headers.Get("session-id"))),
		zap.String("routing_hint_sha256", hashOpenAIPromptCacheTraceValue(headers.Get(openAICodexRoutingHintHeader))),
		zap.String("turn_state_sha256", hashOpenAIPromptCacheTraceValue(headers.Get("x-codex-turn-state"))),
	)
	var input, messages gjson.Result
	parseRawJSONView(body).ForEach(func(key, value gjson.Result) bool {
		switch key.String() {
		case "input":
			input = value
		case "messages":
			messages = value
		case "model", "service_tier":
			fields = append(fields, zap.String(key.String(), value.String()))
		case "prompt_cache_key":
			fields = append(fields, zap.String("prompt_cache_key_sha256", hashOpenAIPromptCacheTraceValue(value.String())))
		case "instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning", "text", "context_management",
			"previous_response_id", "conversation", "prompt_cache_options", "prompt_cache_retention":
			fields = append(fields, zap.String(key.String()+"_sha256", hashOpenAICanonicalTraceValue(value.Raw)))
		case "client_metadata":
			fields = append(fields, zap.String("body_session_id_sha256", hashOpenAIPromptCacheTraceValue(value.Get("session_id").String())))
		}
		return true
	})
	if !input.Exists() {
		input = messages
	}
	count, checkpoints := openAIPromptCacheHistoryCheckpoints(input)
	if size, prefixes := openAIPromptCacheFirstUserTextPrefixes(input); size > 0 {
		fields = append(fields, zap.Int("first_user_text_bytes", size), zap.Any("first_user_text_prefix_sha256", prefixes))
	}
	if replay := openAIPromptCacheAssistantReplay(input); len(replay) > 0 {
		fields = append(fields, zap.Any("assistant_replay", replay))
	}
	return append(fields, zap.Int("history_items", count), zap.Any("history_prefix_sha256", checkpoints))
}

func openAIPromptCacheFirstUserTextPrefixes(input gjson.Result) (int, map[string]string) {
	text := ""
	if input.Type == gjson.String {
		text = input.String()
	} else if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			if item.Get("role").String() != "user" {
				return true
			}
			text = openAIPreludeContentText(item).String()
			return false
		})
	}
	prefixes := make(map[string]string)
	for _, size := range []int{256, 1024, 4096, 16384, 65536, 131072, 262144} {
		if len(text) >= size {
			prefixes[strconv.Itoa(size)] = hashOpenAIPromptCacheTraceValue(text[:size])
		}
	}
	return len(text), prefixes
}

func openAIPromptCacheHistoryCheckpoints(history gjson.Result) (int, map[string]string) {
	points := make(map[string]string)
	if !history.IsArray() {
		if history.Exists() {
			points["1"] = hashOpenAICanonicalTraceValue(history.Raw)
			return 1, points
		}
		return 0, points
	}
	count, canonicalBudget := 0, openAIPromptCacheTraceCanonicalBudget
	prefix := sha256.New()
	itemHash := sha256.New()
	var digest [sha256.Size]byte
	history.ForEach(func(_, item gjson.Result) bool {
		count++
		if count > openAIPromptCacheTraceMaxItems {
			return true
		}
		itemHash.Reset()
		canonicalBudget -= len(item.Raw)
		if canonicalBudget < 0 || !writeCanonicalSeedJSON(itemHash, item.Raw) {
			itemHash.Reset()
			_, _ = io.WriteString(itemHash, item.Raw)
		}
		// One fixed-length digest per item makes the cumulative digest independent
		// of array formatting and of messages appended after this checkpoint.
		_, _ = prefix.Write(itemHash.Sum(digest[:0]))
		if count <= 8 || count&(count-1) == 0 {
			points[strconv.Itoa(count)] = hex.EncodeToString(prefix.Sum(digest[:0]))
		}
		return true
	})
	if count > 0 {
		points[strconv.Itoa(min(count, openAIPromptCacheTraceMaxItems))] = hex.EncodeToString(prefix.Sum(digest[:0]))
	}
	return count, points
}

func hashOpenAICanonicalTraceValue(raw string) string {
	digest := sha256.New()
	if len(raw) > openAIPromptCacheTraceCanonicalBudget || !writeCanonicalSeedJSON(digest, raw) {
		return hashOpenAIPromptCacheTraceValue(raw)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func hashOpenAIPromptCacheTraceValue(value string) string {
	if value == "" {
		return ""
	}
	digest := sha256.New()
	_, _ = io.WriteString(digest, value)
	return hex.EncodeToString(digest.Sum(nil))
}
