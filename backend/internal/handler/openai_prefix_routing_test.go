//go:build unit

package handler

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSharedPrefixRoutingPreservesClientIdentityAcrossInstances(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := repository.NewGatewayCache(client)
	pool := &schedulerGuardFailoverCache{activeSlots: map[int64]int{1: 3}}
	var headers []http.Header
	upstream := schedulerGuardObservedUpstream{
		astraProCapturedUpstream: newAstraProCapturedUpstream(astra200(), astra200(), astra200(), astra200(), astra200(), astra200(), astra200(), astra200(), astra200()),
		beforeAttempt:            func(req *http.Request, _ int64) { headers = append(headers, req.Header.Clone()) },
	}
	blue := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, cache)
	green := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, cache)
	for _, handler := range []*OpenAIGatewayHandler{blue, green} {
		enableSchedulerGuardForFailoverTest(t, handler)
		handler.cfg.Gateway.OpenAISharedPrefixRoutingPercent = 100
		handler.cfg.Gateway.OpenAISharedPrefixRoutingAPIKeyIDs = []int64{99}
	}
	const firstKey = "prefix-routing-A"
	firstHash := sha256.Sum256([]byte(service.DeriveSessionHashFromSeed(firstKey)))
	secondKey := ""
	for index := 0; secondKey == ""; index++ {
		key := fmt.Sprintf("prefix-routing-B-%d", index)
		sum := sha256.Sum256([]byte(service.DeriveSessionHashFromSeed(key)))
		if binary.BigEndian.Uint64(sum[8:16])%4 == binary.BigEndian.Uint64(firstHash[8:16])%4 {
			secondKey = key
		}
	}
	text := strings.Repeat("common prefix ", 6000)
	base := []map[string]any{{"role": "user", "content": text}}
	send := func(handler *OpenAIGatewayHandler, key string, input []map[string]any, explicit string) {
		body, err := json.Marshal(map[string]any{"model": "gpt-6-luna", "stream": false, "store": false, "input": input, "prompt_cache_key": key})
		require.NoError(t, err)
		c, rec := newAstraProFailoverContext(t, string(body))
		if explicit != "" {
			c.Request.Header.Set("session_id", explicit)
		}
		handler.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	send(blue, firstKey, base, "")
	pool.activeSlots = nil
	send(green, secondKey, base, "")
	_, accounts, bodies := upstream.snapshot()
	require.Equal(t, []int64{2, 2}, accounts)
	require.Equal(t, headers[0].Get("session_id"), headers[1].Get("session_id"))
	require.NotEqual(t, headers[0].Get("conversation_id"), headers[1].Get("conversation_id"))
	require.NotEqual(t, gjson.GetBytes(bodies[0], "prompt_cache_key").String(), gjson.GetBytes(bodies[1], "prompt_cache_key").String())
	content := gjson.GetBytes(bodies[1], "input.0.content")
	if content.IsArray() {
		content = content.Get("0.text")
	}
	require.Equal(t, sha256.Sum256([]byte(text)), sha256.Sum256([]byte(content.String())))

	// The alias keeps a growing real conversation on the initial routing ID.
	send(green, firstKey, append(base, map[string]any{"role": "assistant", "content": "ok"}, map[string]any{"role": "user", "content": "next"}), "")
	require.Equal(t, headers[0].Get("session_id"), headers[2].Get("session_id"))
	// Explicit client identity bypasses shared prefix routing.
	send(blue, "explicit-client-key", base, "real-client-session")
	require.NotEqual(t, headers[0].Get("session_id"), headers[3].Get("session_id"))
	// A cached account in cooldown falls back through ordinary pool ranking.
	pool.cooling = []int64{2}
	send(green, secondKey+"-new", base, "")
	_, accounts, _ = upstream.snapshot()
	require.EqualValues(t, 1, accounts[len(accounts)-1])

	// A session that predates the rollout must keep the warm upstream identity.
	pool.cooling = nil
	blue.cfg.Gateway.OpenAISharedPrefixRoutingPercent = 0
	send(blue, "session-warmed-before-rollout", base, "")
	blue.cfg.Gateway.OpenAISharedPrefixRoutingPercent = 100
	send(blue, "session-warmed-before-rollout", base, "")
	require.Equal(t, headers[5].Get("session_id"), headers[6].Get("session_id"))

	// A single user message can carry several text parts without acquiring
	// state or tools. Preserve every part while reusing the same prefix route.
	multipart := []map[string]any{{"role": "user", "content": []map[string]string{
		{"type": "input_text", "text": text}, {"type": "input_text", "text": "new suffix"},
	}}}
	send(green, firstKey, multipart, "")
	require.Equal(t, headers[0].Get("session_id"), headers[7].Get("session_id"))
	_, _, bodies = upstream.snapshot()
	require.Equal(t, "new suffix", gjson.GetBytes(bodies[7], "input.0.content.1.text").String())
	newImageKey := ""
	for i := 0; newImageKey == ""; i++ {
		key := fmt.Sprintf("fresh-image-prefix-%d", i)
		sum := sha256.Sum256([]byte(service.DeriveSessionHashFromSeed(key)))
		if binary.BigEndian.Uint64(sum[8:16])%4 == binary.BigEndian.Uint64(firstHash[8:16])%4 {
			newImageKey = key
		}
	}
	const imageURL = "data:image/png;base64,unchanged-image-payload"
	imageInput := []map[string]any{{"role": "user", "content": []map[string]string{
		{"type": "input_text", "text": text}, {"type": "input_image", "image_url": imageURL},
	}}}
	send(green, newImageKey, imageInput, "")
	require.Equal(t, headers[0].Get("session_id"), headers[8].Get("session_id"))
	_, accounts, bodies = upstream.snapshot()
	require.EqualValues(t, 2, accounts[8])
	require.Equal(t, imageURL, gjson.GetBytes(bodies[8], "input.0.content.1.image_url").String())
}
