package observability

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestDefaultMetricSeriesBudget(t *testing.T) {
	// Bound all finite label combinations, including "other" and classic
	// histogram expansion. Reserve room for Go/process and guard metrics.
	total := 1000
	catalogMu.Lock()
	defer catalogMu.Unlock()
	for _, d := range catalog {
		combinations := 1
		for _, label := range d.Labels {
			values := map[string]struct{}{"other": {}}
			for _, value := range label.Values {
				values[value] = struct{}{}
			}
			combinations *= len(values)
		}
		limit := d.MaxSeries
		if limit <= 0 {
			limit = 1024
		}
		if combinations > limit {
			combinations = limit
		}
		if d.Type == Histogram {
			buckets := len(d.Buckets)
			if buckets == 0 {
				buckets = 11 // prometheus.DefBuckets
			}
			combinations *= buckets + 3 // +Inf, sum, count
		}
		total += combinations
	}
	if total > 30000 {
		t.Fatalf("default metric schema can emit %d series, above the 30000 scrape limit", total)
	}
	t.Logf("maximum default schema series including reserve: %d", total)
}

func BenchmarkGatewaySnapshot10000(b *testing.B) {
	if err := Initialize(Config{Enabled: true, MaxSeriesPerMetric: 2048}, "bench", "local"); err != nil {
		b.Fatal(err)
	}
	requests := make([]*GatewayObservation, 10000)
	for i := range requests {
		_, requests[i] = BeginGateway(context.Background(), "openai", "responses", "http")
	}
	b.Cleanup(func() {
		for _, r := range requests {
			r.Finish("client_cancel")
		}
		_ = Initialize(Config{}, "", "")
	})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SnapshotGateway()
	}
}

func BenchmarkMetricsScrape(b *testing.B) {
	if err := Initialize(Config{Enabled: true, MaxSeriesPerMetric: 2048}, "bench", "local"); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = Initialize(Config{}, "", "") })
	for _, p := range gatewayPlatforms {
		for _, e := range gatewayEndpoints {
			for _, transport := range gatewayTransports {
				_, r := BeginGateway(context.Background(), p, e, transport)
				r.Output()
				r.Finish("success")
			}
		}
	}
	SnapshotGateway()
	handler := Handler()
	request := httptest.NewRequest("GET", "/metrics", nil)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		writer := httptest.NewRecorder()
		handler.ServeHTTP(writer, request)
		if writer.Code != 200 {
			b.Fatal(writer.Code)
		}
	}
}
