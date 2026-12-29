package observability

var gatewayPlatforms = []string{"openai", "anthropic", "gemini", "antigravity", "grok", "other"}
var gatewayEndpoints = []string{"responses", "chat_completions", "messages", "generate_content", "embeddings", "images", "videos", "count_tokens", "models", "other"}
var httpRoutes = append(append([]string{}, gatewayEndpoints...), "api_admin", "api_auth", "api_user", "api_other", "health", "frontend", "unmatched")
var gatewayOutcomes = []string{"success", "upstream_error", "internal_error", "capacity_reject", "business_reject", "client_cancel", "unclassified"}
var gatewayTransports = []string{"http", "websocket"}
var gatewayDurationBuckets = []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300}

func init() {
	p := Label{"platform", gatewayPlatforms}
	e := Label{"endpoint", gatewayEndpoints}
	t := Label{"transport", gatewayTransports}
	base := []Label{p, e, t}
	for _, d := range []Definition{
		{Name: "sub2api_http_requests_total", Help: "HTTP completions by normalized route; upgrades are not semantic successes.", Type: Counter, Labels: []Label{{"route", httpRoutes}, {"method", []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "other"}}, {"status_class", []string{"1xx", "2xx", "3xx", "4xx", "5xx", "other"}}}},
		{Name: "sub2api_http_request_duration_seconds", Help: "HTTP handler lifetime; websocket duration includes connection lifetime.", Type: Histogram, Labels: []Label{{"route", httpRoutes}, {"method", []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "other"}}}, Buckets: gatewayDurationBuckets},
		{Name: "sub2api_gateway_requests_started_total", Help: "Logical request starts, emitted when first platform is resolved (or at final fallback).", Type: Counter, Labels: base},
		{Name: "sub2api_group_requests_total", Help: "Logical gateway final outcomes by allowlisted sales/permission group ID, not channel or upstream account.", Type: Counter, Labels: []Label{{"group_id", nil}, {"outcome", gatewayOutcomes}}},
		{Name: "sub2api_gateway_requests_total", Help: "Final semantic outcomes, exactly once per logical request or websocket turn.", Type: Counter, Labels: append(append([]Label{}, base...), Label{"outcome", gatewayOutcomes})},
		{Name: "sub2api_gateway_active_tracking_overflow_total", Help: "Active request detail tracking skipped after 32768 concurrent tracked requests; request counters remain exact.", Type: Counter},
		{Name: "sub2api_gateway_inflight", Help: "Logical gateway requests or websocket turns currently executing.", Type: Gauge, Labels: base},
		{Name: "sub2api_gateway_request_duration_seconds", Help: "Logical request entry to final completion including retries.", Type: Histogram, Labels: base, Buckets: gatewayDurationBuckets},
		{Name: "sub2api_gateway_ttft_seconds", Help: "Entry to first verified semantic output successfully written by server.", Type: Histogram, Labels: []Label{p, e, {"model_class", []string{"text", "other"}}}, Buckets: gatewayDurationBuckets},
		{Name: "sub2api_gateway_stream_max_gap_seconds", Help: "Maximum gap between verified semantic outputs per completed request.", Type: Histogram, Labels: []Label{p, e}, Buckets: gatewayDurationBuckets},
		{Name: "sub2api_gateway_no_first_output_total", Help: "Text requests ending unsuccessfully without verified output.", Type: Counter, Labels: []Label{p, e, {"reason", gatewayOutcomes}}},
		{Name: "sub2api_gateway_slo_requests_total", Help: "Text inference availability; unclassified is bad, business rejects and clear cancellations excluded.", Type: Counter, Labels: []Label{p, {"result", []string{"good", "bad"}}}},
		{Name: "sub2api_gateway_waiting_first_output", Help: "Active text requests without verified semantic output, sampled in memory.", Type: Gauge, Labels: base},
		{Name: "sub2api_gateway_oldest_active_seconds", Help: "Age of oldest active logical request, sampled in memory.", Type: Gauge, Labels: base},
		{Name: "sub2api_gateway_stalled_requests", Help: "Active text requests with no verified output progress for at least 60 seconds.", Type: Gauge, Labels: base},
		{Name: "sub2api_upstream_forward_results_total", Help: "Semantic outer protocol forwards (scheduler attempts), nested compatibility forwards deduplicated.", Type: Counter, Labels: []Label{p, e, {"outcome", gatewayOutcomes}}},
		{Name: "sub2api_upstream_account_forward_results_total", Help: "Semantic forwards by allowlisted credential account ID.", Type: Counter, Labels: []Label{p, {"account_id", nil}, {"outcome", gatewayOutcomes}}},
		{Name: "sub2api_upstream_channel_forward_results_total", Help: "Semantic forwards by allowlisted channel management ID.", Type: Counter, Labels: []Label{p, {"channel_id", nil}, {"outcome", gatewayOutcomes}}},
		{Name: "sub2api_gateway_tokens_total", Help: "Final observed protocol usage including partial final results, not charged ledger tokens.", Type: Counter, Labels: []Label{p, e, {"direction", []string{"input", "output", "cache_read", "cache_creation"}}}},
		{Name: "sub2api_upstream_account_attempts_total", Help: "Actual HTTP attempts by allowlisted upstream credential account ID.", Type: Counter, Labels: []Label{p, {"account_id", nil}, {"outcome", []string{"http_success", "http_error", "transport_error", "client_cancel", "body_error"}}}},
		{Name: "sub2api_upstream_channel_attempts_total", Help: "Actual HTTP attempts by allowlisted channel management ID.", Type: Counter, Labels: []Label{p, {"channel_id", nil}, {"outcome", []string{"http_success", "http_error", "transport_error", "client_cancel", "body_error"}}}},
		{Name: "sub2api_upstream_attempts_total", Help: "Actual HTTP transport attempts. http_success describes status only, not semantic inference success.", Type: Counter, Labels: []Label{p, e, {"outcome", []string{"http_success", "http_error", "transport_error", "client_cancel", "body_error"}}}},
		{Name: "sub2api_upstream_ttfb_seconds", Help: "Actual HTTP attempt start to response headers.", Type: Histogram, Labels: []Label{p, e}, Buckets: gatewayDurationBuckets},
		{Name: "sub2api_upstream_attempt_duration_seconds", Help: "Actual HTTP attempt start through body close or transport error.", Type: Histogram, Labels: []Label{p, e}, Buckets: gatewayDurationBuckets},
	} {
		Define(d)
	}
}
