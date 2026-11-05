package service

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	o "github.com/Wei-Shaw/sub2api/internal/observability"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const monitoringLeaseKey = "sub2api:monitoring:shared-sampler:v1"

type monitoringGauge struct {
	name   string
	value  float64
	labels []string
}
type MonitoringService struct {
	cfg          config.MetricsConfig
	db           *sql.DB
	rdb          *redis.Client
	monitorRedis *redis.Client
	usage        *UsageRecordWorkerPool
	openai       *OpenAIGatewayService
	auth         *AuthCacheInvalidationWorker
	keys         *APIKeyService
	logs         *OpsSystemLogSink
	ingress      *OpsIngressRejectAggregator
	token        string
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	start        sync.Once
	stop         sync.Once
	checked      atomic.Int64
	dbUp         atomic.Bool
	redisUp      atomic.Bool
	stopped      atomic.Bool
	shared       map[string][]monitoringGauge
}

func ProvideMonitoringService(cfg *config.Config, db *sql.DB, rdb *redis.Client, usage *UsageRecordWorkerPool, openai *OpenAIGatewayService, auth *AuthCacheInvalidationWorker, keys *APIKeyService, logs *OpsSystemLogSink, ingress *OpsIngressRejectAggregator) *MonitoringService {
	c := cfg.Metrics
	if c.SampleIntervalSeconds < 1 || c.SampleIntervalSeconds > 60 {
		c.SampleIntervalSeconds = 5
	}
	if c.ClusterIntervalSeconds < 15 || c.ClusterIntervalSeconds > 300 {
		c.ClusterIntervalSeconds = 30
	}
	var monitorRedis *redis.Client
	if c.Enabled && rdb != nil {
		options := *rdb.Options()
		options.ContextTimeoutEnabled = true
		options.MaxRetries = -1
		options.DialTimeout = time.Second
		options.ReadTimeout = time.Second
		options.WriteTimeout = time.Second
		options.PoolTimeout = time.Second
		options.PoolSize = 2
		options.MaxActiveConns = 2
		options.MinIdleConns = 0
		monitorRedis = redis.NewClient(&options)
	}
	return &MonitoringService{cfg: c, db: db, rdb: rdb, monitorRedis: monitorRedis, usage: usage, openai: openai, auth: auth, keys: keys, logs: logs, ingress: ingress, token: uuid.NewString(), shared: map[string][]monitoringGauge{}}
}
func (s *MonitoringService) Start() {
	if s == nil || !s.cfg.Enabled || !o.Active() {
		return
	}
	s.start.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.fast(ctx)
			tick := time.NewTicker(time.Duration(s.cfg.SampleIntervalSeconds) * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					s.fast(ctx)
				}
			}
		}()
		if s.cfg.ClusterSnapshotsEnabled {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer s.clearShared()
				s.sampleShared(ctx)
				tick := time.NewTicker(time.Duration(s.cfg.ClusterIntervalSeconds) * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-ctx.Done():
						s.release()
						return
					case <-tick.C:
						s.sampleShared(ctx)
					}
				}
			}()
		}
	})
}
func (s *MonitoringService) Stop() {
	if s == nil {
		return
	}
	s.stop.Do(func() {
		s.stopped.Store(true)
		if s.cancel != nil {
			s.cancel()
		}
		s.wg.Wait()
		if s.monitorRedis != nil {
			_ = s.monitorRedis.Close()
		}
	})
}
func (s *MonitoringService) Ready() bool {
	if s == nil || s.stopped.Load() {
		return false
	}
	last := s.checked.Load()
	return last > 0 && time.Since(time.Unix(0, last)) <= time.Duration(2*s.cfg.SampleIntervalSeconds+2)*time.Second && s.dbUp.Load() && (!s.cfg.RedisRequired || s.redisUp.Load())
}
func (s *MonitoringService) probe(ctx context.Context, name string, fn func(context.Context) error) bool {
	start := time.Now()
	c, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	up := fn(c) == nil
	o.Set("sub2api_dependency_up", boolFloat(up), name)
	o.Observe("sub2api_dependency_check_duration_seconds", time.Since(start).Seconds(), name)
	o.Set("sub2api_dependency_last_check_timestamp_seconds", float64(time.Now().Unix()), name)
	return up
}
func boolFloat(v bool) float64 {
	if v {
		return 1
	}
	return 0
}
func (s *MonitoringService) fast(ctx context.Context) {
	o.SnapshotGateway()
	if s.db != nil {
		s.dbUp.Store(s.probe(ctx, "db", s.db.PingContext))
		v := s.db.Stats()
		for k, n := range map[string]int{"open": v.OpenConnections, "in_use": v.InUse, "idle": v.Idle, "max": v.MaxOpenConnections} {
			o.Set("sub2api_db_connections", float64(n), k)
		}
		o.SetCounter("sub2api_db_waits_total", float64(v.WaitCount))
		o.SetCounter("sub2api_db_wait_duration_seconds_total", v.WaitDuration.Seconds())
	}
	if s.rdb != nil {
		s.redisUp.Store(s.probe(ctx, "redis", func(c context.Context) error { return s.monitorRedis.Ping(c).Err() }))
		v := s.rdb.PoolStats()
		o.Set("sub2api_redis_connections", float64(v.TotalConns), "total")
		o.Set("sub2api_redis_connections", float64(v.IdleConns), "idle")
		o.Set("sub2api_redis_connections", float64(v.StaleConns), "stale")
		o.SetCounter("sub2api_redis_pool_timeouts_total", float64(v.Timeouts))
		o.SetCounter("sub2api_redis_pool_requests_total", float64(v.Hits), "hit")
		o.SetCounter("sub2api_redis_pool_requests_total", float64(v.Misses), "miss")
	}
	s.checked.Store(time.Now().UnixNano())
	if s.usage != nil {
		v := s.usage.Stats()
		o.SetCounter("sub2api_usage_tasks_dropped_total", float64(v.DroppedQueueFull), "queue_full")
		o.SetCounter("sub2api_usage_tasks_dropped_total", float64(v.DroppedPoolStopped), "pool_stopped")
		o.SetCounter("sub2api_usage_sync_fallback_total", float64(v.SyncFallbackTasks))
		o.Set("sub2api_usage_queue_depth", float64(v.WaitingTasks))
		o.Set("sub2api_usage_queue_capacity", float64(s.cfgQueueCapacity()))
		o.Set("sub2api_usage_workers", float64(v.RunningWorkers))
	}
	if s.openai != nil {
		v := s.openai.SnapshotOpenAIAccountSchedulerMetrics()
		o.SetCounter("sub2api_scheduler_selections_observed_total", float64(v.SelectTotal))
		o.SetCounter("sub2api_scheduler_switches_observed_total", float64(v.AccountSwitchTotal))
		o.SetCounter("sub2api_scheduler_sticky_hits_total", float64(v.StickyPreviousHitTotal), "previous")
		o.SetCounter("sub2api_scheduler_sticky_hits_total", float64(v.StickySessionHitTotal), "session")
		if s.openai.openaiWSPool != nil {
			w := s.openai.openaiWSPool.SnapshotMetrics()
			o.SetCounter("sub2api_ws_pool_acquires_total", float64(w.AcquireReuseTotal), "reuse")
			o.SetCounter("sub2api_ws_pool_acquires_total", float64(w.AcquireCreateTotal), "create")
			o.SetCounter("sub2api_ws_pool_acquires_total", float64(w.AcquireQueueWaitTotal), "wait")
		}
	}
	v := GetIdempotencyMetricsSnapshot()
	for result, n := range map[string]uint64{"claim": v.ClaimTotal, "replay": v.ReplayTotal, "conflict": v.ConflictTotal, "backoff": v.RetryBackoffTotal, "store_unavailable": v.StoreUnavailableTotal} {
		o.SetCounter("sub2api_idempotency_operations_total", float64(n), result)
	}
	if s.logs != nil {
		v := s.logs.Health()
		o.Set("sub2api_ops_log_queue_depth", float64(v.QueueDepth))
		o.SetCounter("sub2api_ops_log_dropped_total", float64(v.DroppedCount))
		o.SetCounter("sub2api_ops_log_write_failures_total", float64(v.WriteFailed))
	}
	if s.ingress != nil {
		o.SetCounter("sub2api_ops_ingress_dropped_total", float64(s.ingress.Health().Dropped))
	}
	if s.keys != nil {
		o.Set("sub2api_auth_subscriber_connected", boolFloat(s.keys.AuthCacheInvalidationSubscriberHealth().Connected))
	}
}
func (s *MonitoringService) lease(ctx context.Context) bool {
	if s.monitorRedis == nil {
		return false
	}
	c, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ttl := 3 * s.cfg.ClusterIntervalSeconds
	result, err := s.monitorRedis.Eval(c, `if redis.call('get',KEYS[1]) == ARGV[1] then redis.call('expire',KEYS[1],ARGV[2]);return 1 elseif redis.call('set',KEYS[1],ARGV[1],'NX','EX',ARGV[2]) then return 1 else return 0 end`, []string{monitoringLeaseKey}, s.token, ttl).Int()
	if err != nil {
		o.Add("sub2api_cluster_snapshot_errors_total", 1, "lease")
	}
	return err == nil && result == 1
}
func (s *MonitoringService) release() {
	if s.monitorRedis == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.monitorRedis.Eval(ctx, `if redis.call('get',KEYS[1]) == ARGV[1] then return redis.call('del',KEYS[1]) else return 0 end`, []string{monitoringLeaseKey}, s.token).Err()
}
func (s *MonitoringService) clearShared() {
	for _, values := range s.shared {
		for _, v := range values {
			o.Delete(v.name, v.labels...)
		}
	}
	s.shared = map[string][]monitoringGauge{}
	o.Set("sub2api_cluster_sampler_owner", 0)
}
func (s *MonitoringService) publish(component string, values []monitoringGauge) {
	for _, v := range s.shared[component] {
		o.Delete(v.name, v.labels...)
	}
	values = append(values, monitoringGauge{"sub2api_cluster_snapshot_last_success_timestamp_seconds", float64(time.Now().Unix()), []string{component}})
	for _, v := range values {
		o.Set(v.name, v.value, v.labels...)
	}
	s.shared[component] = values
}
func (s *MonitoringService) cfgQueueCapacity() int {
	if s.usage != nil && s.usage.pool != nil {
		return s.usage.pool.QueueSize()
	}
	return 0
}
func (s *MonitoringService) sampleShared(ctx context.Context) {
	if !s.lease(ctx) {
		s.clearShared()
		return
	}
	o.Set("sub2api_cluster_sampler_owner", 1)
	if s.db == nil {
		return
	}
	for _, component := range []string{"accounts", "payments", "jobs", "auth"} {
		values, err := s.sharedComponent(ctx, component)
		if err != nil {
			o.Add("sub2api_cluster_snapshot_errors_total", 1, component)
			continue
		}
		// Reconfirm ownership after dependency I/O before publishing shared state.
		if !s.lease(ctx) {
			s.clearShared()
			return
		}
		s.publish(component, values)
	}
}
func (s *MonitoringService) sharedComponent(ctx context.Context, component string) ([]monitoringGauge, error) {
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var out []monitoringGauge
	switch component {
	case "accounts":
		rows, err := s.db.QueryContext(c, `SELECT CASE WHEN platform IN ('openai','anthropic','gemini','antigravity','grok','kimi','minimax','zhipu','qwen','deepseek','ollama','opencode_go') THEN platform ELSE 'other' END, CASE WHEN status='active' THEN 'active' WHEN status='error' THEN 'error' ELSE 'inactive' END, count(*) FROM accounts WHERE deleted_at IS NULL GROUP BY 1,2`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var platform, state string
			var n float64
			if err := rows.Scan(&platform, &state, &n); err != nil {
				return nil, err
			}
			out = append(out, monitoringGauge{"sub2api_accounts_state", n, []string{platform, state}})
		}
		return out, rows.Err()
	case "payments":
		var count float64
		var oldest sql.NullTime
		err := s.db.QueryRowContext(c, `SELECT count(*), min(paid_at) FROM payment_orders WHERE status IN ('PAID','RECHARGING') OR (status='FAILED' AND paid_at IS NOT NULL)`).Scan(&count, &oldest)
		if err != nil {
			return nil, err
		}
		age := 0.0
		if oldest.Valid {
			age = time.Since(oldest.Time).Seconds()
			if age < 0 {
				age = 0
			}
		}
		out = []monitoringGauge{{"sub2api_payment_unfulfilled_orders", count, nil}, {"sub2api_payment_oldest_unfulfilled_seconds", age, nil}}
	case "jobs":
		rows, err := s.db.QueryContext(c, `SELECT job_name,last_success_at FROM ops_job_heartbeats WHERE job_name IN ('ops_metrics_collector','ops_cleanup','ops_alert_evaluator','ops_scheduled_reports','ops_preaggregation_hourly','ops_preaggregation_daily') LIMIT 6`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var last sql.NullTime
			if err := rows.Scan(&name, &last); err != nil {
				return nil, err
			}
			if last.Valid {
				out = append(out, monitoringGauge{"sub2api_job_last_success_timestamp_seconds", float64(last.Time.Unix()), []string{name}})
			}
		}
		return out, rows.Err()
	case "auth":
		if s.auth == nil {
			return nil, sql.ErrConnDone
		}
		v := s.auth.Health(c)
		if v.StatsError != "" {
			return nil, sql.ErrConnDone
		}
		out = []monitoringGauge{{"sub2api_auth_invalidation_pending", float64(v.Pending), nil}, {"sub2api_auth_invalidation_oldest_age_seconds", v.OldestLag.Seconds(), nil}}
	}
	return out, nil
}
