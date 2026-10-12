//go:build unit

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
)

type blockingPolicyClient struct {
	called chan struct{}
	allow  chan struct{}
	order  []int64
	once   sync.Once
}

func (p *blockingPolicyClient) RankBatch(_ context.Context, _ *pluginv1.SchedulingBatchRequest) (*pluginv1.SchedulingBatchResponse, error) {
	p.once.Do(func() { close(p.called) })
	<-p.allow
	order := p.order
	if len(order) == 0 {
		order = []int64{2, 1}
	}
	return &pluginv1.SchedulingBatchResponse{OrderedAccountIDs: order, ValidForMS: 5000}, nil
}

func TestAPIKeySchedulerUsesValidatedPluginSnapshotAfterBackgroundRefresh(t *testing.T) {
	client := &blockingPolicyClient{called: make(chan struct{}), allow: make(chan struct{}), order: []int64{1, 2}}
	manager := &PluginManager{}
	manager.policyRoute.Store(&pluginRoute{pluginID: 7, rolloutPercent: 100, runtime: &pluginRuntime{policy: client}})
	expensiveRate, cheapRate := 0.8, 0.25
	expensive := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &expensiveRate}
	cheap := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &cheapRate}
	cfg := &config.Config{}
	enableSmartPolicyForTest(cfg)
	store := newAPIKeyScheduleHealthStore(16)
	for i := 0; i < 30; i++ {
		store.ObserveAt(1, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
		store.ObserveAt(2, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
	}
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg, pluginManager: manager, openaiAPIKeyScheduleHealth: store}}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "model-a", UseUpstreamTokenCost: true}
	first := scheduler.buildOpenAIAccountLoadPlan(context.Background(), req, []*Account{expensive, cheap}, nil)
	require.Equal(t, cheap.ID, first.selectionOrder[0].account.ID)
	select {
	case <-client.called:
	case <-time.After(time.Second):
		t.Fatal("plugin was not called in background")
	}
	close(client.allow)
	require.Eventually(t, func() bool {
		plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), req, []*Account{expensive, cheap}, nil)
		return plan.selectionOrder[0].account.ID == expensive.ID
	}, time.Second, time.Millisecond)
}

func TestAPIKeySchedulerNeverOffersDegradedAccountToPolicyPlugin(t *testing.T) {
	client := &blockingPolicyClient{called: make(chan struct{}), allow: make(chan struct{}), order: []int64{1, 2}}
	manager := &PluginManager{}
	manager.policyRoute.Store(&pluginRoute{pluginID: 7, rolloutPercent: 100, runtime: &pluginRuntime{policy: client}})
	cheapRate, goodRate := 0.1, 0.8
	cheap := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &cheapRate}
	good := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &goodRate}
	store := newAPIKeyScheduleHealthStore(16)
	for i := 0; i < 30; i++ {
		store.ObserveAt(1, "model-a", "all", APIKeyScheduleOutcome{Err: &UpstreamFailoverError{StatusCode: 502}}, time.Now())
		store.ObserveAt(2, "model-a", "all", APIKeyScheduleOutcome{Success: true}, time.Now())
	}
	cfg := &config.Config{}
	enableSmartPolicyForTest(cfg)
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg, pluginManager: manager, openaiAPIKeyScheduleHealth: store}}
	plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{
		Platform: PlatformOpenAI, RequestedModel: "model-a", UseUpstreamTokenCost: true,
	}, []*Account{cheap, good}, nil)
	require.Equal(t, good.ID, plan.selectionOrder[0].account.ID)
	select {
	case <-client.called:
		t.Fatal("degraded candidate was offered to plugin")
	default:
	}
}

func TestValidatePluginPolicyOrderRejectsUnknownDuplicateAndMissingAccounts(t *testing.T) {
	candidates := []pluginv1.SchedulingCandidate{{AccountID: 1}, {AccountID: 2}}
	for _, response := range []*pluginv1.SchedulingBatchResponse{
		{OrderedAccountIDs: []int64{2, 2}, ValidForMS: 5000},
		{OrderedAccountIDs: []int64{2, 999}, ValidForMS: 5000},
		{OrderedAccountIDs: []int64{2}, ValidForMS: 5000},
		{OrderedAccountIDs: []int64{2, 1}, ValidForMS: 60000},
	} {
		_, valid := validatePluginPolicyOrder(response, candidates)
		require.False(t, valid)
	}
	order, valid := validatePluginPolicyOrder(&pluginv1.SchedulingBatchResponse{
		OrderedAccountIDs: []int64{2, 1}, ValidForMS: 5000,
	}, candidates)
	require.True(t, valid)
	require.Equal(t, []int64{2, 1}, order)
}

func TestPolicyPluginRefreshRunsOffRequestPathAndFallsBackUntilReady(t *testing.T) {
	client := &blockingPolicyClient{called: make(chan struct{}), allow: make(chan struct{})}
	manager := &PluginManager{}
	manager.policyRoute.Store(&pluginRoute{pluginID: 7, rolloutPercent: 100, runtime: &pluginRuntime{policy: client}})
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "model-a"}
	candidates := []pluginv1.SchedulingCandidate{{AccountID: 1}, {AccountID: 2}}
	require.Nil(t, manager.APIKeyPolicyOrder(req, candidates, 17))
	select {
	case <-client.called:
	case <-time.After(time.Second):
		t.Fatal("policy refresh was not scheduled")
	}
	require.Nil(t, manager.APIKeyPolicyOrder(req, candidates, 17), "blocked plugin must not block request selection")
	close(client.allow)
	require.Eventually(t, func() bool {
		return len(manager.APIKeyPolicyOrder(req, candidates, 17)) == 2
	}, time.Second, time.Millisecond)
	require.Equal(t, []int64{2, 1}, manager.APIKeyPolicyOrder(req, candidates, 17))
	manager.policySnapshotMu.Lock()
	manager.policySnapshots[pluginPolicyRouteKey(req)].expiresAt = time.Now().Add(-time.Second)
	manager.policySnapshotMu.Unlock()
	require.Nil(t, manager.APIKeyPolicyOrder(req, candidates, 17), "过期排序必须退回内置策略")
}
