package observability

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

func init() {
	p := Label{"platform", gatewayPlatforms}
	scope := Label{"scope", []string{"user", "account"}}
	result := Label{"outcome", []string{"acquired", "unavailable", "timeout", "client_cancel", "error"}}
	Define(Definition{Name: "sub2api_scheduler_selection_duration_seconds", Help: "One OpenAI scheduler selection including retry/probe work, seconds.", Type: Histogram, Labels: []Label{p, {"outcome", []string{"selected", "unavailable", "client_cancel", "error"}}}, Buckets: gatewayDurationBuckets})
	Define(Definition{Name: "sub2api_concurrency_acquire_duration_seconds", Help: "One user/account concurrency acquire operation, including no-limit bypass, not queue residence.", Type: Histogram, Labels: []Label{scope, result}, Buckets: gatewayDurationBuckets})
	Define(Definition{Name: "sub2api_gateway_queue_wait_seconds", Help: "Actual concurrency wait loop residence until acquisition, timeout, cancellation or error.", Type: Histogram, Labels: []Label{scope, result}, Buckets: gatewayDurationBuckets})
	Define(Definition{Name: "sub2api_gateway_queue_results_total", Help: "Completed concurrency wait loops by final outcome.", Type: Counter, Labels: []Label{scope, result}})
	Define(Definition{Name: "sub2api_upstream_http_phase_duration_seconds", Help: "Actual HTTP trace phases; connection_wait includes dialing and is not additive with DNS/TCP/TLS. Reused connections may have no DNS/TCP/TLS samples.", Type: Histogram, Labels: []Label{p, {"phase", []string{"connection_wait", "dns", "tcp", "tls"}}}, Buckets: gatewayDurationBuckets})
}
func ConcurrencyOutcome(ctx context.Context, err error, acquired bool) string {
	switch {
	case errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled:
		return "client_cancel"
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded:
		return "timeout"
	case err != nil:
		return "error"
	case acquired:
		return "acquired"
	default:
		return "unavailable"
	}
}
func ObserveConcurrencyAcquire(ctx context.Context, scope string, started time.Time, err error, acquired bool) {
	Observe("sub2api_concurrency_acquire_duration_seconds", time.Since(started).Seconds(), scope, ConcurrencyOutcome(ctx, err, acquired))
}
func ObserveQueueWait(ctx context.Context, scope string, started time.Time, outcome string) {
	Observe("sub2api_gateway_queue_wait_seconds", time.Since(started).Seconds(), scope, outcome)
	Add("sub2api_gateway_queue_results_total", 1, scope, outcome)
}

// TraceUpstreamHTTP composes with any existing ClientTrace through WithClientTrace.
// Addresses are request-local timing keys and never exported as labels.
func TraceUpstreamHTTP(req *http.Request) *http.Request {
	if !Active() || GatewayFromContext(req.Context()) == nil {
		return req
	}
	platform := "other"
	if o := GatewayFromContext(req.Context()); o != nil {
		o.mu.Lock()
		platform = o.platform
		o.mu.Unlock()
	}
	var mu sync.Mutex
	starts := map[string]time.Time{}
	begin := func(key string) { mu.Lock(); starts[key] = time.Now(); mu.Unlock() }
	end := func(key, phase string) {
		mu.Lock()
		started, ok := starts[key]
		delete(starts, key)
		mu.Unlock()
		if ok {
			Observe("sub2api_upstream_http_phase_duration_seconds", time.Since(started).Seconds(), platform, phase)
		}
	}
	trace := &httptrace.ClientTrace{GetConn: func(string) { begin("connection") }, GotConn: func(httptrace.GotConnInfo) { end("connection", "connection_wait") }, DNSStart: func(httptrace.DNSStartInfo) { begin("dns") }, DNSDone: func(httptrace.DNSDoneInfo) { end("dns", "dns") }, ConnectStart: func(network, addr string) { begin("tcp:" + network + ":" + addr) }, ConnectDone: func(network, addr string, err error) { end("tcp:"+network+":"+addr, "tcp") }, TLSHandshakeStart: func() { begin("tls") }, TLSHandshakeDone: func(tls.ConnectionState, error) { end("tls", "tls") }}
	return req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
}
