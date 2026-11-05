package observability

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func init() {
	Define(Definition{Name: "sub2api_test_ids_total", Help: "Test optional ID dimensions.", Type: Counter, Labels: []Label{{Name: "account_id"}}})
	Define(Definition{Name: "sub2api_test_events_total", Help: "Test events.", Type: Counter, Labels: []Label{{Name: "kind", Values: []string{"ok", "bad", "third"}}}, MaxSeries: 2})
}
func TestBoundedLabelsAndIsolation(t *testing.T) {
	if err := Initialize(Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		Add("sub2api_test_events_total", 1, fmt.Sprintf("secret-%d", i))
	}
	Add("sub2api_test_events_total", 1, "ok")
	Add("sub2api_test_events_total", 1, "bad")
	w := httptest.NewRecorder()
	Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	if strings.Contains(body, "secret-") || !strings.Contains(body, `kind="other"} 1000`) {
		t.Fatal("unbounded value leaked or overflow aggregation missing")
	}
	if strings.Contains(body, `sub2api_test_events_total{kind="bad"}`) {
		t.Fatal("series budget exceeded")
	}
	if !strings.Contains(body, "go_goroutines") {
		t.Fatal("runtime collector missing")
	}
	if err := Initialize(Config{}, "", ""); err != nil {
		t.Fatal(err)
	}
	if Active() {
		t.Fatal("disabled registry active")
	}
	Add("sub2api_test_events_total", 1, "ok")
}

func TestSnapshotCounterAndDeletion(t *testing.T) {
	if err := Initialize(Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	SetCounter("sub2api_test_events_total", 10, "ok")
	SetCounter("sub2api_test_events_total", 12, "ok")
	SetCounter("sub2api_test_events_total", 2, "ok")
	w := httptest.NewRecorder()
	Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `sub2api_test_events_total{kind="ok"} 14`) {
		t.Fatal("snapshot was double counted or source reset lost")
	}
}

func TestExpectedIDAggregationDoesNotReportOverflow(t *testing.T) {
	if err := Initialize(Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "42", "9223372036854775807", "other"} {
		Add("sub2api_test_ids_total", 1, id)
	}
	scrape := func() string {
		w := httptest.NewRecorder()
		Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return w.Body.String()
	}
	body := scrape()
	if !strings.Contains(body, `sub2api_test_ids_total{account_id="other"} 4`) {
		t.Fatal("default ID aggregation missing")
	}
	if strings.Contains(body, `metric="sub2api_test_ids_total"`) {
		t.Fatal("expected ID aggregation emitted an overflow")
	}
	for _, id := range []string{strings.Repeat("9", 4096), "9223372036854775808", "secret-random-account"} {
		Add("sub2api_test_ids_total", 1, id)
	}
	body = scrape()
	if !strings.Contains(body, `sub2api_metrics_label_overflow_total{metric="sub2api_test_ids_total",reason="value"} 3`) {
		t.Fatal("invalid IDs did not report overflow")
	}
	if strings.Contains(body, "secret-random-account") || strings.Contains(body, strings.Repeat("9", 100)) {
		t.Fatal("invalid ID leaked into metrics")
	}
}
