package service

import (
	"context"
	"hash/fnv"
	"sort"
	"strconv"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

const pluginPolicyMaxCandidates = 256

type pluginPolicySnapshot struct {
	route      *pluginRoute
	candidates uint64
	order      []int64
	expiresAt  time.Time
	retryAfter time.Time
	refreshing bool
}

func pluginPolicyCandidateFingerprint(candidates []pluginv1.SchedulingCandidate) uint64 {
	ids := make([]int64, len(candidates))
	for i, candidate := range candidates {
		ids[i] = candidate.AccountID
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	hash := fnv.New64a()
	for _, id := range ids {
		_, _ = hash.Write([]byte(strconv.FormatInt(id, 10)))
		_, _ = hash.Write([]byte{0})
	}
	return hash.Sum64()
}

func pluginPolicyRouteKey(req OpenAIAccountScheduleRequest) string {
	return strconv.FormatInt(derefGroupID(req.GroupID), 10) + "|" + req.Platform + "|" + req.RequestedModel + "|" +
		req.Endpoint + "|" + string(req.RequiredCapability) + "|" + string(req.RequiredTransport)
}

// APIKeyPolicyOrder reads an immutable local snapshot only. The plugin RPC is
// launched in a bounded goroutine and never runs in the request selection path.
func (m *PluginManager) APIKeyPolicyOrder(req OpenAIAccountScheduleRequest, candidates []pluginv1.SchedulingCandidate, seed uint64) []int64 {
	if m == nil || len(candidates) == 0 || len(candidates) > pluginPolicyMaxCandidates {
		return nil
	}
	route := m.policyRoute.Load()
	if route == nil || route.runtime == nil || route.runtime.policy == nil ||
		route.rolloutPercent <= 0 || int(seed%100) >= route.rolloutPercent ||
		(route.runtime.client != nil && route.runtime.client.Exited()) {
		return nil
	}
	key := pluginPolicyRouteKey(req)
	fingerprint := pluginPolicyCandidateFingerprint(candidates)
	now := time.Now()
	m.policySnapshotMu.Lock()
	if m.policySnapshots == nil {
		m.policySnapshots = make(map[string]*pluginPolicySnapshot)
	}
	entry := m.policySnapshots[key]
	if entry == nil || entry.route != route || entry.candidates != fingerprint {
		if len(m.policySnapshots) >= 1024 {
			for oldKey := range m.policySnapshots {
				delete(m.policySnapshots, oldKey)
				break
			}
		}
		entry = &pluginPolicySnapshot{route: route, candidates: fingerprint}
		m.policySnapshots[key] = entry
	}
	if now.Before(entry.expiresAt) && len(entry.order) == len(candidates) {
		order := append([]int64(nil), entry.order...)
		m.policySnapshotMu.Unlock()
		return order
	}
	if entry.refreshing || now.Before(entry.retryAfter) || m.policyRefreshCount.Add(1) > 8 {
		if !entry.refreshing && !now.Before(entry.retryAfter) {
			m.policyRefreshCount.Add(-1)
		}
		m.policySnapshotMu.Unlock()
		return nil
	}
	entry.refreshing = true
	m.policySnapshotMu.Unlock()
	request := &pluginv1.SchedulingBatchRequest{
		GroupID: derefGroupID(req.GroupID), Model: req.RequestedModel,
		Endpoint:   req.Endpoint,
		Candidates: append([]pluginv1.SchedulingCandidate(nil), candidates...),
	}
	go m.refreshAPIKeyPolicyOrder(key, entry, route, request)
	return nil
}

func (m *PluginManager) refreshAPIKeyPolicyOrder(key string, entry *pluginPolicySnapshot, route *pluginRoute, request *pluginv1.SchedulingBatchRequest) {
	defer m.policyRefreshCount.Add(-1)
	var response *pluginv1.SchedulingBatchResponse
	var err error
	if route.runtime.beginRequest() {
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		response, err = route.runtime.rankSchedulingCandidates(ctx, request)
		cancel()
		route.runtime.finishRequest()
	}
	order, valid := validatePluginPolicyOrder(response, request.Candidates)
	m.policySnapshotMu.Lock()
	defer m.policySnapshotMu.Unlock()
	if m.policySnapshots[key] != entry || m.policyRoute.Load() != route {
		return
	}
	entry.refreshing = false
	if err != nil || !valid {
		entry.retryAfter = time.Now().Add(2 * time.Second)
		return
	}
	entry.order = order
	ttl := time.Duration(response.ValidForMS) * time.Millisecond
	if ttl > 5*time.Second {
		ttl = 5 * time.Second
	}
	entry.expiresAt = time.Now().Add(ttl)
}

func validatePluginPolicyOrder(response *pluginv1.SchedulingBatchResponse, candidates []pluginv1.SchedulingCandidate) ([]int64, bool) {
	if response == nil || response.ValidForMS < 500 || response.ValidForMS > 10000 ||
		len(response.OrderedAccountIDs) != len(candidates) || len(candidates) == 0 {
		return nil, false
	}
	allowed := make(map[int64]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate.AccountID <= 0 {
			return nil, false
		}
		allowed[candidate.AccountID] = struct{}{}
	}
	if len(allowed) != len(candidates) {
		return nil, false
	}
	seen := make(map[int64]struct{}, len(candidates))
	for _, id := range response.OrderedAccountIDs {
		if _, ok := allowed[id]; !ok {
			return nil, false
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, false
		}
		seen[id] = struct{}{}
	}
	return append([]int64(nil), response.OrderedAccountIDs...), true
}
