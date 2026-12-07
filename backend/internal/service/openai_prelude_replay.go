package service

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// stripOpenAIResponsesPreludeReplay removes the single leading ASCII space
// introduced by the gateway's synthetic response.output_text.delta event.
// The downstream SSE remains unchanged. This only mutates a request carrying
// a gateway-issued turn token, so ordinary client text is preserved.
func stripOpenAIResponsesPreludeReplay(body []byte, turnState string) ([]byte, int, bool) {
	if parseOpenAICodexPreludeToken(strings.TrimSpace(turnState)) == "" || len(body) == 0 {
		return body, 0, false
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, 0, false
	}

	next := body
	stripped := 0
	input.ForEach(func(key, item gjson.Result) bool {
		if item.Get("role").String() != "assistant" || !isOpenAIResponsesMessageItem(item) {
			return true
		}
		index := key.Int()
		content := item.Get("content")
		if content.Type == gjson.String {
			if text := strings.TrimPrefix(content.String(), " "); text != content.String() {
				path := "input." + strconv.FormatInt(index, 10) + ".content"
				if updated, err := sjson.SetBytes(next, path, text); err == nil {
					next = updated
					stripped++
				}
			}
			return true
		}
		if !content.IsArray() {
			return true
		}
		content.ForEach(func(partKey, part gjson.Result) bool {
			if partKey.Int() != 0 || part.Get("text").Type != gjson.String {
				return true
			}
			text := part.Get("text").String()
			trimmed := strings.TrimPrefix(text, " ")
			if trimmed == text {
				return true
			}
			path := "input." + strconv.FormatInt(index, 10) + ".content." + strconv.FormatInt(partKey.Int(), 10) + ".text"
			if updated, err := sjson.SetBytes(next, path, trimmed); err == nil {
				next = updated
				stripped++
			}
			return true
		})
		return true
	})
	return next, stripped, stripped > 0
}

func isOpenAIResponsesMessageItem(item gjson.Result) bool {
	typ := strings.TrimSpace(item.Get("type").String())
	return typ == "" || typ == "message"
}

// StripOpenAIResponsesPreludeReplayForRequest is the gateway entry point used
// after the original request has been captured for auditing and before the
// body is normalized for an upstream account.
func StripOpenAIResponsesPreludeReplayForRequest(body []byte, turnState string) ([]byte, int, bool) {
	return stripOpenAIResponsesPreludeReplay(body, turnState)
}
