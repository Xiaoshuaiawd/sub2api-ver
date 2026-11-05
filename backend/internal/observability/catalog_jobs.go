package observability

func init() {
	job := Label{"job_name", []string{"backup", "oauth_refresh", "payment_maintenance", "quota_flush"}}
	result := Label{"result", []string{"success", "failed"}}
	Define(Definition{Name: "sub2api_background_jobs_total", Help: "Actual job execution outcomes, not scheduling ticks.", Type: Counter, Labels: []Label{job, result}, MaxSeries: 32})
	Define(Definition{Name: "sub2api_background_job_duration_seconds", Help: "Job execution duration.", Type: Histogram, Labels: []Label{job}, Buckets: []float64{.01, .1, 1, 5, 15, 60, 300, 1800}, MaxSeries: 8})
	Define(Definition{Name: "sub2api_background_job_last_success_timestamp_seconds", Help: "Local successful execution timestamp; missing is unknown.", Type: Gauge, Labels: []Label{job}, MaxSeries: 8})
	Define(Definition{Name: "sub2api_plugin_rpc_total", Help: "Transport plugin response-header RPC outcomes; body errors are separate.", Type: Counter, Labels: []Label{result}, MaxSeries: 4})
	Define(Definition{Name: "sub2api_plugin_rpc_duration_seconds", Help: "Plugin forward invocation through response headers.", Type: Histogram, Buckets: []float64{.001, .01, .1, 1, 5, 15, 60}})
	Define(Definition{Name: "sub2api_cache_write_rejections_total", Help: "Billing cache queue rejections, caller may fall back synchronously.", Type: Counter, Labels: []Label{{"reason", []string{"closed", "full"}}, {"operation", []string{"set_balance", "set_subscription", "update_subscription_usage", "deduct_balance", "update_rate_limit_usage"}}}, MaxSeries: 16})
	Define(Definition{Name: "sub2api_quota_flush_batches_total", Help: "Platform quota flush results.", Type: Counter, Labels: []Label{result}, MaxSeries: 4})
	Define(Definition{Name: "sub2api_payment_webhooks_total", Help: "Success notification handling attempts including duplicate replay; not unique payments.", Type: Counter, Labels: []Label{{"provider", []string{"alipay", "wxpay", "stripe", "airwallex", "easypay"}}, result}, MaxSeries: 16})
}
