package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/observability"
)

// MonitoringServer owns only the isolated monitoring listener.
type MonitoringServer struct {
	server          *http.Server
	ready           atomic.Bool
	draining        atomic.Bool
	dependencyReady func() bool
	cancelBind      context.CancelFunc
}

func StartMonitoring(c config.MetricsConfig, dependencyReady func() bool) (*MonitoringServer, error) {
	if !c.Enabled || !observability.Active() {
		return nil, nil
	}
	token := ""
	if c.BearerTokenFile != "" {
		b, err := os.ReadFile(c.BearerTokenFile)
		if err != nil {
			return nil, fmt.Errorf("monitoring token: %w", err)
		}
		token = strings.TrimSpace(string(b))
		if token == "" {
			return nil, fmt.Errorf("monitoring token file is empty")
		}
	}
	m := &MonitoringServer{dependencyReady: dependencyReady}
	mux := http.NewServeMux()
	metrics := observability.Handler()
	mux.Handle("/metrics", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		metrics.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if !m.ready.Load() || m.draining.Load() || m.dependencyReady == nil || !m.dependencyReady() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	address := c.ListenAddress
	if address == "" {
		address = "127.0.0.1:9091"
	}
	m.server = &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	listener, err := net.Listen("tcp", address)
	if err == nil {
		go func() { _ = m.server.Serve(listener) }()
		return m, nil
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return nil, err
	}
	// Blue-green workers share the application listener. The retiring worker can
	// still hold the separate metrics port while the new worker becomes ready.
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelBind = cancel
	go m.waitForListener(ctx, address)
	return m, nil
}

func (m *MonitoringServer) waitForListener(ctx context.Context, address string) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var lc net.ListenConfig
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			listener, err := lc.Listen(ctx, "tcp", address)
			if err == nil {
				_ = m.server.Serve(listener)
				return
			}
		}
	}
}
func (m *MonitoringServer) SetReady() {
	if m != nil {
		m.ready.Store(true)
	}
}
func (m *MonitoringServer) Drain() {
	if m != nil {
		m.draining.Store(true)
		if m.cancelBind != nil {
			m.cancelBind()
		}
	}
}
func (m *MonitoringServer) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.Drain()
	return m.server.Shutdown(ctx)
}
