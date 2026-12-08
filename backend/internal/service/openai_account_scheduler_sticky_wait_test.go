package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestDefaultOpenAIAccountScheduler_ShouldEscapeStickyAccount_MinSamples(t *testing.T) {
	stats := newOpenAIAccountRuntimeStats()
	accountID := int64(21401)
	scheduler := &defaultOpenAIAccountScheduler{stats: stats}
	slow := 20000
	stats.report(accountID, true, &slow, 0)

	// minSamples 未配置时保持旧行为：单个慢样本即逃逸。
	reason, _, _, escape := scheduler.shouldEscapeStickyAccount(accountID, openAIStickyEscapeConfig{enabled: true, ttftMs: 15000, errorRate: 0.5})
	require.True(t, escape)
	require.Equal(t, "ttft", reason)

	// 要求 2 个样本时，单个慢样本不再触发。
	cfg := openAIStickyEscapeConfig{enabled: true, ttftMs: 15000, errorRate: 0.5, minSamples: 2}
	reason, _, _, escape = scheduler.shouldEscapeStickyAccount(accountID, cfg)
	require.False(t, escape)
	require.Empty(t, reason)

	// 第二个慢样本到达后触发。
	stats.report(accountID, true, &slow, 0)
	reason, _, _, escape = scheduler.shouldEscapeStickyAccount(accountID, cfg)
	require.True(t, escape)
	require.Equal(t, "ttft", reason)
}

func TestOpenAIGatewayService_SelectAccountWithScheduler_SessionStickyBusyWaitsWhenQueueHasRoom(t *testing.T) {
	ctx := context.Background()
	groupID := int64(10201)
	accounts := []Account{
		{ID: 21411, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{groupID}},
		{ID: 21412, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID}},
	}
	build := func(waiting int) (*OpenAIGatewayService, *schedulerTestGatewayCache) {
		cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:session_hash_sticky_busy_wait": 21411}}
		cfg := &config.Config{}
		cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
		cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs = 15000
		cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate = 0.5
		cfg.Gateway.OpenAIScheduler.StickyEscapeWaitOnBusy = true
		cfg.Gateway.Scheduling.StickySessionMaxWaiting = 2
		cfg.Gateway.Scheduling.StickySessionWaitTimeout = 45 * time.Second
		concurrencyCache := schedulerTestConcurrencyCache{
			acquireResults: map[int64]bool{21411: false, 21412: true},
			waitCounts:     map[int64]int{21411: waiting},
			loadMap: map[int64]*AccountLoadInfo{
				21411: {AccountID: 21411, LoadRate: 95, WaitingCount: waiting},
				21412: {AccountID: 21412, LoadRate: 1, WaitingCount: 0},
			},
		}
		return &OpenAIGatewayService{
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
			cache:              cache,
			cfg:                cfg,
			rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
			concurrencyService: NewConcurrencyService(concurrencyCache),
		}, cache
	}

	// 等待队列有空位：留在粘性账号上排队，保留缓存。
	svc, _ := build(0)
	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "session_hash_sticky_busy_wait", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.NotNil(t, selection.Account)
	require.Equal(t, int64(21411), selection.Account.ID)
	require.NotNil(t, selection.WaitPlan)
	require.Equal(t, openAIAccountScheduleLayerSessionSticky, decision.Layer)

	// 等待队列已满：退回旧行为，逃逸到其它账号。
	svc, _ = build(999)
	selection, decision, err = svc.SelectAccountWithScheduler(ctx, &groupID, "", "session_hash_sticky_busy_wait", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.NotNil(t, selection.Account)
	require.Equal(t, int64(21412), selection.Account.ID)
	require.Nil(t, selection.WaitPlan)
	require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}
