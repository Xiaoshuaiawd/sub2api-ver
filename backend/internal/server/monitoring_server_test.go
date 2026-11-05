package server

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/observability"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMonitoringIsolationAndReadiness(t *testing.T) {
	if err := observability.Initialize(observability.Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("scrape-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ready := false
	m, err := StartMonitoring(config.MetricsConfig{Enabled: true, ListenAddress: "127.0.0.1:0", BearerTokenFile: path}, func() bool { return ready })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	check := func(path, token string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", token)
		w := httptest.NewRecorder()
		m.server.Handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d", path, w.Code, want)
		}
	}
	check("/livez", "", 200)
	check("/readyz", "", 503)
	check("/metrics", "", 401)
	check("/metrics", "Bearer scrape-secret", 200)
	check("/api/v1/admin", "", 404)
	m.SetReady()
	check("/readyz", "", 503)
	ready = true
	check("/readyz", "", 200)
	m.Drain()
	check("/readyz", "", 503)
}
