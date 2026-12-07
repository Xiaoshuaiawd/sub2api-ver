//go:build unit

package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPreludeReplayRestoresOnlyGatewaySpaceAcrossInstances(t *testing.T) {
	t.Run("message first", func(t *testing.T) { testPreludeReplayAcrossInstances(t, false) })
	t.Run("reasoning first", func(t *testing.T) { testPreludeReplayAcrossInstances(t, true) })
}

func testPreludeReplayAcrossInstances(t *testing.T, reasoningFirst bool) {
	gin.SetMode(gin.TestMode)
	const stream = `event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"id":"msg_real","type":"message","role":"assistant","content":[]}}

event: response.content_part.added
data: {"type":"response.content_part.added","output_index":0,"content_index":0,"item_id":"msg_real","part":{"type":"output_text","text":""}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_real","delta":" Hello"}

event: response.completed
data: {"type":"response.completed","response":{"id":"resp_real","status":"completed","output":[{"id":"msg_real","type":"message","role":"assistant","content":[{"type":"output_text","text":" Hello"}]}],"usage":{"input_tokens":100,"output_tokens":1}}}

`
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := repository.NewGatewayCache(client)
	responseStream := stream
	if reasoningFirst {
		responseStream = `event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_reasoning","type":"reasoning","summary":[]}}

event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"item":{"id":"rs_reasoning","type":"reasoning","summary":[]}}

` + strings.ReplaceAll(stream, `"output_index":0`, `"output_index":1`)
		responseStream = strings.Replace(responseStream, `"output":[{"id":"msg_real"`,
			`"output":[{"id":"rs_reasoning","type":"reasoning","summary":[]},{"id":"msg_real"`, 1)
	}
	indented := astra200()
	indented.Body = io.NopCloser(strings.NewReader(strings.Replace(astraProSuccessResponse, `"text":"ok"`, `"text":"  Hello"`, 1)))
	upstream := newAstraProCapturedUpstream(&http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(responseStream)),
	}, astra200(), astra200(), astra200(), indented, astra200())
	pool := &schedulerGuardFailoverCache{}
	first := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, cache)
	second := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, cache)
	enableSchedulerGuardForFailoverTest(t, first)
	enableSchedulerGuardForFailoverTest(t, second)
	first.cfg.Gateway.OpenAIResponsesSpacePrelude = true
	const firstBody = `{"model":"gpt-6-luna","input":[{"role":"user","content":"hello"}],"stream":true,"store":false,"prompt_cache_key":"session"}`
	c, rec := newAstraProFailoverContext(t, firstBody)
	first.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var deltas strings.Builder
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if raw, ok := strings.CutPrefix(line, "data: "); ok {
			event := gjson.Parse(raw)
			if event.Get("type").String() == "response.output_text.delta" {
				deltas.WriteString(event.Get("delta").String())
			}
		}
	}
	require.Equal(t, "  Hello", deltas.String())

	for index, text := range []string{deltas.String(), " Hello", "  unrelated indentation"} {
		body, err := json.Marshal(gin.H{
			"model": "gpt-6-luna", "stream": false, "store": false, "prompt_cache_key": "session",
			"input": []gin.H{{"role": "user", "content": "hello"},
				{"role": "assistant", "content": []gin.H{{"type": "output_text", "text": text}}},
				{"role": "user", "content": "  Hello"}},
		})
		require.NoError(t, err)
		c, rec = newAstraProFailoverContext(t, string(body))
		if index == 2 {
			c.Request.Header.Set("x-codex-turn-state", "s2a-turn-v1-123e4567-e89b-12d3-a456-426614174000")
		}
		second.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		_, _, bodies := upstream.snapshot()
		want := text
		if index == 0 {
			want = " Hello"
		}
		require.Equal(t, want, gjson.GetBytes(bodies[index+1], "input.1.content.0.text").String())
		require.Equal(t, "  Hello", gjson.GetBytes(bodies[index+1], "input.2.content").String())
	}

	// A non-streaming turn can genuinely produce the same bytes as a previous
	// padded delta. Record that ambiguity and preserve subsequent replay.
	plainBody := strings.Replace(firstBody, `"stream":true`, `"stream":false`, 1)
	c, rec = newAstraProFailoverContext(t, plainBody)
	second.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	conflictBody := strings.Replace(plainBody, `"input":[{"role":"user","content":"hello"}]`,
		`"input":[{"role":"user","content":"hello"},{"role":"assistant","content":"  Hello"}]`, 1)
	c, rec = newAstraProFailoverContext(t, conflictBody)
	first.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, _, bodies := upstream.snapshot()
	require.Len(t, bodies, 6)
	require.Equal(t, "  Hello", gjson.GetBytes(bodies[5], "input.1.content").String())
}
