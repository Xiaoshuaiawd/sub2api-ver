package service

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const openAIPromptCacheDiagnosticKey = "openai_prompt_cache_diagnostic"

var openAIPromptCachePrefixFields = [...]string{
	"model", "instructions", "tools", "tool_choice", "parallel_tool_calls", "input", "messages",
	"previous_response_id", "conversation", "text",
}

type openAIPromptCacheDiagnostic struct {
	accountID    int64
	attempt      int
	cacheKeyHash string
	prefixHash   string
	logged       bool
}

func (s *OpenAIGatewayService) beginOpenAIPromptCacheDiagnostic(c *gin.Context, account *Account, body []byte) {
	if account == nil || account.Platform != PlatformOpenAI || c == nil || c.Request == nil || c.Request.URL == nil ||
		!strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/responses") {
		return
	}
	ctx := c.Request.Context()
	if (!s.OpenAISchedulerGuardForAccount(account) && !openAIPromptCacheTraceEnabled(ctx)) ||
		!logger.FromContext(ctx).Core().Enabled(zap.InfoLevel) {
		return
	}
	diagnostic, _ := c.Get(openAIPromptCacheDiagnosticKey)
	attempt := 1
	if previous, ok := diagnostic.(*openAIPromptCacheDiagnostic); ok {
		attempt = previous.attempt + 1
	}
	request := parseRawJSONView(body)
	cacheKeyHash := ""
	if key := request.Get("prompt_cache_key").String(); key != "" {
		sum := sha256.Sum256([]byte(key))
		cacheKeyHash = hex.EncodeToString(sum[:])
	}

	// Hash the model and prompt-bearing fields of the final HTTP body.
	// Request IDs and per-turn metadata are outside the prompt.
	var values [len(openAIPromptCachePrefixFields)]string
	request.ForEach(func(key, value gjson.Result) bool {
		if index := slices.Index(openAIPromptCachePrefixFields[:], key.String()); index >= 0 && values[index] == "" {
			values[index] = value.Raw
		}
		return true
	})
	prefix := sha256.New()
	for _, value := range values {
		_, _ = io.WriteString(prefix, value)
		_, _ = prefix.Write([]byte{0})
	}
	c.Set(openAIPromptCacheDiagnosticKey, &openAIPromptCacheDiagnostic{
		accountID: account.ID, attempt: attempt, cacheKeyHash: cacheKeyHash,
		prefixHash: hex.EncodeToString(prefix.Sum(nil)),
	})
}

func recordOpenAIPromptCacheDiagnostic(c *gin.Context, resp *http.Response, raw []byte) {
	if c == nil || c.Request == nil || resp == nil {
		return
	}
	recordOpenAIPreludeOriginalText(c, raw)
	value, _ := c.Get(openAIPromptCacheDiagnosticKey)
	diagnostic, ok := value.(*openAIPromptCacheDiagnostic)
	if !ok || diagnostic.logged {
		return
	}
	diagnostic.logged = true
	payload := parseRawJSONView(raw)
	response := payload.Get("response")
	if !response.IsObject() {
		response = payload
	}
	usage := response.Get("usage")
	cached := usage.Get("input_tokens_details.cached_tokens")
	input := usage.Get("input_tokens")
	ctx := c.Request.Context()
	requestID, _ := ctx.Value(ctxkey.RequestID).(string)
	fields := []zap.Field{
		zap.Int64("account_id", diagnostic.accountID),
		zap.Int("upstream_attempt", diagnostic.attempt),
		zap.String("upstream_request_id", resp.Header.Get("x-request-id")),
		zap.String("upstream_response_id", strings.Clone(response.Get("id").String())),
		zap.String("prompt_cache_key_sha256", diagnostic.cacheKeyHash),
		zap.String("prompt_prefix_sha256", diagnostic.prefixHash),
		zap.Bool("upstream_cached_tokens_present", cached.Type == gjson.Number),
	}
	if requestID != "" {
		fields = append(fields, zap.String("request_id", requestID))
	}
	if input.Type == gjson.Number {
		fields = append(fields, zap.Int64("upstream_input_tokens", input.Int()))
	}
	if cached.Type == gjson.Number {
		fields = append(fields, zap.Int64("upstream_cached_tokens", cached.Int()))
	}
	if openAIPromptCacheTraceEnabled(ctx) {
		fields = append(fields, zap.String("upstream_response_model", strings.Clone(response.Get("model").String())))
		if written := usage.Get("input_tokens_details.cache_write_tokens"); written.Type == gjson.Number {
			fields = append(fields, zap.Int64("upstream_cache_write_tokens", written.Int()))
		}
	}
	logger.FromContext(ctx).Info("openai.prompt_cache_diagnostic", fields...)
}
