package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestStripOpenAIResponsesPreludeReplay(t *testing.T) {
	body := []byte(`{"model":"gpt-6-luna","input":[{"type":"message","role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":" Hello"}]},{"role":"assistant","content":"  World"}]}`)
	token := openAICodexPreludeTokenPrefix + "123e4567-e89b-12d3-a456-426614174000"

	stripped, count, changed := stripOpenAIResponsesPreludeReplay(body, token)
	require.True(t, changed)
	require.Equal(t, 2, count)
	require.JSONEq(t, `{"model":"gpt-6-luna","input":[{"type":"message","role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]},{"role":"assistant","content":" World"}]}`, string(stripped))

	unchanged, count, changed := stripOpenAIResponsesPreludeReplay(body, "client-turn-state")
	require.False(t, changed)
	require.Zero(t, count)
	require.Equal(t, string(body), string(unchanged))
}

func TestOpenAIPromptCachePreludeReplayHashes(t *testing.T) {
	final := gjson.Parse(`{"id":"msg_gateway","type":"message","role":"assistant","content":[{"type":"output_text","text":" Hello"}]}`)
	completedHash, appendedHash := openAIPreludeTextHashes(final)
	require.Equal(t, hashOpenAIPromptCacheTraceValue(" Hello"), completedHash)
	require.Equal(t, hashOpenAIPromptCacheTraceValue("  Hello"), appendedHash)
	body := gjson.Parse(`[{"role":"user","content":"  Hello"},{"id":"msg_gateway","role":"assistant","content":[{"type":"output_text","text":"  Hello"}]},{"role":"assistant","content":" Hello"}]`)
	replay := openAIPromptCacheAssistantReplay(body)
	require.Len(t, replay, 2)
	require.Equal(t, hashOpenAIPromptCacheTraceValue("msg_gateway"), replay[0].ItemIDHash)
	require.Equal(t, appendedHash, replay[0].TextHash)
	require.Equal(t, completedHash, replay[1].TextHash)
	require.Empty(t, replay[1].ItemIDHash)
	require.Empty(t, openAIPromptCacheAssistantReplay(gjson.Parse(`"only user input"`)))
}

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
