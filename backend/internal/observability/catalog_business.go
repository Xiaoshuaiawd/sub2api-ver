package observability

func init() {
	label := func(name string, values ...string) Label { return Label{Name: name, Values: values} }
	define := func(name, help string, kind Kind, labels ...Label) {
		Define(Definition{Name: "sub2api_" + name, Help: help, Type: kind, Labels: labels,
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2, 5, 15, 60}, MaxSeries: 128})
	}
	funding := label("funding_source", "balance", "subscription", "key_window", "unknown")
	result := label("result", "committed", "replayed", "failed", "legacy_unverified")
	define("billing_settlements_total", "Settlement observations, not a durable financial ledger.", Counter, funding, result)
	define("billing_settlement_duration_seconds", "Time spent applying usage settlement.", Histogram)
	define("billing_charged_usd_total", "Observed committed USD charges; replay excluded. Not a durable ledger.", Counter, funding)
	define("billing_estimated_upstream_usd_total", "Existing account-cost estimate for committed usage; excludes unseen retry costs and is not an upstream invoice.", Counter, label("platform", "openai", "anthropic", "gemini", "antigravity", "grok", "kimi", "minimax", "zhipu", "qwen", "deepseek", "ollama", "opencode_go"))
	define("billing_cost_unknown_total", "Committed usage whose upstream estimate was unavailable or invalid.", Counter, label("reason", "missing_cost", "invalid_cost"))
	define("billing_hybrid_fallbacks_total", "Committed quota-to-wallet fallbacks.", Counter, label("reason", "quota_unavailable"))
	define("usage_tasks_total", "Worker execution outcomes, not settlement outcomes.", Counter, label("result", "completed", "panic", "deadline"))
	define("usage_tasks_dropped_total", "Tasks not executed by this pool; stopped tasks may be recovered by caller.", Counter, label("reason", "queue_full", "pool_stopped", "invalid"))
	define("usage_sync_fallback_total", "Pool overflow tasks run synchronously.", Counter)
	define("usage_queue_wait_seconds", "Time from submission to worker execution.", Histogram)
	for _, n := range []string{"usage_queue_depth", "usage_queue_capacity", "usage_workers"} {
		define(n, "Current usage worker pool state.", Gauge)
	}
	dep := label("dependency", "db", "redis")
	define("dependency_up", "Last bounded dependency probe result.", Gauge, dep)
	define("dependency_check_duration_seconds", "Background dependency probe latency.", Histogram, dep)
	define("dependency_last_check_timestamp_seconds", "Last completed dependency probe timestamp.", Gauge, dep)
	define("db_connections", "Application database/sql pool connections.", Gauge, label("state", "open", "in_use", "idle", "max"))
	define("db_waits_total", "database/sql cumulative connection waits.", Counter)
	define("db_wait_duration_seconds_total", "database/sql cumulative connection wait time.", Counter)
	define("redis_connections", "Application Redis pool connections.", Gauge, label("state", "total", "idle", "stale"))
	define("redis_pool_timeouts_total", "Redis pool wait timeouts.", Counter)
	define("redis_pool_requests_total", "Redis client pool acquisition hits and misses.", Counter, label("result", "hit", "miss"))
	define("cluster_sampler_owner", "Whether this instance holds the shared state sampling lease.", Gauge)
	define("cluster_snapshot_last_success_timestamp_seconds", "Last successful shared state snapshot.", Gauge, label("component", "accounts", "payments", "jobs", "auth"))
	define("cluster_snapshot_errors_total", "Shared state sampler failures.", Counter, label("component", "accounts", "payments", "jobs", "auth", "lease"))
	define("accounts_state", "Shared account inventory; aggregate with max, not sum.", Gauge,
		label("platform", "openai", "anthropic", "gemini", "antigravity", "grok", "kimi", "minimax", "zhipu", "qwen", "deepseek", "ollama", "opencode_go"),
		label("state", "active", "inactive", "error", "other"))
	define("payment_unfulfilled_orders", "Shared paid/processing/paid-failed orders not delivered.", Gauge)
	define("payment_oldest_unfulfilled_seconds", "Age of oldest paid unfulfilled order.", Gauge)
	define("job_last_success_timestamp_seconds", "Shared durable job heartbeat; absence is unknown.", Gauge, label("job_name",
		"ops_preaggregation_hourly", "ops_preaggregation_daily", "ops_scheduled_reports", "ops_metrics_collector", "ops_aggregation", "ops_cleanup", "ops_alert_evaluator", "ops_scheduled_report",
		"backup", "subscription_expiry", "payment_order_expiry", "usage_cleanup", "token_refresh", "channel_monitor_v2"))
	define("auth_invalidation_pending", "Shared pending auth invalidation outbox entries.", Gauge)
	define("auth_invalidation_oldest_age_seconds", "Shared oldest pending auth invalidation age.", Gauge)
	define("auth_subscriber_connected", "Local auth invalidation subscriber connection.", Gauge)
	define("ops_log_queue_depth", "Local Ops log queue depth.", Gauge)
	define("ops_log_dropped_total", "Local Ops log events dropped.", Counter)
	define("ops_log_write_failures_total", "Local Ops log persistence failures.", Counter)
	define("ops_ingress_dropped_total", "Ingress rejection observations dropped by existing aggregator.", Counter)
	define("idempotency_operations_total", "Existing process-local idempotency counters.", Counter,
		label("result", "claim", "replay", "conflict", "backoff", "store_unavailable"))
	define("scheduler_selections_observed_total", "Existing scheduler selection cumulative snapshot.", Counter)
	define("scheduler_switches_observed_total", "Existing scheduler account switch cumulative snapshot.", Counter)
	define("scheduler_sticky_hits_total", "Existing scheduler sticky hits.", Counter, label("layer", "previous", "session"))
	define("ws_pool_acquires_total", "Existing WS connection acquisition counters.", Counter, label("result", "reuse", "create", "wait"))
	paymentType := label("payment_type", "wallet", "alipay", "wxpay", "stripe", "airwallex", "easypay")
	orderType := label("order_type", "balance", "subscription")
	define("payment_orders_total", "Order creation results; wallet transfer is separate from cash.", Counter, orderType, paymentType, label("result", "created", "completed", "failed"))
	define("payment_fulfillments_total", "Fulfillment attempts and committed completion.", Counter, orderType, label("result", "completed", "failed"))
	define("wallet_purchases_total", "Wallet purchase outcomes with commit/replay distinction.", Counter, label("result", "committed", "replayed", "insufficient", "failed"))
}
