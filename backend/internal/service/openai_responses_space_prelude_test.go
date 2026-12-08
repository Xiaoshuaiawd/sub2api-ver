package service

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponsesPreludeDelayVariesAcrossRange(t *testing.T) {
	// Default configuration: a 200–300 ms random wait (previously 1–3 s).
	var buckets [2]bool
	for range 128 {
		delay := openAIResponsesPreludeDelay(nil)
		require.GreaterOrEqual(t, delay, 200*time.Millisecond)
		require.LessOrEqual(t, delay, 300*time.Millisecond)
		bucket := min(int((delay-200*time.Millisecond)/(50*time.Millisecond)), len(buckets)-1)
		buckets[bucket] = true
	}
	require.Equal(t, [2]bool{true, true}, buckets)

	// An explicit max-delay override is honored.
	cfg := &config.Config{}
	cfg.Gateway.OpenAIResponsesSpacePreludeMaxDelayMs = 2000
	var legacy [4]bool
	for range 256 {
		delay := openAIResponsesPreludeDelay(cfg)
		require.GreaterOrEqual(t, delay, 200*time.Millisecond)
		require.LessOrEqual(t, delay, 2*time.Second)
		bucket := min(int((delay-200*time.Millisecond)/(500*time.Millisecond)), len(legacy)-1)
		legacy[bucket] = true
	}
	require.Equal(t, [4]bool{true, true, true, true}, legacy)

	// A max below the floor clamps to the floor.
	cfg.Gateway.OpenAIResponsesSpacePreludeMaxDelayMs = 50
	require.Equal(t, 200*time.Millisecond, openAIResponsesPreludeDelay(cfg))
}

func TestOpenAIResponsesPreludePreservesHeartbeatFrames(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writer := &openAIResponsesPreludeWriter{ResponseWriter: c.Writer}
	const heartbeat = "event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n"
	for _, fragment := range []string{"event: keepalive\n", "data: {\"type\":\"keepalive\"}\n", "\n"} {
		written, err := writer.WriteString(fragment)
		require.NoError(t, err)
		require.Equal(t, len(fragment), written)
		RecordOpenAIStreamKeepaliveBytes(c, written)
	}
	require.Equal(t, heartbeat, rec.Body.String())
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
}

func TestOpenAIResponsesPreludePreservesDoneSentinel(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writer := &openAIResponsesPreludeWriter{ResponseWriter: c.Writer}
	const done = "data: [DONE]\n\n"
	_, err := writer.WriteString(done)
	require.NoError(t, err)
	writer.finish()
	require.Equal(t, done, rec.Body.String())
}

func TestOpenAIResponsesPreludeDoesNotCommitSpaceBeforeToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writer := &openAIResponsesPreludeWriter{ResponseWriter: c.Writer, itemID: "msg_prelude", responseID: "resp_prelude"}
	_, err := writer.writePrelude()
	require.NoError(t, err)
	require.NotContains(t, rec.Body.String(), "event: response.output_item.done")

	const tool = `{"id":"fc_1","type":"function_call","name":"lookup","call_id":"call_1","arguments":"{}"}`
	for _, payload := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":` + tool + `}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + tool + `}`,
		`{"type":"response.completed","response":{"id":"resp_real","output":[` + tool + `]}}`,
	} {
		_, err := writer.WriteString("data: " + payload + "\n\n")
		require.NoError(t, err)
	}
	var done, completed gjson.Result
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		event := gjson.Parse(payload)
		switch event.Get("type").String() {
		case "response.output_item.done":
			require.False(t, done.Exists())
			done = event
		case "response.completed":
			completed = event
		}
	}
	require.JSONEq(t, tool, done.Get("item").Raw)
	require.Equal(t, int64(1), done.Get("output_index").Int())
	require.JSONEq(t, "["+tool+"]", completed.Get("response.output").Raw)
}
