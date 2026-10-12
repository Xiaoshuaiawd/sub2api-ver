package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	apiKeyScheduleBucketSeconds = 10
	apiKeyScheduleBucketCount   = 30
	apiKeyScheduleDefaultKeys   = 4096
)

var apiKeyScheduleTTFTBounds = [...]int{250, 500, 1000, 2000, 4000, 8000, 16000, 32000, 60000, 120000}

// APIKeyScheduleOutcome carries only the information needed for account health.
// Request content and credentials must never enter scheduler telemetry.
type APIKeyScheduleOutcome struct {
	Success      bool
	FirstTokenMs *int
	Err          error
}

type APIKeyScheduleHealth struct {
	Samples      int
	Successes    int
	Failures     int
	RateLimited  int
	Timeouts     int
	ShortSamples int
	ShortErrors  int
	ErrorRate    float64
	TTFTP95Ms    int
	HasTTFT      bool
}

type apiKeyScheduleHealthKey struct {
	accountID int64
	model     string
	endpoint  string
}

type apiKeyScheduleHealthBucket struct {
	epoch       int64
	samples     int
	successes   int
	failures    int
	rateLimited int
	timeouts    int
	ttft        [len(apiKeyScheduleTTFTBounds)]int
}

type apiKeyScheduleHealthEntry struct {
	buckets  [apiKeyScheduleBucketCount]apiKeyScheduleHealthBucket
	lastSeen int64
	shared   APIKeyScheduleHealth
	sharedAt time.Time
}

type APIKeyScheduleMetricDelta struct {
	BatchID       string
	AccountID     int64
	Model         string
	Endpoint      string
	Epoch         int64 // 30-second Redis bucket
	Samples       int
	Successes     int
	Failures      int
	RateLimited   int
	Timeouts      int
	TTFTHistogram [len(apiKeyScheduleTTFTBounds)]int
}

type apiKeyScheduleMetricKey struct {
	apiKeyScheduleHealthKey
	epoch int64
}

type apiKeyScheduleHealthStore struct {
	mu      sync.RWMutex
	entries map[apiKeyScheduleHealthKey]*apiKeyScheduleHealthEntry
	pending map[apiKeyScheduleMetricKey]*APIKeyScheduleMetricDelta
	retry   []APIKeyScheduleMetricDelta
	maxKeys int
}

var apiKeyScheduleBatchSequence atomic.Uint64

func newAPIKeyScheduleBatchID() string {
	var random [16]byte
	if _, err := rand.Read(random[:]); err == nil {
		return hex.EncodeToString(random[:])
	}
	return fmt.Sprintf("fallback-%d-%d", time.Now().UnixNano(), apiKeyScheduleBatchSequence.Add(1))
}

func newAPIKeyScheduleHealthStore(maxKeys int) *apiKeyScheduleHealthStore {
	if maxKeys <= 0 {
		maxKeys = apiKeyScheduleDefaultKeys
	}
	return &apiKeyScheduleHealthStore{
		entries: make(map[apiKeyScheduleHealthKey]*apiKeyScheduleHealthEntry),
		pending: make(map[apiKeyScheduleMetricKey]*APIKeyScheduleMetricDelta), maxKeys: maxKeys,
	}
}

func (s *apiKeyScheduleHealthStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

func (s *apiKeyScheduleHealthStore) HasPending() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.pending) > 0 || len(s.retry) > 0
}

func (s *apiKeyScheduleHealthStore) ObserveAt(accountID int64, model, endpoint string, outcome APIKeyScheduleOutcome, now time.Time) {
	if s == nil || accountID <= 0 {
		return
	}
	kind := classifyAPIKeyScheduleOutcome(outcome)
	if kind == apiKeyScheduleOutcomeIgnore {
		return
	}
	key := apiKeyScheduleHealthKey{accountID: accountID, model: strings.TrimSpace(model), endpoint: strings.TrimSpace(endpoint)}
	epoch := now.Unix() / apiKeyScheduleBucketSeconds
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.entries[key]
	if entry == nil {
		if len(s.entries) >= s.maxKeys {
			s.evictOldestLocked()
		}
		entry = &apiKeyScheduleHealthEntry{}
		s.entries[key] = entry
	}
	entry.lastSeen = now.UnixNano()
	index := int(epoch % apiKeyScheduleBucketCount)
	if index < 0 {
		index += apiKeyScheduleBucketCount
	}
	bucket := &entry.buckets[index]
	if bucket.epoch != epoch {
		*bucket = apiKeyScheduleHealthBucket{epoch: epoch}
	}
	bucket.samples++
	metricKey := apiKeyScheduleMetricKey{apiKeyScheduleHealthKey: key, epoch: now.Unix() / 30}
	delta := s.pending[metricKey]
	if delta == nil && len(s.pending) < s.maxKeys*10 {
		delta = &APIKeyScheduleMetricDelta{AccountID: accountID, Model: key.model, Endpoint: key.endpoint, Epoch: metricKey.epoch}
		s.pending[metricKey] = delta
	}
	if delta != nil {
		delta.Samples++
	}
	switch kind {
	case apiKeyScheduleOutcomeSuccess:
		bucket.successes++
		if delta != nil {
			delta.Successes++
		}
	case apiKeyScheduleOutcomeRateLimit:
		bucket.failures++
		bucket.rateLimited++
		if delta != nil {
			delta.Failures++
			delta.RateLimited++
		}
	case apiKeyScheduleOutcomeTimeout:
		bucket.failures++
		bucket.timeouts++
		if delta != nil {
			delta.Failures++
			delta.Timeouts++
		}
	default:
		bucket.failures++
		if delta != nil {
			delta.Failures++
		}
	}
	if outcome.FirstTokenMs != nil && *outcome.FirstTokenMs > 0 {
		for i, bound := range apiKeyScheduleTTFTBounds {
			if *outcome.FirstTokenMs <= bound || i == len(apiKeyScheduleTTFTBounds)-1 {
				bucket.ttft[i]++
				if delta != nil {
					delta.TTFTHistogram[i]++
				}
				break
			}
		}
	}
}

func (s *apiKeyScheduleHealthStore) DrainPending() []APIKeyScheduleMetricDelta {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 && len(s.retry) == 0 {
		return nil
	}
	deltas := make([]APIKeyScheduleMetricDelta, 0, len(s.pending)+len(s.retry))
	deltas = append(deltas, s.retry...)
	s.retry = nil
	batchID := newAPIKeyScheduleBatchID()
	for _, delta := range s.pending {
		copy := *delta
		copy.BatchID = batchID
		deltas = append(deltas, copy)
	}
	s.pending = make(map[apiKeyScheduleMetricKey]*APIKeyScheduleMetricDelta)
	return deltas
}

func (s *apiKeyScheduleHealthStore) RequeuePending(deltas []APIKeyScheduleMetricDelta) {
	if s == nil || len(deltas) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.retry)+len(deltas) > s.maxKeys*10 {
		return // Redis outage is prolonged: drop old telemetry, keep request path bounded.
	}
	s.retry = append(s.retry, deltas...)
}

func (s *apiKeyScheduleHealthStore) SetSharedAt(accountID int64, model, endpoint string, health APIKeyScheduleHealth, now time.Time) {
	if s == nil || accountID <= 0 {
		return
	}
	key := apiKeyScheduleHealthKey{accountID: accountID, model: strings.TrimSpace(model), endpoint: strings.TrimSpace(endpoint)}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.entries[key]
	if entry == nil {
		if len(s.entries) >= s.maxKeys {
			s.evictOldestLocked()
		}
		entry = &apiKeyScheduleHealthEntry{}
		s.entries[key] = entry
	}
	entry.shared, entry.sharedAt = health, now
	entry.lastSeen = now.UnixNano()
}

func (s *apiKeyScheduleHealthStore) evictOldestLocked() {
	var oldestKey apiKeyScheduleHealthKey
	oldestEpoch := int64(1<<63 - 1)
	for key, entry := range s.entries {
		if entry.lastSeen < oldestEpoch {
			oldestKey, oldestEpoch = key, entry.lastSeen
		}
	}
	delete(s.entries, oldestKey)
}

func (s *apiKeyScheduleHealthStore) SnapshotAt(accountID int64, model, endpoint string, now time.Time) APIKeyScheduleHealth {
	if s == nil || accountID <= 0 {
		return APIKeyScheduleHealth{}
	}
	key := apiKeyScheduleHealthKey{accountID: accountID, model: strings.TrimSpace(model), endpoint: strings.TrimSpace(endpoint)}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked(key, now)
}

func (s *apiKeyScheduleHealthStore) SnapshotBatchAt(identities []APIKeyScheduleMetricIdentity, now time.Time) map[APIKeyScheduleMetricIdentity]APIKeyScheduleHealth {
	result := make(map[APIKeyScheduleMetricIdentity]APIKeyScheduleHealth, len(identities))
	if s == nil {
		return result
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, identity := range identities {
		if identity.AccountID <= 0 {
			continue
		}
		key := apiKeyScheduleHealthKey{accountID: identity.AccountID, model: strings.TrimSpace(identity.Model), endpoint: strings.TrimSpace(identity.Endpoint)}
		result[identity] = s.snapshotLocked(key, now)
	}
	return result
}

func (s *apiKeyScheduleHealthStore) SnapshotBatchOrderedAt(identities []APIKeyScheduleMetricIdentity, now time.Time) []APIKeyScheduleHealth {
	result := make([]APIKeyScheduleHealth, len(identities))
	if s == nil {
		return result
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i, identity := range identities {
		if identity.AccountID <= 0 {
			continue
		}
		key := apiKeyScheduleHealthKey{accountID: identity.AccountID, model: strings.TrimSpace(identity.Model), endpoint: strings.TrimSpace(identity.Endpoint)}
		result[i] = s.snapshotLocked(key, now)
	}
	return result
}

// snapshotLocked is read-only; callers hold mu.RLock or mu.Lock.
func (s *apiKeyScheduleHealthStore) snapshotLocked(key apiKeyScheduleHealthKey, now time.Time) APIKeyScheduleHealth {
	current := now.Unix() / apiKeyScheduleBucketSeconds
	entry := s.entries[key]
	if entry == nil {
		return APIKeyScheduleHealth{}
	}
	var result APIKeyScheduleHealth
	var histogram [len(apiKeyScheduleTTFTBounds)]int
	ttftCount := 0
	for i := range entry.buckets {
		bucket := &entry.buckets[i]
		age := current - bucket.epoch
		if age < 0 || age >= apiKeyScheduleBucketCount {
			continue
		}
		result.Samples += bucket.samples
		result.Successes += bucket.successes
		result.Failures += bucket.failures
		result.RateLimited += bucket.rateLimited
		result.Timeouts += bucket.timeouts
		if age < 3 {
			result.ShortSamples += bucket.samples
			result.ShortErrors += bucket.failures
		}
		for j, count := range bucket.ttft {
			histogram[j] += count
			ttftCount += count
		}
	}
	if result.Samples > 0 {
		result.ErrorRate = float64(result.Failures) / float64(result.Samples)
	}
	if ttftCount > 0 {
		result.HasTTFT = true
		target := (ttftCount*95 + 99) / 100
		cumulative := 0
		for i, count := range histogram {
			cumulative += count
			if cumulative >= target {
				result.TTFTP95Ms = apiKeyScheduleTTFTBounds[i]
				break
			}
		}
	}
	if !entry.sharedAt.IsZero() && !now.Before(entry.sharedAt) && now.Sub(entry.sharedAt) < 30*time.Second {
		shared := entry.shared
		if shared.Samples > result.Samples {
			result.Samples = shared.Samples
		}
		if shared.Failures > result.Failures {
			result.Failures = shared.Failures
		}
		if shared.ErrorRate > result.ErrorRate {
			result.ErrorRate = shared.ErrorRate
		}
		if shared.RateLimited > result.RateLimited {
			result.RateLimited = shared.RateLimited
		}
		if shared.Timeouts > result.Timeouts {
			result.Timeouts = shared.Timeouts
		}
		if shared.ShortSamples > result.ShortSamples {
			result.ShortSamples = shared.ShortSamples
		}
		if shared.ShortErrors > result.ShortErrors {
			result.ShortErrors = shared.ShortErrors
		}
		if shared.HasTTFT && (!result.HasTTFT || shared.TTFTP95Ms > result.TTFTP95Ms) {
			result.HasTTFT, result.TTFTP95Ms = true, shared.TTFTP95Ms
		}
	}
	return result
}

type apiKeyScheduleOutcomeKind uint8

const (
	apiKeyScheduleOutcomeIgnore apiKeyScheduleOutcomeKind = iota
	apiKeyScheduleOutcomeSuccess
	apiKeyScheduleOutcomeFailure
	apiKeyScheduleOutcomeRateLimit
	apiKeyScheduleOutcomeTimeout
)

func classifyAPIKeyScheduleOutcome(outcome APIKeyScheduleOutcome) apiKeyScheduleOutcomeKind {
	if outcome.Success {
		return apiKeyScheduleOutcomeSuccess
	}
	var upstream *UpstreamFailoverError
	if errors.As(outcome.Err, &upstream) {
		if upstream.IsCredentialFailure() || upstream.RequestScopedTransient || upstream.Scope == GatewayFailureScopeRequest || upstream.Scope == GatewayFailureScopeProvider {
			return apiKeyScheduleOutcomeIgnore
		}
		if upstream.StatusCode == http.StatusTooManyRequests {
			return apiKeyScheduleOutcomeRateLimit
		}
		if upstream.StatusCode == 0 || upstream.StatusCode == http.StatusGatewayTimeout {
			return apiKeyScheduleOutcomeTimeout
		}
		if upstream.StatusCode >= 500 {
			return apiKeyScheduleOutcomeFailure
		}
		return apiKeyScheduleOutcomeIgnore
	}
	if errors.Is(outcome.Err, context.Canceled) || outcome.Err == context.DeadlineExceeded {
		return apiKeyScheduleOutcomeIgnore
	}
	var networkError net.Error
	if errors.As(outcome.Err, &networkError) {
		if networkError.Timeout() {
			return apiKeyScheduleOutcomeTimeout
		}
		return apiKeyScheduleOutcomeFailure
	}
	if errors.Is(outcome.Err, context.DeadlineExceeded) {
		return apiKeyScheduleOutcomeIgnore
	}
	if outcome.Err == nil {
		return apiKeyScheduleOutcomeFailure
	}
	return apiKeyScheduleOutcomeIgnore
}
