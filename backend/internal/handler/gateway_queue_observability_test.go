package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestGatewayQueueWaitRecordsActualTimeoutAndCancellation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		name := "timeout"
		if cancelled {
			name = "client_cancel"
		}
		t.Run(name, func(t *testing.T) {
			_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
			defer observability.Initialize(observability.Config{}, "", "")
			cache := &helperConcurrencyCacheStub{}
			helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)
			c, _ := newHelperTestContext(http.MethodPost, "/v1/messages")
			if cancelled {
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(ctx)
			}
			streamStarted := false
			_, err := helper.waitForSlotWithPingTimeout(c, "account", 1, 1, time.Millisecond, false, &streamStarted, true)
			if err == nil {
				t.Fatal("expected rejected wait")
			}
			w := httptest.NewRecorder()
			observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			if !strings.Contains(w.Body.String(), `sub2api_gateway_queue_results_total{outcome="`+name+`",scope="account"} 1`) {
				t.Fatal(w.Body.String())
			}
		})
	}
}
