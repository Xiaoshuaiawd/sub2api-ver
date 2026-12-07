package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const openAIPreludeReplayMaxTextBytes = 64 << 10

type openAIPreludeReplayItem struct {
	InputIndex int    `json:"input_index"`
	ItemIDHash string `json:"item_id_sha256,omitempty"`
	TextHash   string `json:"text_sha256"`
}

func openAIPromptCacheAssistantReplay(input gjson.Result) []openAIPreludeReplayItem {
	if !input.IsArray() {
		return nil
	}
	// Keep only the latest candidates. Parse and hash their text after scanning
	// the array, so long histories do not incur one hash per assistant message.
	var recent [8]struct {
		index int
		item  gjson.Result
	}
	index, count := 0, 0
	input.ForEach(func(_, item gjson.Result) bool {
		if item.Get("role").String() == "assistant" {
			slot := &recent[count%len(recent)]
			slot.index, slot.item = index, item
			count++
		}
		index++
		return true
	})
	var result []openAIPreludeReplayItem
	for i := max(0, count-len(recent)); i < count; i++ {
		slot := recent[i%len(recent)]
		text := openAIPreludeReplayText(slot.item)
		if text != "" {
			result = append(result, openAIPreludeReplayItem{
				InputIndex: slot.index,
				ItemIDHash: hashOpenAIPromptCacheTraceValue(slot.item.Get("id").String()),
				TextHash:   hashOpenAIPromptCacheTraceValue(text),
			})
		}
	}
	return result
}

func openAIPreludeReplayText(item gjson.Result) string {
	content := openAIPreludeContentText(item)
	if len(content.Raw) > openAIPreludeReplayMaxTextBytes {
		return ""
	}
	return content.String()
}

func openAIPreludeContentText(item gjson.Result) gjson.Result {
	content := item.Get("content")
	if content.IsArray() {
		// The placeholder is merged only into the first text part.
		partType := content.Get("0.type").String()
		if partType != "output_text" && partType != "input_text" && partType != "text" {
			return gjson.Result{}
		}
		content = content.Get("0.text")
	}
	if content.Type != gjson.String {
		return gjson.Result{}
	}
	return content
}

func openAIPreludeTextHashes(item gjson.Result) (completedHash, deltaHash string) {
	text := openAIPreludeReplayText(item)
	if text == "" {
		return "", ""
	}
	return hashOpenAIPromptCacheTraceValue(text), hashOpenAIPromptCacheTraceValue(" " + text)
}

func logOpenAIPromptCachePreludeText(ctx context.Context, item gjson.Result) {
	entry := logger.FromContext(ctx).Check(zap.InfoLevel, "openai.prompt_cache_trace_prelude_text")
	if entry == nil {
		return
	}
	completedHash, deltaHash := openAIPreludeTextHashes(item)
	if completedHash != "" {
		requestID, _ := ctx.Value(ctxkey.RequestID).(string)
		entry.Write(zap.String("request_id", requestID),
			zap.String("item_id_sha256", hashOpenAIPromptCacheTraceValue(item.Get("id").String())),
			zap.String("completed_text_sha256", completedHash),
			zap.String("text_with_prelude_sha256", deltaHash))
	}
}
