package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// OpenAIResponsesPreludeReplayCache records text hashes scoped to the client
// session. Matches identify text with an extra space from the gateway prelude.
type OpenAIResponsesPreludeReplayCache interface {
	RememberResponsesPreludeText(ctx context.Context, scope, originalHash, paddedHash string, ttl time.Duration) error
	MatchResponsesPreludeText(ctx context.Context, scope string, hashes []string) ([]bool, error)
}

const (
	openAIPreludeReplayScopeKey      = "openai_prelude_replay_scope"
	openAIPreludeOriginalRecorderKey = "openai_prelude_original_recorder"
)

func (s *OpenAIGatewayService) openAIPreludeReplayScope(c *gin.Context, body []byte) string {
	if scope := c.GetString(openAIPreludeReplayScopeKey); scope != "" {
		return scope
	}
	apiKeyID := getAPIKeyIDFromContext(c)
	session := s.GenerateSessionHash(c, body)
	if apiKeyID <= 0 || session == "" {
		return ""
	}
	scope := hashOpenAIPromptCacheTraceValue(fmt.Sprintf("%d:%d:%s", apiKeyID, getOpenAIGroupIDFromContext(c), session))
	c.Set(openAIPreludeReplayScopeKey, scope)
	return scope
}

func (s *OpenAIGatewayService) RestoreOpenAIResponsesPreludeReplay(c *gin.Context, body []byte) ([]byte, int, bool) {
	cache, ok := s.cache.(OpenAIResponsesPreludeReplayCache)
	if !ok {
		return body, 0, false
	}
	scope := s.openAIPreludeReplayScope(c, body)
	if scope == "" {
		return body, 0, false
	}
	// Observe original text for ordinary and prelude responses alike. This
	// makes a legitimate leading space win if its hash is ever ambiguous.
	c.Set(openAIPreludeOriginalRecorderKey, func(response gjson.Result) {
		response.Get("output").ForEach(func(_, item gjson.Result) bool {
			if text := openAIPreludeAssistantText(item); strings.HasPrefix(text, " ") {
				s.rememberOpenAIPreludeTextHashes(c, scope, hashOpenAIPromptCacheTraceValue(text), "")
			}
			return true
		})
	})
	var hashes []string
	parseRawJSONView(body).Get("input").ForEach(func(_, item gjson.Result) bool {
		if text := openAIPreludeAssistantText(item); strings.HasPrefix(text, " ") {
			hashes = append(hashes, hashOpenAIPromptCacheTraceValue(text))
		}
		return len(hashes) < 1024
	})
	if len(hashes) == 0 {
		return body, 0, false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), openAICodexPreludeCacheWait)
	defer cancel()
	matches, err := cache.MatchResponsesPreludeText(ctx, scope, hashes)
	if err != nil {
		logger.FromContext(ctx).Warn("openai.prelude_replay_lookup_failed", zap.Error(err))
		return body, 0, false
	}
	known := make(map[string]bool, len(matches))
	for index, matched := range matches {
		if index < len(hashes) && matched {
			known[hashes[index]] = true
		}
	}
	return stripOpenAIResponsesPreludeReplay(body, known)
}

// Only text with recorded provenance is restored. Input items are otherwise
// forwarded byte for byte, including genuine leading spaces and user text.
func stripOpenAIResponsesPreludeReplay(body []byte, known map[string]bool) ([]byte, int, bool) {
	if len(known) == 0 {
		return body, 0, false
	}
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return body, 0, false
	}
	var items []string
	count := 0
	input.ForEach(func(_, item gjson.Result) bool {
		text := openAIPreludeAssistantText(item)
		raw := item.Raw
		if !strings.HasPrefix(text, " ") || !known[hashOpenAIPromptCacheTraceValue(text)] {
			items = append(items, raw)
			return true
		}
		path := "content"
		if item.Get("content").IsArray() {
			path += ".0.text"
		}
		if updated, err := sjson.Set(raw, path, text[1:]); err == nil {
			raw = updated
			count++
		}
		items = append(items, raw)
		return true
	})
	if count == 0 {
		return body, 0, false
	}
	return replaceOpenAIRawInput(body, input, items), count, true
}

func openAIPreludeAssistantText(item gjson.Result) string {
	typ := item.Get("type").String()
	if item.Get("role").String() != "assistant" || (typ != "" && typ != "message") {
		return ""
	}
	return openAIPreludeContentText(item).String()
}

func (s *OpenAIGatewayService) rememberOpenAIResponsesPreludeReplay(c *gin.Context, scope string, item gjson.Result) {
	text := openAIPreludeAssistantText(item)
	if text == "" {
		return
	}
	s.rememberOpenAIPreludeTextHashes(c, scope, hashOpenAIPromptCacheTraceValue(text), hashOpenAIPromptCacheTraceValue(" "+text))
}

func (s *OpenAIGatewayService) rememberOpenAIPreludeTextHashes(c *gin.Context, scope, original, padded string) {
	cache, ok := s.cache.(OpenAIResponsesPreludeReplayCache)
	if !ok || scope == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), openAICodexPreludeCacheWait)
	defer cancel()
	if err := cache.RememberResponsesPreludeText(ctx, scope, original, padded, s.openAIWSSessionStickyTTL()); err != nil {
		logger.FromContext(ctx).Warn("openai.prelude_replay_record_failed", zap.Error(err))
	}
}

func recordOpenAIPreludeOriginalText(c *gin.Context, raw []byte) {
	value, _ := c.Get(openAIPreludeOriginalRecorderKey)
	record, ok := value.(func(gjson.Result))
	if !ok {
		return
	}
	response := parseRawJSONView(raw)
	if nested := response.Get("response"); nested.IsObject() {
		response = nested
	}
	if response.Get("status").String() == "completed" {
		record(response)
		c.Set(openAIPreludeOriginalRecorderKey, nil)
	}
}
