package observability

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func gatewayMetricText(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w.Body.String()
}
func initGatewayMetrics(t *testing.T) {
	t.Helper()
	if err := Initialize(Config{Enabled: true, MaxSeriesPerMetric: 2048}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Initialize(Config{}, "", "") })
}
func TestGatewayRetryOneFinalAndTwoActualAttempts(t *testing.T) {
	initGatewayMetrics(t)
	ctx, o := BeginGateway(context.Background(), "openai", "responses", "http")
	req := httptest.NewRequest("POST", "/v1/responses", nil).WithContext(ctx)
	for _, status := range []int{502, 200} {
		resp, err := ObserveUpstreamHTTP(req, func() (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("data"))}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if status == 502 {
			o.Result("upstream_error")
		}
	}
	o.Output()
	o.Result("success")
	o.Finish("")
	o.Finish("upstream_error")
	s := gatewayMetricText(t)
	for _, want := range []string{`sub2api_gateway_requests_total{endpoint="responses",outcome="success",platform="openai",transport="http"} 1`, `sub2api_upstream_attempts_total{endpoint="responses",outcome="http_error",platform="openai"} 1`, `sub2api_upstream_attempts_total{endpoint="responses",outcome="http_success",platform="openai"} 1`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(s, `sub2api_gateway_requests_total{endpoint="responses",outcome="upstream_error"`) {
		t.Fatal("intermediate retry counted as final")
	}
}
func TestGatewaySnapshotTracksPendingStallAndClears(t *testing.T) {
	initGatewayMetrics(t)
	_, o := BeginGateway(context.Background(), "openai", "messages", "http")
	o.mu.Lock()
	o.started = time.Now().Add(-2 * time.Minute)
	o.mu.Unlock()
	SnapshotGateway()
	s := gatewayMetricText(t)
	if !strings.Contains(s, `sub2api_gateway_stalled_requests{endpoint="messages",platform="openai",transport="http"} 1`) {
		t.Fatal("stalled request missing")
	}
	o.Finish("client_cancel")
	SnapshotGateway()
	s = gatewayMetricText(t)
	if !strings.Contains(s, `sub2api_gateway_waiting_first_output{endpoint="messages",platform="openai",transport="http"} 0`) {
		t.Fatal("pending gauge not cleared")
	}
}
func TestGatewayConcurrentFinishOnce(t *testing.T) {
	initGatewayMetrics(t)
	_, o := BeginGateway(context.Background(), "openai", "responses", "http")
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); o.Output(); o.Finish("success") }()
	}
	wg.Wait()
	s := gatewayMetricText(t)
	if !strings.Contains(s, `sub2api_gateway_requests_total{endpoint="responses",outcome="success",platform="openai",transport="http"} 1`) {
		t.Fatal("finish was not once")
	}
}
func TestUpstreamTransportCancellation(t *testing.T) {
	initGatewayMetrics(t)
	ctx, o := BeginGateway(context.Background(), "other", "other", "http")
	defer o.Finish("client_cancel")
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	req := httptest.NewRequest("GET", "/x", nil).WithContext(ctx)
	_, _ = ObserveUpstreamHTTP(req, func() (*http.Response, error) { return nil, errors.New("transport stopped") })
	if !strings.Contains(gatewayMetricText(t), `outcome="client_cancel"`) {
		t.Fatal("cancellation not classified")
	}
}

func TestGatewayDelayedStartUsesResolvedPlatform(t *testing.T) {
	initGatewayMetrics(t)
	_, o := BeginGateway(context.Background(), "other", "responses", "http")
	o.Platform("openai")
	o.Finish("success")
	s := gatewayMetricText(t)
	if strings.Contains(s, `sub2api_gateway_requests_started_total{endpoint="responses",platform="other"`) {
		t.Fatal("start was attributed before platform resolved")
	}
	if !strings.Contains(s, `sub2api_gateway_requests_started_total{endpoint="responses",platform="openai",transport="http"} 1`) {
		t.Fatal("resolved start missing")
	}
}

func TestGatewaySLOSeedsOnlyObservedPlatform(t *testing.T) {
	initGatewayMetrics(t)
	_, o := BeginGateway(context.Background(), "openai", "responses", "http")
	o.Finish("success")
	s := gatewayMetricText(t)
	if !strings.Contains(s, `sub2api_gateway_slo_requests_total{platform="openai",result="bad"} 0`) {
		t.Fatal("success-only platform has no zero bad series")
	}
	if strings.Contains(s, `sub2api_gateway_slo_requests_total{platform="anthropic"`) {
		t.Fatal("unobserved platform was initialized")
	}
}
func TestGatewayActiveTrackingCapPreservesLifecycle(t *testing.T) {
	initGatewayMetrics(t)
	gatewayActive.Lock()
	saved := gatewayActive.requests
	gatewayActive.requests = make(map[*GatewayObservation]struct{}, 32768)
	for i := 0; i < 32768; i++ {
		gatewayActive.requests[&GatewayObservation{}] = struct{}{}
	}
	gatewayActive.Unlock()
	defer func() { gatewayActive.Lock(); gatewayActive.requests = saved; gatewayActive.Unlock() }()
	_, o := BeginGateway(context.Background(), "openai", "responses", "http")
	gatewayActive.Lock()
	n := len(gatewayActive.requests)
	gatewayActive.Unlock()
	if n != 32768 {
		t.Fatalf("active tracking grew to %d", n)
	}
	o.Finish("success")
	s := gatewayMetricText(t)
	if !strings.Contains(s, "sub2api_gateway_active_tracking_overflow_total 1") {
		t.Fatal("overflow not reported")
	}
	if !strings.Contains(s, `sub2api_gateway_requests_total{endpoint="responses",outcome="success",platform="openai",transport="http"} 1`) {
		t.Fatal("overflow lost exact lifecycle result")
	}
}
func TestGatewaySnapshotBoundedLabelBudget(t *testing.T) {
	initGatewayMetrics(t)
	SnapshotGateway()
	families, err := current.Load().prom.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if strings.HasPrefix(family.GetName(), "sub2api_gateway_") && len(family.Metric) > 1024 {
			t.Fatalf("%s has %d label combinations", family.GetName(), len(family.Metric))
		}
	}
}
func TestUpstreamCloseCountsOnceAfterCancel(t *testing.T) {
	initGatewayMetrics(t)
	ctx, o := BeginGateway(context.Background(), "other", "other", "http")
	defer o.Finish("client_cancel")
	ctx, cancel := context.WithCancel(ctx)
	req := httptest.NewRequest("GET", "/upstream", nil).WithContext(ctx)
	resp, err := ObserveUpstreamHTTP(req, func() (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = resp.Body.Close()
	_ = resp.Body.Close()
	s := gatewayMetricText(t)
	if !strings.Contains(s, `sub2api_upstream_attempts_total{endpoint="other",outcome="client_cancel",platform="other"} 1`) {
		t.Fatal("cancelled attempt not counted once")
	}
}
func BenchmarkGatewayLifecycle(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		b.Run(name, func(b *testing.B) {
			if err := Initialize(Config{Enabled: enabled, MaxSeriesPerMetric: 2048}, "bench", ""); err != nil {
				b.Fatal(err)
			}
			defer Initialize(Config{}, "", "")
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, o := BeginGateway(context.Background(), "openai", "responses", "http")
				o.Output()
				o.Result("success")
				o.Finish("")
			}
		})
	}
}

func TestGatewayGroupIdentityUsesAllowlist(t *testing.T) {
	if err := Initialize(Config{Enabled: true, IDAllowlist: []string{"42"}}, "test", ""); err != nil {
		t.Fatal(err)
	}
	defer Initialize(Config{}, "", "")
	_, o := BeginGateway(context.Background(), "openai", "responses", "http")
	o.Identity(7, 8)
	o.Group(42)
	o.Finish("success")
	_, unknown := BeginGateway(context.Background(), "openai", "responses", "http")
	unknown.Group(999999)
	unknown.Finish("upstream_error")
	s := gatewayMetricText(t)
	for _, want := range []string{`sub2api_group_requests_total{group_id="42",outcome="success"} 1`, `sub2api_group_requests_total{group_id="other",outcome="upstream_error"} 1`} {
		if !strings.Contains(s, want) {
			t.Fatal("missing " + want)
		}
	}
	if strings.Contains(s, `group_id="999999"`) || strings.Contains(s, `group_id="7"`) || strings.Contains(s, `group_id="8"`) {
		t.Fatal("group identity confused with account/channel or leaked")
	}
}

func TestUpstreamBackgroundHTTPExcludedFromGatewayAttempts(t *testing.T) {
	initGatewayMetrics(t)
	req := httptest.NewRequest("GET", "http://background.invalid/refresh", nil)
	called := false
	resp, err := ObserveUpstreamHTTP(req, func() (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	if err != nil || !called {
		t.Fatal("exchange was changed")
	}
	_ = resp.Body.Close()
	if TraceUpstreamHTTP(req) != req {
		t.Fatal("background trace attached")
	}
	s := gatewayMetricText(t)
	if strings.Contains(s, "sub2api_upstream_attempts_total{") || strings.Contains(s, "sub2api_upstream_http_phase_duration_seconds_count{") {
		t.Fatal("background request inflated gateway metrics")
	}
}

func TestGatewaySlotCarriesOnlyCurrentWSTurnToHTTPAttempts(t *testing.T) {
	initGatewayMetrics(t)
	slot := &GatewaySlot{}
	ctx := ContextWithGatewaySlot(context.Background(), slot)
	_, first := BeginGateway(context.Background(), "openai", "responses", "websocket")
	slot.Set(first)
	req := httptest.NewRequest("POST", "/v1/responses", nil).WithContext(ctx)
	resp, err := ObserveUpstreamHTTP(req, func() (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	first.Finish("success")
	slot.Set(nil)
	_, _ = ObserveUpstreamHTTP(req, func() (*http.Response, error) { return nil, errors.New("background between turns") })
	s := gatewayMetricText(t)
	if !strings.Contains(s, `sub2api_upstream_attempts_total{endpoint="responses",outcome="http_success",platform="openai"} 1`) {
		t.Fatal("active WS bridge attempt missing")
	}
	if strings.Contains(s, `outcome="transport_error"`) {
		t.Fatal("inactive WS connection counted as request")
	}
}
