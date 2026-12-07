package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSharedPrefixMessageBoundariesKeepTextAndImages(t *testing.T) {
	text := strings.Repeat("reference paragraph 数据\n\n", 10000) + "final question"
	body, err := json.Marshal(map[string]any{"input": []any{map[string]any{
		"role": "user", "content": []any{map[string]any{"type": "input_text", "text": text},
			map[string]any{"type": "input_image", "image_url": "data:image/png;base64,keep-exact"}},
	}}})
	require.NoError(t, err)
	result, count, err := splitOpenAISharedPrefixMessage(body)
	require.NoError(t, err)
	require.Greater(t, count, 2)
	var joined strings.Builder
	parts := gjson.GetBytes(result, "input").Array()
	for index, item := range parts {
		if index%2 == 1 {
			require.Equal(t, "assistant", item.Get("role").String())
			require.Empty(t, item.Get("content.0.text").String())
		} else {
			require.Equal(t, "user", item.Get("role").String())
			joined.WriteString(item.Get("content.0.text").String())
		}
	}
	require.Equal(t, text, joined.String())
	require.Equal(t, "data:image/png;base64,keep-exact", parts[len(parts)-1].Get("content.1.image_url").String())
}

func TestSharedPrefixBoundaryKeepsCodeFencesWhole(t *testing.T) {
	text := "```json\n" + strings.Repeat(`{"key":"value"}`+"\n\n", 10000) + "```\n\nquestion"
	boundaries := openAISharedPrefixTextBoundaries(text)
	require.Equal(t, []int{len(text) - len("question")}, boundaries)
}
