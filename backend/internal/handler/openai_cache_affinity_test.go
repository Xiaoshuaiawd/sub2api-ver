//go:build unit

package handler

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOpenAICacheAffinityAcrossGateways(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"soft", "repeated slow", "temporary", "429", "overload", "502", "short contention", "long contention"} {
		t.Run(mode, func(t *testing.T) {
			server := miniredis.RunT(t)
			ctx := context.Background()
			newClient := func() *redis.Client {
				client := redis.NewClient(&redis.Options{Addr: server.Addr()})
				t.Cleanup(func() { _ = client.Close() })
				return client
			}
			clientA, clientB := newClient(), newClient()
			cacheA := repository.NewConcurrencyCache(clientA, 15, 30)
			cacheB := repository.NewConcurrencyCache(clientB, 15, 30)
			stickyA, stickyB := repository.NewGatewayCache(clientA), repository.NewGatewayCache(clientB)
			upstreamA, upstreamB := newAstraProCapturedUpstream(astra200()), newAstraProCapturedUpstream(astra200(), astra200())
			handlerA := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstreamA, cacheA, stickyA)
			handlerB := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstreamB, cacheB, stickyB)
			for _, handler := range []*OpenAIGatewayHandler{handlerA, handlerB} {
				enableSchedulerGuardForFailoverTest(t, handler)
				handler.cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
			}
			const body = `{"model":"gpt-5.4","input":"unchanged prefix","store":false,"prompt_cache_key":"warm-cache"}`
			c, rec := newAstraProFailoverContext(t, body)
			key := "openai:" + handlerA.gatewayService.GenerateSessionHash(c, []byte(body))
			require.NoError(t, stickyA.SetSessionAccountID(ctx, 3132, key, 1, time.Hour))
			handlerA.Responses(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			affinity := cacheA.(service.OpenAICacheAffinityCache)
			slowSamples := 1
			if mode == "repeated slow" {
				// Latency never raises the hard cooldown, however often the account is slow.
				slowSamples = 5
			}
			for i := range slowSamples {
				require.NoError(t, affinity.ObserveOpenAISchedulerGuardLatency(ctx, 1, fmt.Sprintf("slow-real-output-%d", i), true))
			}
			want := int64(1)
			switch mode {
			case "temporary":
				require.NoError(t, cacheA.(service.OpenAISchedulerGuardCache).ObserveOpenAISchedulerGuardOutput(ctx, 1, "real-error", time.Minute))
				c, rec = newAstraProFailoverContext(t, body)
				handlerB.Responses(c)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.NoError(t, affinity.ObserveOpenAISchedulerGuardLatency(ctx, 2, "slow-temporary", true))
				want = 2
			case "429", "overload", "502":
				failure := schedulerGuardTemporaryHTTPError(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`)
				switch mode {
				case "overload":
					failure = capacityShedHTTPOverloadResponse("10")
				case "502":
					// A single upstream hiccup must not rebind the session for good.
					failure = schedulerGuardUpstreamBadGateway()
				}
				upstreamB.answers = []*http.Response{failure, astra200(), astra200()}
			case "short contention", "long contention":
				for i := range 3 {
					acquired, err := cacheA.AcquireAccountSlot(ctx, 1, 3, fmt.Sprintf("held-%d", i))
					require.NoError(t, err)
					require.True(t, acquired)
				}
				if mode == "short contention" {
					done := make(chan error, 1)
					go func() { time.Sleep(150 * time.Millisecond); done <- cacheA.ReleaseAccountSlot(ctx, 1, "held-0") }()
					defer func() { require.NoError(t, <-done) }()
				} else {
					want = 2
				}
			}
			c, rec = newAstraProFailoverContext(t, body)
			start := time.Now()
			handlerB.Responses(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			if mode == "long contention" {
				require.GreaterOrEqual(t, time.Since(start), 1400*time.Millisecond)
			}
			_, firstIDs, firstBodies := upstreamA.snapshot()
			_, ids, bodies := upstreamB.snapshot()
			require.Equal(t, []int64{1}, firstIDs)
			if mode == "temporary" {
				require.Equal(t, []int64{2, 2}, ids)
			} else if mode == "429" || mode == "overload" || mode == "502" {
				require.Equal(t, []int64{1, 2}, ids)
			} else {
				require.Equal(t, []int64{want}, ids)
			}
			require.JSONEq(t, string(firstBodies[0]), string(bodies[0]))
			bound, err := stickyB.GetSessionAccountID(ctx, 3132, key)
			require.NoError(t, err)
			require.Equal(t, int64(1), bound)
			if mode == "soft" || mode == "repeated slow" {
				c, rec = newAstraProFailoverContext(t, `{"model":"gpt-5.4","input":"new session","store":false,"prompt_cache_key":"new-cache"}`)
				handlerB.Responses(c)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				_, ids, _ = upstreamB.snapshot()
				require.Equal(t, []int64{1, 2}, ids)
			}
		})
	}
}
