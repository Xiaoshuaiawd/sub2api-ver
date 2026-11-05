package service

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	o "github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestMonitoringReadinessAndSnapshots(t *testing.T) {
	if err := o.Initialize(o.Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cache := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: cache.Addr()})
	defer rdb.Close()
	cfg := &config.Config{Metrics: config.MetricsConfig{Enabled: true, RedisRequired: true, SampleIntervalSeconds: 5, ClusterIntervalSeconds: 30}}
	s := ProvideMonitoringService(cfg, db, rdb, nil, nil, nil, nil, nil, nil)
	if s.Ready() {
		t.Fatal("ready before checks")
	}
	mock.ExpectPing()
	s.fast(context.Background())
	if !s.Ready() {
		t.Fatal("successful probes not ready")
	}
	s.checked.Store(time.Now().Add(-13 * time.Second).UnixNano())
	if s.Ready() {
		t.Fatal("stale dependencies considered ready")
	}
	before := GetIdempotencyMetricsSnapshot().ClaimTotal
	defaultIdempotencyMetrics.claimTotal.Add(2)
	mock.ExpectPing()
	s.fast(context.Background())
	mock.ExpectPing()
	s.fast(context.Background())
	w := httptest.NewRecorder()
	o.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	want := fmt.Sprintf(`sub2api_idempotency_operations_total{result="claim"} %d`, before+2)
	if !strings.Contains(w.Body.String(), want) {
		t.Fatal("local snapshot missing")
	}
	if GetIdempotencyMetricsSnapshot().ClaimTotal != before+2 {
		t.Fatal("sampler mutated source")
	}
	s.Stop()
	if s.Ready() {
		t.Fatal("ready after stop")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
func TestMonitoringLeaseLossDeletesSharedSeries(t *testing.T) {
	if err := o.Initialize(o.Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	cache := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: cache.Addr()})
	defer rdb.Close()
	s := ProvideMonitoringService(&config.Config{Metrics: config.MetricsConfig{Enabled: true, ClusterIntervalSeconds: 30}}, nil, rdb, nil, nil, nil, nil, nil, nil)
	defer s.Stop()
	if !s.lease(context.Background()) || !s.lease(context.Background()) {
		t.Fatal("owner cannot acquire or renew")
	}
	s.publish("payments", []monitoringGauge{{"sub2api_payment_unfulfilled_orders", 7, nil}})
	cache.Set(monitoringLeaseKey, "other-owner")
	s.sampleShared(context.Background())
	s.release()
	if value, _ := cache.Get(monitoringLeaseKey); value != "other-owner" {
		t.Fatal("released another owner's lease")
	}
	w := httptest.NewRecorder()
	o.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if strings.Contains(w.Body.String(), "sub2api_payment_unfulfilled_orders ") {
		t.Fatal("stale shared gauge retained after lease loss")
	}
}

func TestMonitoringLifecycleAndConfigClamps(t *testing.T) {
	if err := o.Initialize(o.Config{Enabled: true}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	s := ProvideMonitoringService(&config.Config{Metrics: config.MetricsConfig{Enabled: true, ClusterSnapshotsEnabled: true, SampleIntervalSeconds: -1, ClusterIntervalSeconds: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
	if s.cfg.SampleIntervalSeconds != 5 || s.cfg.ClusterIntervalSeconds != 30 {
		t.Fatal("invalid intervals not normalized")
	}
	s.Start()
	s.Start()
	done := make(chan struct{})
	go func() { s.Stop(); s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitoring shutdown blocked")
	}
	if s.Ready() {
		t.Fatal("missing dependencies became ready")
	}
}

func TestMonitoringRedisProbeDeadline(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	release := make(chan struct{})
	defer close(release)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			<-release
		}
	}()
	original := redis.NewClient(&redis.Options{Addr: listener.Addr().String(), ReadTimeout: time.Minute, MaxRetries: 10})
	defer original.Close()
	s := ProvideMonitoringService(&config.Config{Metrics: config.MetricsConfig{Enabled: true}}, nil, original, nil, nil, nil, nil, nil, nil)
	defer s.Stop()
	start := time.Now()
	up := s.probe(context.Background(), "redis", func(c context.Context) error { return s.monitorRedis.Ping(c).Err() })
	if up || time.Since(start) > 2*time.Second {
		t.Fatal("Redis probe did not honor deadline")
	}
	if original.Options().ContextTimeoutEnabled {
		t.Fatal("monitor changed business client options")
	}
}
