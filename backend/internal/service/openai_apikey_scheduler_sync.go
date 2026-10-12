package service

import (
	"context"
	"time"
)

const apiKeyScheduleSharedReadLimit = 64

func (s *OpenAIGatewayService) maybeFlushAPIKeyScheduleMetrics() {
	if s == nil || s.apiKeyScheduleMetrics == nil || s.openaiAPIKeyScheduleHealth == nil {
		return
	}
	now := time.Now().UnixNano()
	last := s.apiKeyMetricsFlushAt.Load()
	if remaining := time.Second - time.Duration(now-last); remaining > 0 {
		s.scheduleAPIKeyMetricsFlush(remaining)
		return
	}
	if !s.apiKeyMetricsFlushing.CompareAndSwap(false, true) {
		s.scheduleAPIKeyMetricsFlush(time.Second)
		return
	}
	if !s.apiKeyMetricsFlushAt.CompareAndSwap(last, now) {
		s.apiKeyMetricsFlushing.Store(false)
		s.scheduleAPIKeyMetricsFlush(time.Second)
		return
	}
	go func() {
		defer func() {
			s.apiKeyMetricsFlushing.Store(false)
			if s.openaiAPIKeyScheduleHealth.HasPending() {
				s.scheduleAPIKeyMetricsFlush(time.Second)
			}
		}()
		deltas := s.openaiAPIKeyScheduleHealth.DrainPending()
		if len(deltas) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := s.apiKeyScheduleMetrics.AddAPIKeyScheduleMetricDeltas(ctx, deltas)
		cancel()
		if err != nil {
			s.openaiAPIKeyScheduleHealth.RequeuePending(deltas)
		}
	}()
}

func (s *OpenAIGatewayService) scheduleAPIKeyMetricsFlush(delay time.Duration) {
	if s == nil || !s.apiKeyMetricsFlushScheduled.CompareAndSwap(false, true) {
		return
	}
	if delay < 50*time.Millisecond {
		delay = 50 * time.Millisecond
	}
	time.AfterFunc(delay, func() {
		s.apiKeyMetricsFlushScheduled.Store(false)
		if s.openaiAPIKeyScheduleHealth.HasPending() {
			s.maybeFlushAPIKeyScheduleMetrics()
		}
	})
}

func (s *OpenAIGatewayService) maybeRefreshAPIKeyScheduleMetrics(identities []APIKeyScheduleMetricIdentity) {
	if s == nil || s.apiKeyScheduleMetrics == nil || s.openaiAPIKeyScheduleHealth == nil || len(identities) == 0 {
		return
	}
	s.apiKeyMetricsReadMu.Lock()
	if s.apiKeyMetricsReadSet == nil {
		s.apiKeyMetricsReadSet = make(map[APIKeyScheduleMetricIdentity]struct{})
	}
	for _, identity := range identities {
		if identity.AccountID > 0 && len(s.apiKeyMetricsReadSet) < apiKeyScheduleSharedReadLimit {
			s.apiKeyMetricsReadSet[identity] = struct{}{}
		}
	}
	now := time.Now().UnixNano()
	last := s.apiKeyMetricsRefreshAt.Load()
	if now-last < int64(5*time.Second) || !s.apiKeyMetricsRefreshing.CompareAndSwap(false, true) {
		s.apiKeyMetricsReadMu.Unlock()
		return
	}
	if !s.apiKeyMetricsRefreshAt.CompareAndSwap(last, now) {
		s.apiKeyMetricsRefreshing.Store(false)
		s.apiKeyMetricsReadMu.Unlock()
		return
	}
	batch := make([]APIKeyScheduleMetricIdentity, 0, len(s.apiKeyMetricsReadSet))
	for identity := range s.apiKeyMetricsReadSet {
		batch = append(batch, identity)
	}
	s.apiKeyMetricsReadSet = make(map[APIKeyScheduleMetricIdentity]struct{})
	s.apiKeyMetricsReadMu.Unlock()
	go func() {
		defer s.apiKeyMetricsRefreshing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		snapshot, err := s.apiKeyScheduleMetrics.ReadAPIKeyScheduleHealth(ctx, batch, time.Now())
		cancel()
		if err != nil {
			return
		}
		updatedAt := time.Now()
		for identity, health := range snapshot {
			s.openaiAPIKeyScheduleHealth.SetSharedAt(identity.AccountID, identity.Model, identity.Endpoint, health, updatedAt)
		}
	}()
}
