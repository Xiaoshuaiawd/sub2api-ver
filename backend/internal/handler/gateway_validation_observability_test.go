package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestResponsesLocalValidationIsBusinessReject(t *testing.T) {
	for _, body := range []string{`{}`, `{invalid`, `{"model":"gpt-5","stream":"invalid"}`} {
		t.Run(body, func(t *testing.T) {
			_ = observability.Initialize(observability.Config{Enabled: true}, "test", "")
			defer observability.Initialize(observability.Config{}, "", "")
			h := &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}, billingCacheService: &service.BillingCacheService{}, apiKeyService: &service.APIKeyService{}, concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(nil), SSEPingFormatNone, time.Second)}
			r := gin.New()
			r.Use(middleware.Metrics(), func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, Group: &service.Group{Platform: service.PlatformOpenAI}})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
				c.Next()
			})
			r.POST("/v1/responses", h.Responses)
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			metrics := httptest.NewRecorder()
			observability.Handler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
			if !strings.Contains(metrics.Body.String(), `sub2api_gateway_requests_total{endpoint="responses",outcome="business_reject"`) {
				t.Fatal(metrics.Body.String())
			}
			if strings.Contains(metrics.Body.String(), `result="bad"} 1`) {
				t.Fatal("local validation consumed SLO error budget")
			}
		})
	}
}
