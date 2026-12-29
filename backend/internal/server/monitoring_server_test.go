package server

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/observability"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMonitoringIsolationAndReadiness(t *testing.T) {
	if err := observability.Initialize(observability.Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observability.Initialize(observability.Config{}, "", "") })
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

func TestMonitoringTakesOverPortAfterOldWorkerCloses(t *testing.T) {
	require.NoError(t, observability.Initialize(observability.Config{Enabled: true}, "test", "test"))
	t.Cleanup(func() { _ = observability.Initialize(observability.Config{}, "", "") })
	previous, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = previous.Close() })
	addr := previous.Addr().String()
	m, err := StartMonitoring(config.MetricsConfig{Enabled: true, ListenAddress: addr}, func() bool { return true })
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = m.Shutdown(ctx)
	})
	m.SetReady()
	require.NoError(t, previous.Close())

	client := &http.Client{Timeout: 200 * time.Millisecond}
	defer client.CloseIdleConnections()
	require.Eventually(t, func() bool {
		resp, err := client.Get("http://" + addr + "/readyz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 3*time.Second, 100*time.Millisecond)
}
