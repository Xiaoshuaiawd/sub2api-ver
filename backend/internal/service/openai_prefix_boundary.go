package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// This opt-in protocol changes message boundaries. All original user text is
// retained with user authority. Empty assistant items provide lookup boundaries.
func splitOpenAISharedPrefixMessage(body []byte) ([]byte, int, error) {
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() || input.Get("0.role").String() != "user" || input.Get("0.id").Exists() {
		return body, 0, nil
	}
	first := input.Get("0")
	text := openAIPreludeContentText(first).String()
	boundaries := openAISharedPrefixTextBoundaries(text)
	if len(boundaries) == 0 {
		return body, 0, nil
	}
	var items []string
	start := 0
	for _, end := range boundaries {
		raw, err := json.Marshal(map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": text[start:end]},
		}})
		if err != nil {
			return body, 0, fmt.Errorf("encode shared prefix boundary: %w", err)
		}
		items = append(items, string(raw), `{"type":"message","role":"assistant","content":[{"type":"output_text","text":""}]}`)
		start = end
	}
	path := "content"
	if first.Get("content").IsArray() {
		path = "content.0.text"
	}
	tail, err := sjson.Set(first.Raw, path, text[start:])
	if err != nil {
		return body, 0, fmt.Errorf("encode shared prefix tail: %w", err)
	}
	items = append(items, tail)
	input.ForEach(func(index, item gjson.Result) bool {
		if index.Int() > 0 {
			items = append(items, item.Raw)
		}
		return true
	})
	return replaceOpenAIRawInput(body, input, items), len(boundaries), nil
}

func openAISharedPrefixTextBoundaries(text string) []int {
	const minChunkBytes = 64 << 10
	var boundaries []int
	start, pos := 0, 0
	fence := ""
	for _, line := range strings.SplitAfter(text, "\n") {
		pos += len(line)
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			if fence == "" {
				fence = marker
			} else if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
		}
		if fence == "" && trimmed == "" && pos-start >= minChunkBytes && pos < len(text) {
			boundaries = append(boundaries, pos)
			start = pos
		}
	}
	return boundaries
}
