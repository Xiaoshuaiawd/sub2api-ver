package service

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type schedulerGuard429TestCache struct {
	ConcurrencyCache
	accountID int64
	cooldown  time.Duration
	cooling   []int64
	poolReads int
}

func (c *schedulerGuard429TestCache) OpenAISchedulerGuardAccounts(context.Context) ([]int64, []int64, error) {
	c.poolReads++
	return c.cooling, nil, nil
}

func (c *schedulerGuard429TestCache) OpenAISchedulerGuardAccountAvailable(_ context.Context, id int64, _ string) (bool, error) {
	return !slices.Contains(c.cooling, id), nil
}

func (*schedulerGuard429TestCache) OpenAISchedulerGuardBusyProbes(context.Context, []int64, string) ([]int64, error) {
	return nil, nil
}

func (*schedulerGuard429TestCache) AdmitOpenAISchedulerGuardAccount(context.Context, int64, string) (bool, bool, error) {
	return true, false, nil
}

func (c *schedulerGuard429TestCache) ObserveOpenAISchedulerGuardOutput(_ context.Context, id int64, _ string, cooldown time.Duration) error {
	c.accountID, c.cooldown = id, cooldown
	return nil
}

func (*schedulerGuard429TestCache) ReleaseOpenAISchedulerGuardProbe(context.Context, int64, string) error {
	return nil
}

func TestOpenAISchedulerGuardSharesTransientOAuth429Cooldown(t *testing.T) {
	cache := &schedulerGuard429TestCache{}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	svc := &OpenAIGatewayService{concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{"Retry-After": {"12"}}
	body := []byte(`{"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded"}}`)

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, body)

	require.Equal(t, account.ID, cache.accountID)
	require.Equal(t, 12*time.Second, cache.cooldown)
	require.False(t, svc.shouldRetryOpenAIOAuth429OnSameAccount(account, http.StatusTooManyRequests, false))
}

func TestOpenAISchedulerGuardCountsActualOutput(t *testing.T) {
	require.False(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.created"}`, ""))
	require.False(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.output_text.delta","delta":" "}`, ""))
	require.True(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.output_text.delta","delta":"Hello"}`, ""))
	require.False(t, openAIChatPayloadHasGuardOutput(`{"choices":[{"delta":{"role":"assistant","content":" "}}]}`))
	require.True(t, openAIChatPayloadHasGuardOutput(`{"choices":[{"delta":{"content":"Hello"}}]}`))
}

func TestOpenAISchedulerGuardCoolsAtTwentySeconds(t *testing.T) {
	cache := &schedulerGuard429TestCache{}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	svc := &OpenAIGatewayService{concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	ctx := context.Background()

	svc.ObserveOpenAISchedulerGuardOutput(ctx, account, 20*time.Second-time.Millisecond)
	require.Zero(t, cache.cooldown)
	svc.ObserveOpenAISchedulerGuardOutput(ctx, account, 20*time.Second)
	require.Equal(t, account.ID, cache.accountID)
	require.Equal(t, 10*time.Minute, cache.cooldown)

	cache.cooldown = 0
	failure := svc.newOpenAIFirstOutputTimeoutError(ctx, nil, account, nil, "", time.Now().Add(-21*time.Second), "gpt-5.4", "", 20*time.Second, "semantic_output", nil)
	require.Equal(t, 10*time.Minute, cache.cooldown)
	require.False(t, svc.ShouldReplaceOpenAISchedulerStickyAccount(account, failure))
}

func TestOpenAISchedulerGuardLooksPastFullTopKInLargePool(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	const topK = 7
	groupID := int64(17)
	accounts := make([]Account, 0, 900)
	load := make(map[int64]*AccountLoadInfo)
	for id := int64(1); id <= 900; id++ {
		account := Account{
			ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
			Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID},
		}
		if id <= topK {
			account.Priority = 0
			load[id] = &AccountLoadInfo{AccountID: id, CurrentConcurrency: 1, LoadRate: 100}
		}
		accounts = append(accounts, account)
	}
	var acquired []int64
	concurrency := &schedulerGuard429TestCache{ConcurrencyCache: schedulerTestConcurrencyCache{
		loadMap: load, acquiredIDs: &acquired,
	}}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = topK
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 10
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Load = 1
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts},
		cfg:         cfg, pluginManager: manager, concurrencyService: NewConcurrencyService(concurrency),
		rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"),
	}

	selection, decision, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	if selection.ReleaseFunc != nil {
		defer selection.ReleaseFunc()
	}
	require.Equal(t, 900, decision.CandidateCount)
	require.Equal(t, topK, decision.TopK)
	require.True(t, selection.Acquired, "an idle account outside TopK should be used before creating a wait plan")
	require.Greater(t, selection.Account.ID, int64(topK))
	require.Equal(t, []int64{selection.Account.ID}, acquired)
}

type schedulerGuardSlotTestCache struct {
	schedulerGuard429TestCache
	active    map[int64]int
	loadSizes []int
}

func (c *schedulerGuardSlotTestCache) AcquireAccountSlot(_ context.Context, id int64, limit int, _ string) (bool, error) {
	if c.active[id] >= limit {
		return false, nil
	}
	c.active[id]++
	return true, nil
}

func (c *schedulerGuardSlotTestCache) ReleaseAccountSlot(_ context.Context, id int64, _ string) error {
	c.active[id]--
	return nil
}

func (c *schedulerGuardSlotTestCache) GetAccountsLoadBatch(_ context.Context, accounts []AccountWithConcurrency) (map[int64]*AccountLoadInfo, error) {
	c.loadSizes = append(c.loadSizes, len(accounts))
	load := make(map[int64]*AccountLoadInfo, len(accounts))
	for _, account := range accounts {
		load[account.ID] = &AccountLoadInfo{AccountID: account.ID, CurrentConcurrency: c.active[account.ID]}
	}
	return load, nil
}

func TestOpenAISchedulerGuardSpreadsNewSessionsAcrossLargePool(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	const size = 3000
	groupID := int64(17)
	accounts := make([]Account, 0, size)
	for id := int64(1); id <= size; id++ {
		accounts = append(accounts, Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Status: StatusActive, Schedulable: true, Concurrency: 8, Priority: int(id), GroupIDs: []int64{groupID}})
	}
	cache := &schedulerGuardSlotTestCache{active: make(map[int64]int)}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 10
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: cfg,
		pluginManager: manager, concurrencyService: NewConcurrencyService(cache),
		rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("false"),
	}
	svc.concurrencyService.SetAccountLoadBatchCacheTTL(0)
	ctx := context.Background()
	selected := make(map[int64]int)
	for i := 0; i < 600; i++ {
		selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "session-"+strconv.Itoa(i), "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.True(t, selection.Acquired)
		selected[selection.Account.ID]++
		selection.ReleaseFunc()
	}
	require.GreaterOrEqual(t, len(selected), 480)
	require.Len(t, cache.loadSizes, 600)
	for _, size := range cache.loadSizes {
		require.LessOrEqual(t, size, 32, "an idle pool should be scheduled from a single load batch")
	}
	maxSelections := 0
	for _, count := range selected {
		maxSelections = max(maxSelections, count)
	}
	t.Logf("600 new sessions selected %d of %d accounts, most selected account served %d sessions", len(selected), size, maxSelections)
	require.LessOrEqual(t, maxSelections, 6)
}

type schedulerGuardBatchFallbackCache struct {
	schedulerGuardSlotTestCache
}

func (c *schedulerGuardBatchFallbackCache) GetAccountsLoadBatch(ctx context.Context, accounts []AccountWithConcurrency) (map[int64]*AccountLoadInfo, error) {
	loads, err := c.schedulerGuardSlotTestCache.GetAccountsLoadBatch(ctx, accounts)
	if len(accounts) <= 32 {
		for _, account := range accounts {
			loads[account.ID].CurrentConcurrency = account.MaxConcurrency
		}
	}
	return loads, err
}

func TestOpenAISchedulerGuardFallsBackAfterFourLoadBatches(t *testing.T) {
	const size = 256
	groupID := int64(17)
	accounts := make([]Account, 0, size)
	for id := int64(1); id <= size; id++ {
		accounts = append(accounts, Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}})
	}
	cache := &schedulerGuardBatchFallbackCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: make(map[int64]int)}}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: &config.Config{},
		pluginManager: manager, concurrencyService: NewConcurrencyService(cache),
	}
	selection, decision, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "large-pool", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.True(t, selection.Acquired)
	defer selection.ReleaseFunc()
	require.Equal(t, size, decision.CandidateCount)
	require.Equal(t, []int{32, 32, 32, 32, size}, cache.loadSizes)
}

func TestOpenAISchedulerGuardUsesConfiguredConcurrency(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	groupID := int64(17)
	for _, limit := range []int{0, 1, 5} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
				Schedulable: true, Concurrency: limit, GroupIDs: []int64{groupID}}
			cache := &schedulerGuardSlotTestCache{active: make(map[int64]int)}
			manager := &PluginManager{}
			manager.schedulerGuardID.Store(1)
			svc := &OpenAIGatewayService{
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}, cfg: &config.Config{},
				pluginManager: manager, concurrencyService: NewConcurrencyService(cache),
			}
			selectAccount := func() *AccountSelectionResult {
				t.Helper()
				selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				return selection
			}
			attempts := limit
			if limit == 0 {
				attempts = 5
			}
			for range attempts {
				selection := selectAccount()
				require.True(t, selection.Acquired)
				defer selection.ReleaseFunc()
			}
			if limit > 0 {
				selection := selectAccount()
				require.False(t, selection.Acquired)
				require.NotNil(t, selection.WaitPlan)
				require.Equal(t, limit, selection.WaitPlan.MaxConcurrency)
			}
		})
	}
}

func TestOpenAISchedulerGuardKeepsStickyBindingAcrossCapacitySpillover(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	groupID := int64(17)
	accounts := []Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 8, GroupIDs: []int64{groupID}},
		{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 8, GroupIDs: []int64{groupID}},
	}
	cache := &schedulerGuardSlotTestCache{active: map[int64]int{1: accounts[0].Concurrency - 1}}
	sticky := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:warm": 1}}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: &config.Config{}, cache: sticky,
		pluginManager: manager, concurrencyService: NewConcurrencyService(cache),
		rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"),
	}
	selectWarm := func() *AccountSelectionResult {
		t.Helper()
		selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "warm", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.True(t, selection.Acquired)
		return selection
	}
	warm := selectWarm()
	require.EqualValues(t, 1, warm.Account.ID)
	require.Empty(t, cache.loadSizes, "a warm sticky hit shouldn't query the pool's load")
	require.Zero(t, cache.poolReads, "a warm sticky hit shouldn't query the pool's cooldowns")
	spillover := selectWarm()
	require.EqualValues(t, 2, spillover.Account.ID)
	defer spillover.ReleaseFunc()
	require.True(t, spillover.PreservesStickyBinding())
	require.EqualValues(t, 1, sticky.sessionBindings["openai:warm"])
	warm.ReleaseFunc()
	resumed := selectWarm()
	defer resumed.ReleaseFunc()
	require.EqualValues(t, 1, resumed.Account.ID)
}

type guardedStickyTestRepo struct {
	schedulerTestOpenAIAccountRepo
	readErr error
}

func (r *guardedStickyTestRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if id == 1 && r.readErr != nil {
		return nil, r.readErr
	}
	return r.schedulerTestOpenAIAccountRepo.GetByID(ctx, id)
}

type guardedStickyTestCache struct {
	schedulerTestGatewayCache
}

func (c *guardedStickyTestCache) CompareAndBindSessionAccountID(_ context.Context, _ int64, key string, accountID int64, _ []int64, _ time.Duration) (bool, error) {
	if c.sessionBindings == nil {
		c.sessionBindings = make(map[string]int64)
	}
	if existing, ok := c.sessionBindings[key]; ok && existing != accountID {
		return false, nil
	}
	c.sessionBindings[key] = accountID
	return true, nil
}

func (c *guardedStickyTestCache) DeleteSessionAccountIDIfMatch(ctx context.Context, groupID int64, key string, expected int64) error {
	if c.sessionBindings[key] == expected {
		return c.DeleteSessionAccountID(ctx, groupID, key)
	}
	return nil
}

func TestOpenAISchedulerGuardDistinguishesTemporaryAndInvalidStickyAccounts(t *testing.T) {
	groupID := int64(17)
	now := time.Now()
	for _, tc := range []struct {
		name     string
		change   func(*Account, *guardedStickyTestRepo)
		wantKeep bool
	}{
		{"read failure", func(_ *Account, repo *guardedStickyTestRepo) { repo.readErr = errors.New("temporary read failure") }, true},
		{"model rate limit", func(account *Account, _ *guardedStickyTestRepo) {
			setAccountModelRateLimitSnapshot(account, "gpt-5.1", now.Add(time.Minute), "", now)
		}, true},
		{"deleted", func(_ *Account, repo *guardedStickyTestRepo) { repo.readErr = ErrAccountNotFound }, false},
		{"moved", func(account *Account, _ *guardedStickyTestRepo) { account.GroupIDs = []int64{42} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
				Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}}
			repo := &guardedStickyTestRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{original}}}
			tc.change(&repo.accounts[0], repo)
			const key = "openai:warm"
			sticky := &guardedStickyTestCache{schedulerTestGatewayCache: schedulerTestGatewayCache{sessionBindings: map[string]int64{key: 1}}}
			loads := &schedulerGuardSlotTestCache{active: make(map[int64]int)}
			manager := &PluginManager{}
			manager.schedulerGuardID.Store(1)
			svc := &OpenAIGatewayService{accountRepo: repo, cache: sticky, cfg: &config.Config{},
				pluginManager: manager, concurrencyService: NewConcurrencyService(loads)}
			scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
			req := OpenAIAccountScheduleRequest{GroupID: &groupID, Platform: PlatformOpenAI, SessionHash: "warm", RequestedModel: "gpt-5.1"}
			result, preserve, err := scheduler.selectBySessionHash(context.Background(), req)
			require.NoError(t, err)
			require.Nil(t, result)
			require.Equal(t, tc.wantKeep, preserve)
			if tc.wantKeep {
				require.EqualValues(t, 1, sticky.sessionBindings[key])
				repo.accounts[0], repo.readErr = original, nil
				result, _, err = scheduler.selectBySessionHash(context.Background(), req)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.True(t, result.Acquired)
				require.EqualValues(t, 1, result.Account.ID)
				result.ReleaseFunc()
			} else {
				require.NotContains(t, sticky.sessionBindings, key)
			}
		})
	}
}

func TestOpenAISchedulerGuardRequestOverloadKeepsStickyAccountHealthy(t *testing.T) {
	stats := newOpenAIAccountRuntimeStats()
	scheduler := &defaultOpenAIAccountScheduler{stats: stats}
	const accountID int64 = 42
	cfg := openAIStickyEscapeConfig{enabled: true, errorRate: 0.5, ttftMs: 15000}
	body := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)
	failure := newOpenAIUpstreamFailoverError(http.StatusServiceUnavailable, nil, body, "", false)
	require.True(t, failure.RequestScopedTransient)
	require.True(t, failure.ShouldRetryNextAccount())
	for range 4 {
		if failure.ShouldReportAccountScheduleFailure() {
			stats.report(accountID, false, nil)
		}
	}
	_, _, _, escaped := scheduler.shouldEscapeStickyAccount(accountID, cfg)
	require.False(t, escaped)

	accountFailure := &UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	require.True(t, accountFailure.ShouldReportAccountScheduleFailure())
	for range 4 {
		stats.report(accountID, false, nil)
	}
	reason, _, _, escaped := scheduler.shouldEscapeStickyAccount(accountID, cfg)
	require.True(t, escaped)
	require.Equal(t, "error_rate", reason)
}

func TestOpenAISchedulerGuardStickySelectionUsesSharedLatencyCooldown(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	const stickyID, spareID int64 = 21101, 21102
	const sessionHash = "warm-responses-session"
	groupID := int64(10101)
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	concurrency := &schedulerGuard429TestCache{ConcurrencyCache: schedulerTestConcurrencyCache{}}
	stats := newOpenAIAccountRuntimeStats()
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs = 15000
	cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate = 0.5
	svc := &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{
			{ID: stickyID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}},
			{ID: spareID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}},
		}},
		cache: &schedulerTestGatewayCache{
			sessionBindings: map[string]int64{"openai:" + sessionHash: stickyID},
		},
		cfg: cfg, pluginManager: manager, concurrencyService: NewConcurrencyService(concurrency),
		rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"), openaiAccountStats: stats,
	}
	ctx := context.WithValue(context.Background(), openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{})
	selectAccount := func(want int64, sticky bool) {
		t.Helper()
		selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		require.Equal(t, want, selection.Account.ID)
		require.Equal(t, sticky, decision.StickySessionHit)
	}

	slowTTFT := 24000
	stats.report(stickyID, true, &slowTTFT)
	concurrency.cooling = []int64{stickyID}
	selectAccount(spareID, false)

	concurrency.cooling = nil
	selectAccount(stickyID, true)

	for range 4 {
		stats.report(stickyID, false, nil)
	}
	selectAccount(spareID, false)
}
