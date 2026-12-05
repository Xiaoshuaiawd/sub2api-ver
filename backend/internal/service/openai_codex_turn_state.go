package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// openAICodexTurnStateHeader 是 Codex 的回合状态头。上游在响应头中铸造该
// 不透明 blob，客户端在同一回合的后续请求中原样回带（codex-rs 侧从
// /responses SSE、/responses/compact JSON 与 WS 握手三种响应中捕获，见
// codex-api/src/sse/responses.rs 与 endpoint/compact.rs）。
const openAICodexTurnStateHeader = "x-codex-turn-state"

const (
	openAICodexPreludeTokenPrefix = "s2a-turn-v1-"
	openAICodexPreludeTokenKey    = "openai_codex_prelude_turn_token"
	openAICodexPreludeCacheWait   = 300 * time.Millisecond
)

type openAICodexPreludeStateCache interface {
	GetOpenAICodexPreludeTurnState(ctx context.Context, key string) (string, error)
	BindOpenAICodexPreludeTurnState(ctx context.Context, key, state string, ttl time.Duration) error
}

func parseOpenAICodexPreludeToken(value string) string {
	id, ok := strings.CutPrefix(value, openAICodexPreludeTokenPrefix)
	if !ok || len(id) != 36 || uuid.Validate(id) != nil {
		return ""
	}
	return value
}

func openAICodexPreludeToken(c *gin.Context) string {
	if token := c.GetString(openAICodexPreludeTokenKey); token != "" {
		return token
	}
	return parseOpenAICodexPreludeToken(strings.TrimSpace(c.GetHeader(openAICodexTurnStateHeader)))
}

func openAICodexPreludeStateKey(c *gin.Context, account *Account, token string) string {
	if c == nil || c.Request == nil || account == nil || !account.IsOpenAI() || account.ID <= 0 || token == "" {
		return ""
	}
	apiKeyID := getAPIKeyIDFromContext(c)
	if apiKeyID <= 0 {
		return ""
	}
	scope := strconv.FormatInt(apiKeyID, 10) + ":" + strconv.FormatInt(account.ID, 10) + ":" + token + ":" + extractClientSessionID(c.Request.Header)
	digest := sha256.Sum256([]byte(scope))
	return "codex-http-prelude:" + hex.EncodeToString(digest[:])
}

// The client echoes the gateway token for this turn. Only the account that
// issued a state can receive it, even if the turn fails over more than once.
func (s *OpenAIGatewayService) resolveOpenAICodexPreludeTurnState(c *gin.Context, account *Account, token string) string {
	key := openAICodexPreludeStateKey(c, account, parseOpenAICodexPreludeToken(token))
	if key == "" {
		return ""
	}
	if cache, ok := s.cache.(openAICodexPreludeStateCache); ok {
		ctx, cancel := context.WithTimeout(c.Request.Context(), openAICodexPreludeCacheWait)
		defer cancel()
		state, err := cache.GetOpenAICodexPreludeTurnState(ctx, key)
		if err == nil {
			return state
		}
		slog.WarnContext(ctx, "openai_codex_prelude_turn_state_read_failed", "error", err)
		return ""
	}
	state, _ := s.getOpenAIWSStateStore().GetSessionTurnState(0, key)
	return state
}

func (s *OpenAIGatewayService) bindOpenAICodexPreludeTurnState(c *gin.Context, account *Account, upstream http.Header) {
	state := extractOpenAICodexTurnState(upstream)
	if state == "" {
		return
	}
	key := openAICodexPreludeStateKey(c, account, openAICodexPreludeToken(c))
	if key == "" {
		return
	}
	ttl := s.openAIWSSessionStickyTTL()
	if cache, ok := s.cache.(openAICodexPreludeStateCache); ok {
		ctx, cancel := context.WithTimeout(c.Request.Context(), openAICodexPreludeCacheWait)
		defer cancel()
		if err := cache.BindOpenAICodexPreludeTurnState(ctx, key, state, ttl); err != nil {
			slog.WarnContext(ctx, "openai_codex_prelude_turn_state_bind_failed", "error", err)
		}
		return
	}
	s.getOpenAIWSStateStore().BindSessionTurnState(0, key, state, ttl)
}

// turn-state blob 是上游在"出站身份"（含 #5553 指纹收敛改写后的
// installation/session/thread 标识）下铸造的，同账号回放自洽；跨账号回放
// （failover 换号后客户端仍回带旧账号的 blob）是代理链独有、真实 Codex
// 永远不会产生的矛盾信号。溯源表记录每个下游会话最近一次铸造该 blob 的
// 账号，出站守卫据此剥离已知异账号的回带值。
type openAICodexTurnStateOrigin struct {
	accountID int64
	expiresAt time.Time
}

// openAICodexTurnStateSeed 返回溯源表键：API Key + 客户端原始会话标识。
// 客户端会话标识取自请求头（与指纹收敛的 thread 派生同源，见
// extractClientSessionID），确保同一下游会话的记录/守卫两侧使用同一键。
// 无会话标识时返回空串，表示不做跟踪（保持透传现状）。
func openAICodexTurnStateSeed(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	sessionID := extractClientSessionID(c.Request.Header)
	if sessionID == "" {
		return ""
	}
	return strconv.FormatInt(getAPIKeyIDFromContext(c), 10) + "\x00" + sessionID
}

// relayOpenAICodexTurnState 将上游响应中的 turn-state 显式写入下游响应头，
// 并记录铸造账号。必须在响应头提交点调用（WriteHeader 之前、且确认本次
// 上游响应就是将要写回客户端的响应之后）。上游无该头时主动清除 writer 上
// 可能残留的上一 failover attempt 的值——否则换号后旧账号的 blob 会粘到
// 新账号的响应上，这正是本文件要防止的跨账号矛盾。
func (s *OpenAIGatewayService) relayOpenAICodexTurnState(c *gin.Context, account *Account, upstream http.Header) {
	if c == nil || c.Writer == nil {
		return
	}
	canonical := http.CanonicalHeaderKey(openAICodexTurnStateHeader)
	if token := openAICodexPreludeToken(c); token != "" {
		s.bindOpenAICodexPreludeTurnState(c, account, upstream)
		c.Writer.Header().Set(canonical, token)
		return
	}
	state := extractOpenAICodexTurnState(upstream)
	if state == "" {
		c.Writer.Header().Del(canonical)
		return
	}
	c.Writer.Header().Set(canonical, state)
	s.noteOpenAICodexTurnStateProvenance(c, account)
}

// stageOpenAICodexTurnState 将上游 turn-state 暂存到延迟提交的响应头集合
// （首输出守卫路径先缓存头、见到首个输出事件才提交）。此处**不**记录铸造
// 账号：该 attempt 仍可能在首输出超时后 failover，暂存头会被整体丢弃，
// 客户端从未收到该 blob。溯源必须在真正提交时记录，见
// noteStagedOpenAICodexTurnStateCommitted。
func stageOpenAICodexTurnState(dst *http.Header, upstream http.Header) {
	if dst == nil {
		return
	}
	canonical := http.CanonicalHeaderKey(openAICodexTurnStateHeader)
	state := extractOpenAICodexTurnState(upstream)
	if state == "" {
		if *dst != nil {
			dst.Del(canonical)
		}
		return
	}
	if *dst == nil {
		*dst = http.Header{}
	}
	dst.Set(canonical, state)
}

// noteStagedOpenAICodexTurnStateCommitted 在暂存响应头真正写入下游时记录
// 铸造账号——只有此刻客户端才确定收到了该 blob，溯源表才与客户端持有的
// 值一致（否则被 failover 丢弃的 attempt 会污染溯源，导致后续误剥离）。
func (s *OpenAIGatewayService) noteStagedOpenAICodexTurnStateCommitted(c *gin.Context, account *Account, staged http.Header) {
	if staged == nil || strings.TrimSpace(staged.Get(openAICodexTurnStateHeader)) == "" {
		return
	}
	s.noteOpenAICodexTurnStateProvenance(c, account)
}

func extractOpenAICodexTurnState(upstream http.Header) string {
	if upstream == nil {
		return ""
	}
	return strings.TrimSpace(upstream.Get(openAICodexTurnStateHeader))
}

// noteOpenAICodexTurnStateProvenance 记录（下游会话 → 铸造账号）。
func (s *OpenAIGatewayService) noteOpenAICodexTurnStateProvenance(c *gin.Context, account *Account) {
	if s == nil || c == nil || account == nil || account.ID <= 0 || openAICodexPreludeToken(c) != "" {
		return
	}
	seed := openAICodexTurnStateSeed(c)
	if seed == "" {
		return
	}
	s.openaiCodexTurnStateOrigins.Store(seed, openAICodexTurnStateOrigin{
		accountID: account.ID,
		expiresAt: time.Now().Add(s.openAIWSSessionStickyTTL()),
	})
	s.sweepOpenAICodexTurnStateOrigins()
}

// guardOpenAICodexTurnStateEcho 出站守卫：客户端回带的 turn-state 若已知由
// 其他账号铸造则剥离，同账号或无溯源记录时保持原样。只剥离、不注入——
// /responses 路径的客户端是真实 Codex，会按自身回合语义自行回带；服务端
// 注入是 Claude 兼容桥（无法回带的客户端）的专属行为。
func (s *OpenAIGatewayService) guardOpenAICodexTurnStateEcho(c *gin.Context, account *Account, h http.Header) {
	if s == nil || h == nil || account == nil {
		return
	}
	state := strings.TrimSpace(h.Get(openAICodexTurnStateHeader))
	if state == "" {
		return
	}
	if strings.HasPrefix(state, openAICodexPreludeTokenPrefix) {
		h.Del(openAICodexTurnStateHeader)
		if resolved := s.resolveOpenAICodexPreludeTurnState(c, account, state); resolved != "" {
			h.Set(openAICodexTurnStateHeader, resolved)
		}
		return
	}
	seed := openAICodexTurnStateSeed(c)
	if seed == "" {
		return
	}
	raw, ok := s.openaiCodexTurnStateOrigins.Load(seed)
	if !ok {
		return
	}
	origin, ok := raw.(openAICodexTurnStateOrigin)
	if !ok {
		s.openaiCodexTurnStateOrigins.Delete(seed)
		return
	}
	if !origin.expiresAt.IsZero() && time.Now().After(origin.expiresAt) {
		s.openaiCodexTurnStateOrigins.Delete(seed)
		return
	}
	if origin.accountID != account.ID {
		h.Del(openAICodexTurnStateHeader)
	}
}

// sweepOpenAICodexTurnStateOrigins 机会式清扫过期溯源记录：每 256 次写入
// 全量遍历一轮，防止仅靠读侧惰性删除导致的慢泄漏（会话键无上界）。
func (s *OpenAIGatewayService) sweepOpenAICodexTurnStateOrigins() {
	if s.openaiCodexTurnStateWrites.Add(1)%256 != 0 {
		return
	}
	now := time.Now()
	s.openaiCodexTurnStateOrigins.Range(func(key, value any) bool {
		origin, ok := value.(openAICodexTurnStateOrigin)
		if !ok || (!origin.expiresAt.IsZero() && now.After(origin.expiresAt)) {
			s.openaiCodexTurnStateOrigins.Delete(key)
		}
		return true
	})
}
