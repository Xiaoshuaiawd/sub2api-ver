package service

import (
	"context"
	"errors"
	"github.com/tidwall/gjson"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/gin-gonic/gin"
)

// observeGatewayForward records explicit protocol completion, not an HTTP status.
// It does not finish the logical request: a failed forward can be retried.
func observeGatewayForward(c *gin.Context, account *Account, err error, completed, disconnected bool) {
	if !observability.Active() || c == nil || c.Request == nil {
		return
	}
	depth := c.GetInt("observability_forward_depth")
	if depth > 0 {
		c.Set("observability_forward_depth", depth-1)
	}
	if depth > 1 {
		return
	}
	o := observability.GatewayFromContext(c.Request.Context())
	if o == nil {
		return
	}
	platform := "other"
	accountID := int64(0)
	if account != nil {
		platform = account.Platform
		accountID = account.ID
		o.Platform(platform)
	}
	outcome := "unclassified"
	switch {
	case disconnected || c.Request.Context().Err() == context.Canceled:
		outcome = "client_cancel"
	case err != nil:
		outcome = "upstream_error"
	case completed:
		outcome = "success"
	}
	o.Result(outcome)
	recordGatewayForwardMetrics(c, platform, accountID, outcome)
}
func recordGatewayForwardMetrics(c *gin.Context, platform string, accountID int64, outcome string) {
	platform = observability.GatewayPlatform(platform)
	endpoint := observability.GatewayEndpoint(c.Request.URL.Path)
	observability.Add("sub2api_upstream_forward_results_total", 1, platform, endpoint, outcome)
	observability.Add("sub2api_upstream_account_forward_results_total", 1, platform, observability.MetricID(accountID), outcome)
	observability.Add("sub2api_upstream_channel_forward_results_total", 1, platform, observability.MetricID(c.GetInt64("observability_channel_id")), outcome)
}

func gatewayOutput(c *gin.Context) {
	if c != nil {
		if v, ok := c.Get(gatewayWSTurnsKey); ok {
			turns := v.(*gatewayWSTurns)
			turns.mu.Lock()
			o := turns.active
			turns.mu.Unlock()
			o.Output()
			return
		}
	}
	if c != nil && c.Request != nil {
		observability.GatewayFromContext(c.Request.Context()).Output()
	}
}

// gatewaySemanticOutput recognizes parsed protocol data only. It excludes headers,
// heartbeats, usage-only frames, role metadata and terminal failure events.
func gatewaySemanticOutput(data string) bool {
	data = strings.TrimSpace(data)
	if strings.HasPrefix(data, "data:") {
		data = strings.TrimSpace(strings.TrimPrefix(data, "data:"))
	}
	if data == "" || data == "[DONE]" || !gjson.Valid(data) {
		return false
	}
	typ := gjson.Get(data, "type").String()
	switch typ {
	case "response.output_text.delta", "response.reasoning_text.delta", "response.reasoning_summary_text.delta", "response.function_call_arguments.delta":
		return gjson.Get(data, "delta").String() != ""
	case "content_block_delta":
		for _, field := range []string{"delta.text", "delta.thinking", "delta.partial_json"} {
			if gjson.Get(data, field).String() != "" {
				return true
			}
		}
	case "content_block_start":
		return gjson.Get(data, "content_block.type").String() == "tool_use"
	}
	parts := gjson.Get(data, "candidates.0.content.parts")
	if !parts.Exists() {
		parts = gjson.Get(data, "response.candidates.0.content.parts")
	}
	for _, part := range parts.Array() {
		if part.Get("text").String() != "" || part.Get("functionCall").Exists() {
			return true
		}
	}
	choices := gjson.Get(data, "choices").Array()
	for _, choice := range choices {
		for _, field := range []string{"delta.content", "delta.reasoning_content", "delta.reasoning", "delta.tool_calls", "delta.function_call"} {
			v := choice.Get(field)
			if v.Exists() && v.Raw != "null" && v.Raw != "[]" && v.Raw != "{}" && v.String() != "" {
				return true
			}
		}
	}
	return false
}
func gatewayOutputLine(c *gin.Context, line string) {
	if gatewaySemanticOutputWhenEnabled(observability.Active(), line) {
		gatewayOutput(c)
	}
}

type gatewayWSTurns struct {
	slot   *observability.GatewaySlot
	mu     sync.Mutex
	active *observability.GatewayObservation
}

const gatewayWSTurnsKey = "observability_ws_turns"

func InitGatewayWSTurns(c *gin.Context) func() {
	if !observability.Active() {
		return func() {}
	}
	turns := &gatewayWSTurns{slot: &observability.GatewaySlot{}}
	c.Set(gatewayWSTurnsKey, turns)
	return func() {
		turns.mu.Lock()
		o := turns.active
		turns.active = nil
		turns.slot.Set(nil)
		turns.mu.Unlock()
		if o != nil {
			outcome := ""
			if c.Request.Context().Err() == context.Canceled {
				outcome = "client_cancel"
			}
			o.Finish(outcome)
		}
	}
}
func BeginGatewayWSTurn(c *gin.Context, platform string) {
	v, ok := c.Get(gatewayWSTurnsKey)
	if !ok {
		return
	}
	turns := v.(*gatewayWSTurns)
	turns.mu.Lock()
	defer turns.mu.Unlock()
	if turns.active != nil {
		turns.active.Platform(platform)
		turns.active.Identity(c.GetInt64("ops_account_id"), c.GetInt64("observability_channel_id"))
		c.Set("observability_ws_platform", platform)
		return
	}
	c.Set("observability_ws_platform", platform)
	_, turns.active = observability.BeginGateway(c.Request.Context(), platform, "responses", "websocket")
	turns.active.Group(c.GetInt64("observability_group_id"))
	turns.active.Identity(c.GetInt64("ops_account_id"), c.GetInt64("observability_channel_id"))
	turns.slot.Set(turns.active)
}
func FinishGatewayWSTurn(c *gin.Context, result *OpenAIForwardResult, err error) {
	v, ok := c.Get(gatewayWSTurnsKey)
	if !ok {
		return
	}
	turns := v.(*gatewayWSTurns)
	var failoverErr *UpstreamFailoverError
	if errors.As(err, &failoverErr) {
		turns.mu.Lock()
		o := turns.active
		turns.mu.Unlock()
		o.Result("upstream_error")
		recordGatewayForwardMetrics(c, c.GetString("observability_ws_platform"), c.GetInt64("ops_account_id"), "upstream_error")
		return
	}
	turns.mu.Lock()
	o := turns.active
	turns.active = nil
	turns.slot.Set(nil)
	turns.mu.Unlock()
	if o == nil {
		return
	}
	outcome := "unclassified"
	switch {
	case c.Request.Context().Err() == context.Canceled || result != nil && result.ClientDisconnect:
		outcome = "client_cancel"
	case err != nil:
		outcome = "upstream_error"
	case result != nil && result.UpstreamTerminalEvent != "" && result.SucceededForScheduling():
		outcome = "success"
	case result != nil && result.UpstreamTerminalEvent != "":
		outcome = "upstream_error"
	}
	if result != nil {
		o.Usage(result.Usage.InputTokens, result.Usage.OutputTokens, result.Usage.CacheReadInputTokens, result.Usage.CacheCreationInputTokens)
	}
	if HasOpsClientBusinessLimited(c) {
		outcome = "business_reject"
	}
	recordGatewayForwardMetrics(c, c.GetString("observability_ws_platform"), c.GetInt64("ops_account_id"), outcome)
	o.Finish(outcome)
}

func beginGatewayForward(c *gin.Context, account *Account) {
	if c != nil && observability.Active() {
		c.Set("observability_forward_depth", c.GetInt("observability_forward_depth")+1)
	}
	if c != nil && c.Request != nil && account != nil {
		o := observability.GatewayFromContext(c.Request.Context())
		o.Platform(account.Platform)
		o.Identity(account.ID, c.GetInt64("observability_channel_id"))
	}
}

func gatewayOutputFrame(c *gin.Context, frame string) {
	if !observability.Active() {
		return
	}
	for _, line := range strings.Split(frame, "\n") {
		gatewayOutputLine(c, line)
	}
}

func ObserveGatewayChannel(c *gin.Context, id int64) {
	if c == nil {
		return
	}
	c.Set("observability_channel_id", id)
	if c.Request != nil {
		observability.GatewayFromContext(c.Request.Context()).Identity(0, id)
	}
}
func observeGatewayUsage(c *gin.Context, input, output, cacheRead, cacheCreation int) {
	if c != nil && c.Request != nil {
		observability.GatewayFromContext(c.Request.Context()).Usage(input, output, cacheRead, cacheCreation)
	}
}

func attachGatewayWriterObservation(c *gin.Context, w *antigravityClientWriter) {
	if observability.Active() {
		w.observeOutput = func(frame string) { gatewayOutputFrame(c, frame) }
	}
}

func ObserveGatewayGroup(c *gin.Context, id int64) {
	if c == nil || id <= 0 {
		return
	}
	c.Set("observability_group_id", id)
	if c.Request != nil {
		observability.GatewayFromContext(c.Request.Context()).Group(id)
	}
}

func gatewaySemanticOutputWhenEnabled(enabled bool, data string) bool {
	return enabled && gatewaySemanticOutput(data)
}

func resetGeminiProtocolObservation(c *gin.Context) {
	if !observability.Active() || c == nil {
		return
	}
	if c.GetInt("observability_forward_depth") <= 1 {
		c.Set("observability_gemini_terminal", false)
		c.Set("observability_gemini_error", false)
	}
}
func observeGeminiSemanticFrame(c *gin.Context, raw []byte) {
	if !observability.Active() || c == nil {
		return
	}
	data := gjson.ParseBytes(raw)
	if wrapped := data.Get("response"); wrapped.Exists() {
		data = wrapped
	}
	if v := data.Get("error"); v.Exists() && v.Raw != "null" {
		c.Set("observability_gemini_error", true)
	}
	if data.Get("promptFeedback.blockReason").String() != "" {
		c.Set("observability_gemini_error", true)
	}
	for _, candidate := range data.Get("candidates").Array() {
		switch strings.ToUpper(candidate.Get("finishReason").String()) {
		case "STOP", "MAX_TOKENS":
			c.Set("observability_gemini_terminal", true)
		case "", "FINISH_REASON_UNSPECIFIED":
		default:
			c.Set("observability_gemini_error", true)
		}
	}
}
func observeGeminiForward(c *gin.Context, account *Account, result *ForwardResult, err error) {
	if !observability.Active() || c == nil {
		return
	}
	if c != nil && err == nil && c.GetBool("observability_gemini_error") {
		err = errors.New("Gemini upstream protocol error")
	}
	observeGatewayForward(c, account, err, result != nil && c.GetBool("observability_gemini_terminal"), result != nil && result.ClientDisconnect)
}

func GatewayWSTurnContext(c *gin.Context, ctx context.Context) context.Context {
	if value, ok := c.Get(gatewayWSTurnsKey); ok {
		return observability.ContextWithGatewaySlot(ctx, value.(*gatewayWSTurns).slot)
	}
	return ctx
}
