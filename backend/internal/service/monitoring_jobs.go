package service

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/observability"
)

// observeBackgroundJob records a result only when real work is attempted.
func observeBackgroundJob(name string) func(bool) {
	if !observability.Active() {
		return func(bool) {}
	}
	started := time.Now()
	return func(success bool) {
		result := "failed"
		if success {
			result = "success"
			observability.Set("sub2api_background_job_last_success_timestamp_seconds", float64(time.Now().Unix()), name)
		}
		observability.Add("sub2api_background_jobs_total", 1, name, result)
		observability.Observe("sub2api_background_job_duration_seconds", time.Since(started).Seconds(), name)
	}
}
