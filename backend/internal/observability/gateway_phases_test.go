package observability

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

func TestTraceUpstreamHTTPComposesExistingTrace(t *testing.T) {
	initGatewayMetrics(t)
	priorGetConn := 0
	priorDNSDone := 0
	req := httptest.NewRequest("POST", "http://upstream.invalid/v1/responses", nil)
	ctx, o := BeginGateway(req.Context(), "openai", "responses", "http")
	defer o.Finish("success")
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(string) { priorGetConn++ }, DNSDone: func(httptrace.DNSDoneInfo) { priorDNSDone++ }})
	req = TraceUpstreamHTTP(req.WithContext(ctx))
	trace := httptrace.ContextClientTrace(req.Context())
	trace.GetConn("private-address-not-a-label")
	trace.DNSStart(httptrace.DNSStartInfo{Host: "private-host"})
	trace.DNSDone(httptrace.DNSDoneInfo{})
	trace.ConnectStart("tcp", "private-address")
	trace.ConnectDone("tcp", "private-address", nil)
	trace.TLSHandshakeStart()
	trace.TLSHandshakeDone(tls.ConnectionState{}, nil)
	trace.GotConn(httptrace.GotConnInfo{Reused: false})
	if priorGetConn != 1 || priorDNSDone != 1 {
		t.Fatal("existing trace was replaced")
	}
	s := gatewayMetricText(t)
	for _, phase := range []string{"connection_wait", "dns", "tcp", "tls"} {
		if !strings.Contains(s, `sub2api_upstream_http_phase_duration_seconds_count{phase="`+phase+`",platform="openai"} 1`) {
			t.Error("missing phase " + phase)
		}
	}
	if strings.Contains(s, "private-address") || strings.Contains(s, "private-host") {
		t.Fatal("trace identity leaked into metrics")
	}
}
func TestConcurrencyOutcomesAndQueueMetrics(t *testing.T) {
	initGatewayMetrics(t)
	for _, tc := range []struct {
		err      error
		acquired bool
		want     string
	}{{nil, true, "acquired"}, {nil, false, "unavailable"}, {context.DeadlineExceeded, false, "timeout"}, {context.Canceled, false, "client_cancel"}, {errors.New("cache failed"), false, "error"}} {
		got := ConcurrencyOutcome(context.Background(), tc.err, tc.acquired)
		if got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
		ObserveConcurrencyAcquire(context.Background(), "account", time.Now(), tc.err, tc.acquired)
		ObserveQueueWait(context.Background(), "account", time.Now(), got)
	}
	s := gatewayMetricText(t)
	for _, outcome := range []string{"acquired", "unavailable", "timeout", "client_cancel", "error"} {
		if !strings.Contains(s, `sub2api_gateway_queue_results_total{outcome="`+outcome+`",scope="account"} 1`) {
			t.Fatal("missing queue outcome " + outcome)
		}
	}
}
