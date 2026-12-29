package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestMetricsSemanticFailuresAndWriterPreservation(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		run           func(*gin.Context)
	}{
		{"sse200failure", "upstream_error", func(c *gin.Context) {
			c.Header("Content-Type", "text/event-stream")
			c.String(200, "data: failure\n\n")
			service.MarkOpsStreamError(c, "upstream_error", "failed", 502)
		}},
		{"panic", "internal_error", func(c *gin.Context) { panic("test") }},
		{"cancel", "client_cancel", func(c *gin.Context) {
			ctx, cancel := context.WithCancel(c.Request.Context())
			cancel()
			c.Request = c.Request.WithContext(ctx)
			c.Status(200)
		}},
		{"capacity", "capacity_reject", func(c *gin.Context) { c.Set("ops_routing_capacity_limited", true); c.Status(503) }},
		{"unclassified200", "unclassified", func(c *gin.Context) { c.Status(200) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
			defer observability.Initialize(observability.Config{}, "", "")
			r := gin.New()
			r.Use(gin.Recovery(), Metrics())
			r.POST("/v1/responses", func(c *gin.Context) {
				writer := c.Writer
				if _, ok := c.Writer.(http.Hijacker); !ok {
					t.Error("lost Hijacker")
				}
				tc.run(c)
				if c.Writer != writer {
					t.Error("writer replaced")
				}
			})
			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/responses", nil))
			w := httptest.NewRecorder()
			observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			if !strings.Contains(w.Body.String(), `outcome="`+tc.outcome+`"`) {
				t.Fatal(w.Body.String())
			}
		})
	}
}
func TestMetricsWebSocketUpgradeIsNotRequestSuccess(t *testing.T) {
	_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
	defer observability.Initialize(observability.Config{}, "", "")
	r := gin.New()
	r.Use(Metrics())
	r.GET("/v1/responses", func(c *gin.Context) { c.Status(101) })
	req := httptest.NewRequest("GET", "/v1/responses", nil)
	req.Header.Set("Upgrade", "websocket")
	r.ServeHTTP(httptest.NewRecorder(), req)
	w := httptest.NewRecorder()
	observability.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if strings.Contains(w.Body.String(), "sub2api_gateway_requests_total{") {
		t.Fatal("upgrade counted as a semantic request")
	}
}
