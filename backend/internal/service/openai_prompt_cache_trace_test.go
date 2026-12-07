package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestStripOpenAIResponsesPreludeReplay(t *testing.T) {
	body := []byte(`{"model":"gpt-6-luna","input":[{"type":"message","role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":" Hello"}]},{"role":"assistant","content":"  World"}]}`)
	known := map[string]bool{hashOpenAIPromptCacheTraceValue(" Hello"): true}

	stripped, count, changed := stripOpenAIResponsesPreludeReplay(body, known)
	require.True(t, changed)
	require.Equal(t, 1, count)
	require.JSONEq(t, strings.Replace(string(body), `"text":" Hello"`, `"text":"Hello"`, 1), string(stripped))

	unchanged, count, changed := stripOpenAIResponsesPreludeReplay(body, nil)
	require.False(t, changed)
	require.Zero(t, count)
	require.Equal(t, string(body), string(unchanged))
}

func BenchmarkStripOpenAIResponsesPreludeReplayLongHistory(b *testing.B) {
	body := []byte(`{"metadata":{"blob":"` + strings.Repeat("a", 5<<20) + `"},"input":[` +
		strings.TrimSuffix(strings.Repeat(`{"role":"assistant","content":" Hello"},`, 500), ",") + `]}`)
	known := map[string]bool{hashOpenAIPromptCacheTraceValue(" Hello"): true}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		_, count, _ := stripOpenAIResponsesPreludeReplay(body, known)
		if count != 500 {
			b.Fatalf("restored %d items, want 500", count)
		}
	}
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

func TestOpenAIPromptCacheFirstUserTextPrefixes(t *testing.T) {
	prefix := strings.Repeat("shared context ", 5000)
	first, err := json.Marshal(prefix + "first question")
	require.NoError(t, err)
	second, err := json.Marshal(prefix + "different question")
	require.NoError(t, err)
	n, a := openAIPromptCacheFirstUserTextPrefixes(gjson.Parse(string(first)))
	_, b := openAIPromptCacheFirstUserTextPrefixes(gjson.Parse(`[{"role":"assistant","content":"unrelated"},{"role":"user","content":[{"type":"input_text","text":` + string(second) + `}]}]`))
	require.Greater(t, n, 65536)
	require.Len(t, a, 5)
	require.Equal(t, a, b)
	_, c := openAIPromptCacheFirstUserTextPrefixes(gjson.Parse(`"new prefix"`))
	require.Empty(t, c)
}
