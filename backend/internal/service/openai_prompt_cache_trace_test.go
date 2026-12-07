package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIPromptCacheTraceHistoryCheckpoints(t *testing.T) {
	base := gjson.Parse(`[{"role":"user","content":"old"},{"role":"assistant","content":"answer"}]`)
	appended := gjson.Parse(`[{ "content": "old", "role": "user" },{"role":"assistant","content":"answer"}, {"role":"user","content":"new"}]`)
	changed := gjson.Parse(`[{"role":"user","content":"changed"},{"role":"assistant","content":"answer"}, {"role":"user","content":"new"}]`)

	baseCount, basePoints := openAIPromptCacheHistoryCheckpoints(base)
	appendedCount, appendedPoints := openAIPromptCacheHistoryCheckpoints(appended)
	_, changedPoints := openAIPromptCacheHistoryCheckpoints(changed)

	require.Equal(t, 2, baseCount)
	require.Equal(t, 3, appendedCount)
	require.Len(t, basePoints["1"], 64)
	require.Equal(t, basePoints["1"], appendedPoints["1"])
	require.Equal(t, basePoints["2"], appendedPoints["2"])
	require.NotEqual(t, basePoints["1"], changedPoints["1"])
	require.NotEqual(t, basePoints["2"], changedPoints["2"])
}
