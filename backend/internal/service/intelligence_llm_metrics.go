package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type IntelligenceLLMMetricsSnapshot struct {
	StartedAt             string            `json:"started_at"`
	RequestsTotal         uint64            `json:"requests_total"`
	RegexMatchedTotal     uint64            `json:"regex_matched_total"`
	RegexMissTotal        uint64            `json:"regex_miss_total"`
	SingleTurnTotal       uint64            `json:"single_turn_total"`
	MultiTurnTotal        uint64            `json:"multi_turn_total"`
	ImageRequestsTotal    uint64            `json:"image_requests_total"`
	ImageOnlyTotal        uint64            `json:"image_only_total"`
	ClassifierDisabled    uint64            `json:"classifier_disabled_total"`
	ClassifierSkipped     uint64            `json:"classifier_skipped_total"`
	ClassifierAttempted   uint64            `json:"classifier_attempted_total"`
	ShadowTotal           uint64            `json:"shadow_total"`
	LLMCacheHits          uint64            `json:"llm_cache_hits_total"`
	LLMCalls              uint64            `json:"llm_calls_total"`
	LLMSuccess            uint64            `json:"llm_success_total"`
	LLMErrors             uint64            `json:"llm_errors_total"`
	LLMTimeouts           uint64            `json:"llm_timeouts_total"`
	LLMHTTP429            uint64            `json:"llm_http_429_total"`
	LLMInvalidJSON        uint64            `json:"llm_invalid_json_total"`
	LLMTrue               uint64            `json:"llm_true_total"`
	LLMFalse              uint64            `json:"llm_false_total"`
	LLMLatencyCount       uint64            `json:"llm_latency_count"`
	LLMLatencySumMs       uint64            `json:"llm_latency_sum_ms"`
	LLMLatencyMaxMs       uint64            `json:"llm_latency_max_ms"`
	LLMLatencyBuckets     map[string]uint64 `json:"llm_latency_buckets"`
	RuleHits              map[string]uint64 `json:"rule_hits"`
	LLMResultTypes        map[string]uint64 `json:"llm_result_types"`
	LLMStickyHits         uint64            `json:"llm_sticky_hits_total"`
	LLMSharedCacheErrors  uint64            `json:"llm_shared_cache_errors_total"`
	LLMSharedLockWaits    uint64            `json:"llm_shared_lock_waits_total"`
	LLMSharedLockFallback uint64            `json:"llm_shared_lock_fallbacks_total"`
}

var (
	intelligenceMetricsStartedAt          = time.Now().UTC()
	intelligenceMetricsRequestsTotal      atomic.Uint64
	intelligenceMetricsRegexMatched       atomic.Uint64
	intelligenceMetricsRegexMiss          atomic.Uint64
	intelligenceMetricsSingleTurn         atomic.Uint64
	intelligenceMetricsMultiTurn          atomic.Uint64
	intelligenceMetricsImageReq           atomic.Uint64
	intelligenceMetricsImageOnly          atomic.Uint64
	intelligenceMetricsDisabled           atomic.Uint64
	intelligenceMetricsSkipped            atomic.Uint64
	intelligenceMetricsAttempted          atomic.Uint64
	intelligenceMetricsShadow             atomic.Uint64
	intelligenceMetricsCacheHits          atomic.Uint64
	intelligenceMetricsLLMCalls           atomic.Uint64
	intelligenceMetricsLLMSuccess         atomic.Uint64
	intelligenceMetricsLLMErrors          atomic.Uint64
	intelligenceMetricsLLMTimeouts        atomic.Uint64
	intelligenceMetricsLLM429             atomic.Uint64
	intelligenceMetricsLLMInvalidJSON     atomic.Uint64
	intelligenceMetricsLLMTrue            atomic.Uint64
	intelligenceMetricsLLMFalse           atomic.Uint64
	intelligenceMetricsLatencyCount       atomic.Uint64
	intelligenceMetricsLatencySumMs       atomic.Uint64
	intelligenceMetricsLatencyMaxMs       atomic.Uint64
	intelligenceMetricsStickyHits         atomic.Uint64
	intelligenceMetricsSharedCacheErrors  atomic.Uint64
	intelligenceMetricsSharedLockWaits    atomic.Uint64
	intelligenceMetricsSharedLockFallback atomic.Uint64
	intelligenceMetricsBuckets            = [6]string{"<100ms", "<500ms", "<1s", "<2s", "<5s", ">=5s"}
	intelligenceMetricsBucketCounts       [6]atomic.Uint64
	intelligenceMetricsMu                 sync.Mutex
	intelligenceMetricsRuleHits           = make(map[string]uint64)
	intelligenceMetricsResultTypes        = make(map[string]uint64)
)

func RecordIntelligenceRequest(matches []IntelligenceRuleMatch, meta IntelligenceRequestMeta, eligible bool) {
	_ = eligible
	intelligenceMetricsRequestsTotal.Add(1)
	if len(matches) > 0 {
		intelligenceMetricsRegexMatched.Add(1)
		intelligenceMetricsMu.Lock()
		for _, m := range matches {
			id := m.ID
			if id == "" {
				id = m.Type
			}
			intelligenceMetricsRuleHits[id]++
		}
		intelligenceMetricsMu.Unlock()
		return
	}
	intelligenceMetricsRegexMiss.Add(1)
	if meta.IsSingleTurn {
		intelligenceMetricsSingleTurn.Add(1)
	} else {
		intelligenceMetricsMultiTurn.Add(1)
	}
	if meta.HasImage {
		intelligenceMetricsImageReq.Add(1)
	}
	if meta.HasImage && strings.TrimSpace(meta.LatestUserText) == "" {
		intelligenceMetricsImageOnly.Add(1)
	}
}

func RecordIntelligenceClassifierDisabled()  { intelligenceMetricsDisabled.Add(1) }
func RecordIntelligenceClassifierSkipped()   { intelligenceMetricsSkipped.Add(1) }
func RecordIntelligenceClassifierAttempted() { intelligenceMetricsAttempted.Add(1) }
func RecordIntelligenceShadow()              { intelligenceMetricsShadow.Add(1) }
func RecordIntelligenceSharedCacheError()    { intelligenceMetricsSharedCacheErrors.Add(1) }
func RecordIntelligenceSharedLockWait()      { intelligenceMetricsSharedLockWaits.Add(1) }
func RecordIntelligenceSharedLockFallback()  { intelligenceMetricsSharedLockFallback.Add(1) }

func RecordIntelligenceLLMResult(source string, result *IntelligenceLLMResult, err error, elapsed time.Duration) {
	ms := uint64(0)
	if elapsed > 0 {
		ms = uint64(elapsed / time.Millisecond)
		if ms == 0 {
			ms = 1
		}
	}
	if source == "sticky" {
		intelligenceMetricsStickyHits.Add(1)
		return
	}
	if source == "cache" {
		intelligenceMetricsCacheHits.Add(1)
	} else {
		intelligenceMetricsLLMCalls.Add(1)
	}
	intelligenceMetricsLatencyCount.Add(1)
	intelligenceMetricsLatencySumMs.Add(ms)
	for {
		old := intelligenceMetricsLatencyMaxMs.Load()
		if ms <= old || intelligenceMetricsLatencyMaxMs.CompareAndSwap(old, ms) {
			break
		}
	}
	bucket := 5
	switch {
	case ms < 100:
		bucket = 0
	case ms < 500:
		bucket = 1
	case ms < 1000:
		bucket = 2
	case ms < 2000:
		bucket = 3
	case ms < 5000:
		bucket = 4
	}
	intelligenceMetricsBucketCounts[bucket].Add(1)
	if err != nil {
		intelligenceMetricsLLMErrors.Add(1)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
			intelligenceMetricsLLMTimeouts.Add(1)
		}
		if strings.Contains(err.Error(), "HTTP 429") || strings.Contains(strings.ToLower(err.Error()), "rate limit") {
			intelligenceMetricsLLM429.Add(1)
		}
		if strings.Contains(strings.ToLower(err.Error()), "invalid intelligence llm json") || strings.Contains(strings.ToLower(err.Error()), "no output_text") {
			intelligenceMetricsLLMInvalidJSON.Add(1)
		}
		return
	}
	if result == nil {
		return
	}
	intelligenceMetricsLLMSuccess.Add(1)
	if result.IsIQ {
		intelligenceMetricsLLMTrue.Add(1)
	} else {
		intelligenceMetricsLLMFalse.Add(1)
	}
	typ := result.Type
	if typ == "" {
		if result.IsIQ {
			typ = "unknown_true"
		} else {
			typ = "none"
		}
	}
	intelligenceMetricsMu.Lock()
	intelligenceMetricsResultTypes[typ]++
	intelligenceMetricsMu.Unlock()
}

func GetIntelligenceLLMMetricsSnapshot() IntelligenceLLMMetricsSnapshot {
	s := IntelligenceLLMMetricsSnapshot{
		StartedAt:             intelligenceMetricsStartedAt.Format(time.RFC3339),
		RequestsTotal:         intelligenceMetricsRequestsTotal.Load(),
		RegexMatchedTotal:     intelligenceMetricsRegexMatched.Load(),
		RegexMissTotal:        intelligenceMetricsRegexMiss.Load(),
		SingleTurnTotal:       intelligenceMetricsSingleTurn.Load(),
		MultiTurnTotal:        intelligenceMetricsMultiTurn.Load(),
		ImageRequestsTotal:    intelligenceMetricsImageReq.Load(),
		ImageOnlyTotal:        intelligenceMetricsImageOnly.Load(),
		ClassifierDisabled:    intelligenceMetricsDisabled.Load(),
		ClassifierSkipped:     intelligenceMetricsSkipped.Load(),
		ClassifierAttempted:   intelligenceMetricsAttempted.Load(),
		ShadowTotal:           intelligenceMetricsShadow.Load(),
		LLMCacheHits:          intelligenceMetricsCacheHits.Load(),
		LLMCalls:              intelligenceMetricsLLMCalls.Load(),
		LLMSuccess:            intelligenceMetricsLLMSuccess.Load(),
		LLMErrors:             intelligenceMetricsLLMErrors.Load(),
		LLMTimeouts:           intelligenceMetricsLLMTimeouts.Load(),
		LLMHTTP429:            intelligenceMetricsLLM429.Load(),
		LLMInvalidJSON:        intelligenceMetricsLLMInvalidJSON.Load(),
		LLMTrue:               intelligenceMetricsLLMTrue.Load(),
		LLMFalse:              intelligenceMetricsLLMFalse.Load(),
		LLMLatencyCount:       intelligenceMetricsLatencyCount.Load(),
		LLMLatencySumMs:       intelligenceMetricsLatencySumMs.Load(),
		LLMLatencyMaxMs:       intelligenceMetricsLatencyMaxMs.Load(),
		LLMLatencyBuckets:     make(map[string]uint64),
		RuleHits:              make(map[string]uint64),
		LLMResultTypes:        make(map[string]uint64),
		LLMStickyHits:         intelligenceMetricsStickyHits.Load(),
		LLMSharedCacheErrors:  intelligenceMetricsSharedCacheErrors.Load(),
		LLMSharedLockWaits:    intelligenceMetricsSharedLockWaits.Load(),
		LLMSharedLockFallback: intelligenceMetricsSharedLockFallback.Load(),
	}
	for i, name := range intelligenceMetricsBuckets {
		s.LLMLatencyBuckets[name] = intelligenceMetricsBucketCounts[i].Load()
	}
	intelligenceMetricsMu.Lock()
	for k, v := range intelligenceMetricsRuleHits {
		s.RuleHits[k] = v
	}
	for k, v := range intelligenceMetricsResultTypes {
		s.LLMResultTypes[k] = v
	}
	intelligenceMetricsMu.Unlock()
	return s
}
