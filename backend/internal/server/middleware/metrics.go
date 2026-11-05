package middleware

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Metrics preserves Gin's ResponseWriter unchanged, including Flush and Hijack.
func Metrics() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !observability.Active() {
			c.Next()
			return
		}
		started := time.Now()
		route := c.FullPath()
		endpoint := observability.GatewayEndpoint(route)
		httpRoute := endpoint
		switch {
		case route == "":
			httpRoute = "unmatched"
		case strings.HasPrefix(route, "/api/v1/admin"):
			httpRoute = "api_admin"
		case strings.Contains(route, "/auth/"):
			httpRoute = "api_auth"
		case strings.HasPrefix(route, "/api/v1/"):
			httpRoute = "api_user"
		case strings.HasPrefix(route, "/api/"):
			httpRoute = "api_other"
		case route == "/health":
			httpRoute = "health"
		case endpoint == "other":
			httpRoute = "frontend"
		}
		gateway := strings.HasPrefix(route, "/v1/") || strings.HasPrefix(route, "/v1beta/") || strings.HasPrefix(route, "/backend-api/codex/") || strings.HasPrefix(route, "/antigravity/")
		if gateway {
			endpoint = observability.GatewayEndpoint(c.Request.URL.Path)
			httpRoute = endpoint
		}
		websocket := strings.EqualFold(c.GetHeader("Upgrade"), "websocket")
		var observation *observability.GatewayObservation
		if gateway && !websocket {
			ctx, o := observability.BeginGateway(c.Request.Context(), "other", endpoint, "http")
			c.Request = c.Request.WithContext(ctx)
			observation = o
		}
		defer func() {
			recovered := recover()
			status := c.Writer.Status()
			if recovered != nil {
				status = 500
			}
			class := "other"
			if status >= 100 && status < 600 {
				class = fmt.Sprintf("%dxx", status/100)
			}
			observability.Add("sub2api_http_requests_total", 1, httpRoute, c.Request.Method, class)
			observability.Observe("sub2api_http_request_duration_seconds", time.Since(started).Seconds(), httpRoute, c.Request.Method)
			if observation != nil {
				outcome := ""
				switch {
				case recovered != nil:
					outcome = "internal_error"
				case c.Request.Context().Err() == context.Canceled:
					outcome = "client_cancel"
				case c.GetBool("ops_routing_capacity_limited"):
					outcome = "capacity_reject"
				case service.HasOpsClientBusinessLimited(c):
					outcome = "business_reject"
				default:
					if reason, ok := GetIngressRejectReason(c); ok {
						if reason == IngressRejectAPIKeyAuthOverloaded {
							outcome = "capacity_reject"
						} else {
							outcome = "business_reject"
						}
					} else if _, ok := service.GetOpsStreamError(c); ok {
						outcome = "upstream_error"
					}
				}
				observation.Finish(outcome)
			}
			if recovered != nil {
				panic(recovered)
			}
		}()
		c.Next()
	}
}
