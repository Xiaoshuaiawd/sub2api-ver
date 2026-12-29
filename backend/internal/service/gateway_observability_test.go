//go:build unit

package service

import (
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/gin-gonic/gin"
)

func TestGatewaySemanticOutputExcludesMetadataAndHeartbeat(t *testing.T) {
	for _, tc := range []struct {
		data string
		want bool
	}{
		{": ping", false}, {`data: {"type":"response.created"}`, false}, {`data: {"type":"response.failed","error":{}}`, false}, {`data: {"type":"message_start"}`, false}, {`data: {"choices":[{"delta":{"role":"assistant"}}]}`, false},
		{`data: {"choices":[{"delta":{"content":"hi"}}]}`, true}, {`{"type":"response.output_text.delta","delta":"hi"}`, true}, {`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hmm"}}`, true}, {`{"type":"content_block_delta","delta":{"partial_json":"{}"}}`, true},
	} {
		if got := gatewaySemanticOutput(tc.data); got != tc.want {
			t.Errorf("%s = %v", tc.data, got)
		}
	}
}
func TestGatewayWSTurnsRequireTerminalCompletion(t *testing.T) {
	_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
	defer observability.Initialize(observability.Config{}, "", "")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/v1/responses", nil)
	cleanup := InitGatewayWSTurns(c)
	defer cleanup()
	BeginGatewayWSTurn(c, "openai")
	gatewayOutputLine(c, `{"type":"response.output_text.delta","delta":"hi"}`)
	FinishGatewayWSTurn(c, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"}, nil)
	BeginGatewayWSTurn(c, "openai")
	FinishGatewayWSTurn(c, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"}, nil)
	w := httptest.NewRecorder()
	observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, outcome := range []string{"success", "upstream_error"} {
		if !strings.Contains(w.Body.String(), `sub2api_gateway_requests_total{endpoint="responses",outcome="`+outcome+`",platform="openai",transport="websocket"} 1`) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestGatewayWSCredentialRetryOneLogicalTurn(t *testing.T) {
	_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
	defer observability.Initialize(observability.Config{}, "", "")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/v1/responses", nil)
	cleanup := InitGatewayWSTurns(c)
	defer cleanup()
	BeginGatewayWSTurn(c, "openai")
	FinishGatewayWSTurn(c, nil, &UpstreamFailoverError{StatusCode: 502})
	BeginGatewayWSTurn(c, "openai")
	FinishGatewayWSTurn(c, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"}, nil)
	w := httptest.NewRecorder()
	observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	s := w.Body.String()
	if !strings.Contains(s, `sub2api_gateway_requests_total{endpoint="responses",outcome="success",platform="openai",transport="websocket"} 1`) {
		t.Fatal(s)
	}
	if strings.Contains(s, `sub2api_gateway_requests_total{endpoint="responses",outcome="upstream_error"`) {
		t.Fatal("retry became a second logical request")
	}
	for _, outcome := range []string{"success", "upstream_error"} {
		if !strings.Contains(s, `sub2api_upstream_forward_results_total{endpoint="responses",outcome="`+outcome+`",platform="openai"} 1`) {
			t.Fatal(s)
		}
	}
}
func TestGatewayNestedForwardFinalErrorOverridesInnerSuccess(t *testing.T) {
	_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
	defer observability.Initialize(observability.Config{}, "", "")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	ctx, o := observability.BeginGateway(c.Request.Context(), "openai", "messages", "http")
	c.Request = c.Request.WithContext(ctx)
	account := &Account{ID: 1, Platform: "openai"}
	beginGatewayForward(c, account)
	beginGatewayForward(c, account)
	observeGatewayForward(c, account, nil, true, false)
	observeGatewayForward(c, account, errors.New("outer stream failed"), false, false)
	o.Finish("")
	w := httptest.NewRecorder()
	observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	s := w.Body.String()
	if !strings.Contains(s, `sub2api_gateway_requests_total{endpoint="messages",outcome="upstream_error",platform="openai",transport="http"} 1`) {
		t.Fatal(s)
	}
	if strings.Contains(s, `sub2api_upstream_forward_results_total{endpoint="messages",outcome="success"`) {
		t.Fatal("nested forward counted independently")
	}
}

type failedSemanticWriter struct{ *httptest.ResponseRecorder }

func (w *failedSemanticWriter) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }
func TestGatewayAdapterSemanticWriteHooks(t *testing.T) {
	for _, adapter := range []string{"antigravity", "gemini_anthropic"} {
		for _, fails := range []bool{false, true} {
			name := adapter + "_ok"
			if fails {
				name = adapter + "_failed"
			}
			t.Run(name, func(t *testing.T) {
				_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
				defer observability.Initialize(observability.Config{}, "", "")
				var writer http.ResponseWriter = httptest.NewRecorder()
				if fails {
					writer = &failedSemanticWriter{httptest.NewRecorder()}
				}
				c, _ := gin.CreateTestContext(writer)
				c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
				ctx, o := observability.BeginGateway(c.Request.Context(), "anthropic", "messages", "http")
				c.Request = c.Request.WithContext(ctx)
				if adapter == "antigravity" {
					cw := newAntigravityClientWriter(c.Writer, c.Writer, "test")
					attachGatewayWriterObservation(c, cw)
					cw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hello\"}}\n\n"))
				} else {
					writeGatewaySSE(c, "content_block_delta", map[string]any{"type": "content_block_delta", "delta": map[string]any{"text": "hello"}})
				}
				o.Finish("success")
				w := httptest.NewRecorder()
				observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
				has := strings.Contains(w.Body.String(), "sub2api_gateway_ttft_seconds_count{")
				if has == fails {
					t.Fatalf("TTFT presence=%v write failed=%v", has, fails)
				}
			})
		}
	}
}

func BenchmarkGatewaySemanticRecognition(b *testing.B) {
	payload := `data: {"type":"response.output_text.delta","delta":"` + strings.Repeat("x", 4096) + `"}`
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				gatewaySemanticOutputWhenEnabled(enabled, payload)
			}
		})
	}
}

func TestGeminiParsedStreamRequiresTerminalProof(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, tc := range []struct{ name, payload, outcome string }{
			{"missing_terminal", `data: {"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}` + "\n\n", "unclassified"},
			{"normal_terminal", `data: {"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}]}` + "\n\n", "success"},
			{"error_only", `data: {"error":{"code":503,"message":"unavailable"}}` + "\n\n", "upstream_error"},
		} {
			name := tc.name
			if native {
				name = "native_" + name
			}
			t.Run(name, func(t *testing.T) {
				_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
				defer observability.Initialize(observability.Config{}, "", "")
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
				ctx, o := observability.BeginGateway(c.Request.Context(), "gemini", "messages", "http")
				c.Request = c.Request.WithContext(ctx)
				account := &Account{ID: 1, Platform: PlatformGemini}
				beginGatewayForward(c, account)
				resetGeminiProtocolObservation(c)
				svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
				resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.payload))}
				var err error
				if native {
					_, err = svc.handleNativeStreamingResponse(c, resp, time.Now(), false, account, "", nil)
				} else {
					_, err = svc.handleStreamingResponse(c, resp, time.Now(), "gemini-test")
				}
				observeGeminiForward(c, account, &ForwardResult{Stream: true}, err)
				o.Finish("")
				w := httptest.NewRecorder()
				observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
				if !strings.Contains(w.Body.String(), `sub2api_gateway_requests_total{endpoint="messages",outcome="`+tc.outcome+`",platform="gemini",transport="http"} 1`) {
					t.Fatal(w.Body.String())
				}
			})
		}
	}
}

func TestGeminiCollectedStreamRetainsSeparateTerminalAndErrorProof(t *testing.T) {
	for _, oauth := range []bool{false, true} {
		for _, tc := range []struct{ name, last, outcome string }{
			{"stop", `{"candidates":[{"finishReason":"STOP"}]}`, "success"},
			{"error", `{"error":{"code":503,"message":"unavailable"}}`, "upstream_error"},
		} {
			name := tc.name
			if oauth {
				name = "oauth_" + name
			}
			t.Run(name, func(t *testing.T) {
				_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
				defer observability.Initialize(observability.Config{}, "", "")
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
				ctx, o := observability.BeginGateway(c.Request.Context(), "gemini", "messages", "http")
				c.Request = c.Request.WithContext(ctx)
				account := &Account{ID: 1, Platform: PlatformGemini}
				beginGatewayForward(c, account)
				resetGeminiProtocolObservation(c)
				parts := `{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}`
				last := tc.last
				if oauth {
					parts = `{"response":` + parts + `}`
					last = `{"response":` + last + `}`
				}
				payload := "data: " + parts + "\n\ndata: " + last + "\n\n"
				observed := 0
				collected, _, _, err := collectGeminiSSEObserved(nil, strings.NewReader(payload), oauth, func(raw []byte) { observed++; observeGeminiSemanticFrame(c, raw) })
				if err != nil || observed != 2 {
					t.Fatalf("collector observed %d frames, error %v", observed, err)
				}
				if extractGeminiFinishReason(collected) != "" {
					t.Fatal("fixture no longer exercises merged response dropping terminal-only frame")
				}
				if len(extractGeminiParts(collected)) == 0 {
					t.Fatal("wire collector lost text")
				}
				observeGeminiForward(c, account, &ForwardResult{Stream: false}, nil)
				o.Finish("")
				w := httptest.NewRecorder()
				observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
				if !strings.Contains(w.Body.String(), `sub2api_gateway_requests_total{endpoint="messages",outcome="`+tc.outcome+`",platform="gemini",transport="http"} 1`) {
					t.Fatal(w.Body.String())
				}
			})
		}
	}
}
