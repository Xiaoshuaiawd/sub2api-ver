package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type cacheFirstLatencyCall struct {
	accountID int64
	owner     string
	slow      bool
}

type cacheFirstTimeoutCall struct {
	accountID int64
	owner     string
	cooldown  time.Duration
}

// cacheFirstGuardTestCache is a guard store whose cooldown, slow-output marks
// and failures can be set per test.
type cacheFirstGuardTestCache struct {
	schedulerGuardSlotTestCache
	slow         []int64
	availableErr error
	admitErr     error
	placementErr error
	latency      []cacheFirstLatencyCall
	timeouts     []cacheFirstTimeoutCall
}

func (c *cacheFirstGuardTestCache) OpenAISchedulerGuardAccountAvailable(ctx context.Context, id int64, owner string) (bool, error) {
	if c.availableErr != nil {
		return false, c.availableErr
	}
	return c.schedulerGuard429TestCache.OpenAISchedulerGuardAccountAvailable(ctx, id, owner)
}

func (c *cacheFirstGuardTestCache) AdmitOpenAISchedulerGuardAccount(_ context.Context, id int64, _ string) (bool, bool, error) {
	if c.admitErr != nil {
		return false, false, c.admitErr
	}
	return !slices.Contains(c.cooling, id), false, nil
}

func (c *cacheFirstGuardTestCache) OpenAISchedulerGuardNewSessionAccounts(context.Context) ([]int64, []int64, error) {
	c.poolReads++
	if c.placementErr != nil {
		return nil, nil, c.placementErr
	}
	return append(slices.Clone(c.cooling), c.slow...), nil, nil
}

func (c *cacheFirstGuardTestCache) ObserveOpenAISchedulerGuardTimeout(_ context.Context, id int64, owner string, cooldown time.Duration) error {
	c.timeouts = append(c.timeouts, cacheFirstTimeoutCall{accountID: id, owner: owner, cooldown: cooldown})
	return nil
}

func (c *cacheFirstGuardTestCache) ObserveOpenAISchedulerGuardLatency(_ context.Context, id int64, owner string, slow bool) error {
	c.latency = append(c.latency, cacheFirstLatencyCall{accountID: id, owner: owner, slow: slow})
	return nil
}

func newCacheFirstTestService(cache *cacheFirstGuardTestCache, accounts []Account, cacheFirst bool) *OpenAIGatewayService {
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = cacheFirst
	cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs = 15000
	cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate = 0.5
	return &OpenAIGatewayService{
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cfg: cfg,
		pluginManager: manager, concurrencyService: NewConcurrencyService(cache),
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
		openaiAccountStats: newOpenAIAccountRuntimeStats(),
	}
}

func cacheFirstTestAccounts(groupID int64, ids ...int64) []Account {
	accounts := make([]Account, 0, len(ids))
	for _, id := range ids {
		accounts = append(accounts, Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
			Schedulable: true, Concurrency: 4, GroupIDs: []int64{groupID}})
	}
	return accounts
}

// WebSocket, Chat Completions and Messages carry no write-back state. A slow
// output there must still only mark the account for new-session placement.
func TestOpenAICacheFirstSlowOutputOnlyMarksPlacementOnEveryScope(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	for _, scope := range []struct {
		name string
		ctx  context.Context
	}{
		{"no write-back state", context.Background()},
		{"responses write-back", context.WithValue(context.Background(), openAISchedulerStickyWritebackKey{}, &openAISchedulerStickyWriteback{apiKeyID: 1})},
	} {
		t.Run(scope.name, func(t *testing.T) {
			cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
			svc := newCacheFirstTestService(cache, nil, true)
			// The request owner is what lets the store tie an output to its recovery
			// probe, so it has to reach the store.
			ctx := svc.WithOpenAISchedulerGuardOwner(scope.ctx)
			owner := openAISchedulerGuardOwner(ctx)
			require.NotEmpty(t, owner)
			svc.ObserveOpenAISchedulerGuardOutput(ctx, account, 25*time.Second)
			svc.ObserveOpenAISchedulerGuardOutput(ctx, account, time.Second)
			require.Equal(t, []cacheFirstLatencyCall{{accountID: 7, owner: owner, slow: true}, {accountID: 7, owner: owner}}, cache.latency)
			require.Zero(t, cache.cooldown, "latency must never raise the hard cooldown that evicts warm sessions")
		})
	}

	t.Run("legacy mode keeps the account-wide cooldown", func(t *testing.T) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
		svc := newCacheFirstTestService(cache, nil, false)
		svc.ObserveOpenAISchedulerGuardOutput(context.Background(), account, 25*time.Second)
		require.Empty(t, cache.latency)
		require.Equal(t, 10*time.Minute, cache.cooldown)
	})
}

// The guard stores are advisory for warm sessions. A Redis timeout must not
// send a session to another account and throw its prompt cache away.
func TestOpenAICacheFirstKeepsWarmSessionWhenGuardStateIsUnreadable(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	ctx := context.Background()
	failure := errors.New("redis: i/o timeout")
	for _, tc := range []struct {
		name                 string
		cacheFirst           bool
		wantStickyReason     string
		wantVeto             bool
		wantVetoReasonPrefix string
	}{
		{"cache-first", true, "", false, ""},
		{"legacy", false, "cooldown_read_error", true, "scheduler_guard_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}},
				availableErr: failure, admitErr: failure}
			svc := newCacheFirstTestService(cache, nil, tc.cacheFirst)
			require.Equal(t, tc.wantStickyReason, svc.guardedStickyAccountUnavailableReason(ctx, account.ID))
			vetoed, reason := svc.openAISchedulerGuardVeto(ctx, account)
			require.Equal(t, tc.wantVeto, vetoed)
			require.Equal(t, tc.wantVetoReasonPrefix, reason)
		})
	}

	t.Run("a cooling account is still refused when the store is readable", func(t *testing.T) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
		cache.cooling = []int64{account.ID}
		svc := newCacheFirstTestService(cache, nil, true)
		require.Equal(t, "cooling_or_probe_busy", svc.guardedStickyAccountUnavailableReason(ctx, account.ID))
		vetoed, _ := svc.openAISchedulerGuardVeto(ctx, account)
		require.True(t, vetoed)
	})
}

func TestOpenAICacheFirstTransientFailuresKeepPrimaryBinding(t *testing.T) {
	oauth := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	failures := map[string]*UpstreamFailoverError{
		"bad gateway":     {StatusCode: http.StatusBadGateway},
		"transport error": {StatusCode: http.StatusBadGateway, ResponseBody: openAITransportFailoverBody},
		"server error":    {StatusCode: http.StatusInternalServerError},
		"gateway timeout": {StatusCode: http.StatusGatewayTimeout},
		"request timeout": {StatusCode: http.StatusRequestTimeout},
		"edge error":      {StatusCode: 520},
	}
	persistent := map[string]*UpstreamFailoverError{
		"unauthorized":    {StatusCode: http.StatusUnauthorized},
		"payment":         {StatusCode: http.StatusPaymentRequired},
		"forbidden":       {StatusCode: http.StatusForbidden},
		"credential auth": {StatusCode: http.StatusBadGateway, Stage: GatewayFailureStageAccountAuth, Scope: GatewayFailureScopeAccount},
		// These repeat on every turn for this account, so staying bound would only
		// fail first on the warm account each time.
		"unknown model":      {StatusCode: http.StatusBadRequest, ResponseBody: []byte(`{"error":{"code":"model_not_found"}}`)},
		"not found":          {StatusCode: http.StatusNotFound},
		"method not allowed": {StatusCode: http.StatusMethodNotAllowed},
		"body too large":     {StatusCode: http.StatusRequestEntityTooLarge},
		"no status":          {},
	}

	cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
	cacheFirst := newCacheFirstTestService(cache, nil, true)
	legacy := newCacheFirstTestService(cache, nil, false)
	for name, failure := range failures {
		require.True(t, failure.ShouldReportAccountScheduleFailure(), name)
		require.False(t, cacheFirst.ShouldReplaceOpenAISchedulerStickyAccount(oauth, failure), name)
		require.True(t, legacy.ShouldReplaceOpenAISchedulerStickyAccount(oauth, failure), "%s: legacy mode rebinds", name)
	}
	for name, failure := range persistent {
		require.True(t, cacheFirst.ShouldReplaceOpenAISchedulerStickyAccount(oauth, failure), name)
		require.True(t, legacy.ShouldReplaceOpenAISchedulerStickyAccount(oauth, failure), name)
	}
}

// A warm session is never moved by latency: neither by the shared slow mark nor
// by this node's own TTFT average, on any scope. A new session avoids the slow
// account.
func TestOpenAICacheFirstWarmSessionIgnoresLatencyOnEveryScope(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	const slowID, otherID int64 = 21201, 21202
	groupID := int64(10201)
	const warmSession = "warm-session"
	newService := func(cacheFirst bool) (*OpenAIGatewayService, *cacheFirstGuardTestCache) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}, slow: []int64{slowID}}
		svc := newCacheFirstTestService(cache, cacheFirstTestAccounts(groupID, slowID, otherID), cacheFirst)
		svc.cache = &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + warmSession: slowID}}
		slowTTFT := 24000
		svc.openaiAccountStats.report(slowID, true, &slowTTFT)
		return svc, cache
	}
	selectAccount := func(svc *OpenAIGatewayService, session string) (int64, bool) {
		t.Helper()
		selection, decision, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", session, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		return selection.Account.ID, decision.StickySessionHit
	}

	svc, _ := newService(true)
	for range 3 {
		id, sticky := selectAccount(svc, warmSession)
		require.Equal(t, slowID, id)
		require.True(t, sticky)
	}
	for _, session := range []string{"new-a", "new-b", "new-c", "new-d"} {
		id, _ := selectAccount(svc, session)
		require.Equal(t, otherID, id, "a new session should avoid the account marked slow")
	}

	// Legacy mode lets the node's TTFT average abandon the warm binding on this
	// scope; the pool then places the session again, possibly on the same account.
	legacy, _ := newService(false)
	_, sticky := selectAccount(legacy, warmSession)
	require.False(t, sticky, "legacy mode drops the sticky hit because of the node's TTFT average")
}

// Slow marks steer placement; they must not turn a uniformly slow pool into an
// unavailable one. Hard cooldowns still can.
func TestOpenAICacheFirstSlowMarksDoNotMakeThePoolUnavailable(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	groupID := int64(10202)
	cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}, slow: []int64{1, 2}}
	svc := newCacheFirstTestService(cache, cacheFirstTestAccounts(groupID, 1, 2), true)
	selectNew := func() (*AccountSelectionResult, error) {
		selection, _, err := svc.selectAccountWithSchedulerOnce(context.Background(), &groupID, "", "brand-new", "gpt-5.1", nil,
			OpenAIUpstreamTransportAny, "", "", false, PlatformOpenAI, false, false)
		return selection, err
	}

	selection, err := selectNew()
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.NotNil(t, selection.Account)
	selection.ReleaseFunc()

	cache.cooling = []int64{1, 2}
	_, err = selectNew()
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
}

func TestOpenAICacheFirstWarmWaitNeedsSharedBudget(t *testing.T) {
	cache := &affinityCancellationCache{alwaysFull: true}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
	svc := &OpenAIGatewayService{cfg: cfg, concurrencyService: NewConcurrencyService(cache), pluginManager: manager}
	require.True(t, svc.preserveOpenAICacheAffinity(), "cache-first applies to every scope")

	start := time.Now()
	result, err := svc.tryAcquireOpenAIWarmAccountSlot(context.Background(), 7, 1)
	require.NoError(t, err)
	require.False(t, result.Acquired)
	require.Less(t, time.Since(start), 500*time.Millisecond, "a scope without the Responses budget spills over immediately")

	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = false
	require.False(t, svc.preserveOpenAICacheAffinity())
	manager.schedulerGuardID.Store(0)
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
	require.False(t, svc.preserveOpenAICacheAffinity(), "the guard plugin must be enabled")
}

// A first-output timeout is a failure, not an answer. It must not settle a
// recovery probe, so it goes through its own observer: in cache-first mode the
// account is only marked for new placements (a failed probe is re-armed in Redis),
// and legacy mode keeps the account-wide cooldown.
func TestOpenAICacheFirstFirstOutputTimeoutIsNotAnAnswer(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	timedOutAfter := func(d time.Duration) time.Time { return time.Now().Add(-d) }

	t.Run("cache-first", func(t *testing.T) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
		svc := newCacheFirstTestService(cache, nil, true)
		// A recovery probe is recognized by its owner: without it a failed probe
		// would never be re-armed.
		ctx := svc.WithOpenAISchedulerGuardOwner(context.Background())
		owner := openAISchedulerGuardOwner(ctx)
		require.NotEmpty(t, owner)
		failure := svc.newOpenAIFirstOutputTimeoutError(ctx, nil, account, nil, "", timedOutAfter(31*time.Second), "gpt-5.4", "", 30*time.Second, "semantic_output", nil)
		require.Equal(t, []cacheFirstTimeoutCall{{accountID: 7, owner: owner, cooldown: openAISchedulerGuardCooldown}}, cache.timeouts)
		require.Empty(t, cache.latency, "a timeout is not an output and must not settle a probe")
		require.Zero(t, cache.cooldown, "an ordinary timeout does not cool the account for warm sessions")
		require.False(t, svc.ShouldReplaceOpenAISchedulerStickyAccount(account, failure), "the failed turn borrows another account")
	})

	t.Run("under the guard threshold nothing is recorded", func(t *testing.T) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
		svc := newCacheFirstTestService(cache, nil, true)
		svc.newOpenAIFirstOutputTimeoutError(context.Background(), nil, account, nil, "", timedOutAfter(5*time.Second), "gpt-5.4", "", 5*time.Second, "semantic_output", nil)
		require.Empty(t, cache.timeouts)
		require.Zero(t, cache.cooldown)
	})

	t.Run("legacy", func(t *testing.T) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
		svc := newCacheFirstTestService(cache, nil, false)
		svc.newOpenAIFirstOutputTimeoutError(context.Background(), nil, account, nil, "", timedOutAfter(31*time.Second), "gpt-5.4", "", 30*time.Second, "semantic_output", nil)
		require.Empty(t, cache.timeouts)
		require.Equal(t, 10*time.Minute, cache.cooldown)
	})
}

func cacheFirstCompactAccounts(groupID int64) []Account {
	accounts := cacheFirstTestAccounts(groupID, 1, 2)
	accounts[0].Extra = map[string]any{"openai_compact_mode": OpenAICompactModeForceOn}
	accounts[1].Extra = map[string]any{"openai_compact_mode": OpenAICompactModeForceOff}
	return accounts
}

// ErrNoAvailableCompactAccounts is a separate sentinel from ErrNoAvailableAccounts.
// When the only compact-capable account carries a slow mark, the compact request
// must still be served from it.
func TestOpenAICacheFirstSlowMarkedCompactAccountStillServesCompactSessions(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	groupID := int64(10203)
	selectCompact := func(svc *OpenAIGatewayService) (*AccountSelectionResult, error) {
		selection, _, err := svc.selectAccountWithSchedulerOnce(context.Background(), &groupID, "", "brand-new-compact", "gpt-5.1", nil,
			OpenAIUpstreamTransportAny, "", "", true, PlatformOpenAI, false, false)
		return selection, err
	}

	cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
	svc := newCacheFirstTestService(cache, cacheFirstCompactAccounts(groupID), true)
	selection, err := selectCompact(svc)
	require.NoError(t, err)
	require.EqualValues(t, 1, selection.Account.ID, "only account 1 supports compact")
	selection.ReleaseFunc()

	cache.slow = []int64{1}
	selection, err = selectCompact(svc)
	require.NoError(t, err, "a slow mark must not leave a compact session without an account")
	require.EqualValues(t, 1, selection.Account.ID)
	selection.ReleaseFunc()

	cache.cooling = []int64{1}
	_, err = selectCompact(svc)
	require.Error(t, err, "a hard cooldown still removes the only compact account")
}

// An unreadable cooldown store fails the placement once. Retrying without slow
// marks would hit the same store and add a second timeout to every request.
func TestOpenAICacheFirstDoesNotRetryAnUnreadableGuardStore(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	groupID := int64(10204)
	cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}},
		placementErr: errors.New("redis: i/o timeout")}
	svc := newCacheFirstTestService(cache, cacheFirstTestAccounts(groupID, 1, 2), true)

	_, _, err := svc.selectAccountWithSchedulerOnce(context.Background(), &groupID, "", "brand-new", "gpt-5.1", nil,
		OpenAIUpstreamTransportAny, "", "", false, PlatformOpenAI, false, false)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorIs(t, err, errOpenAISchedulerGuardUnavailable)
	require.Equal(t, 1, cache.poolReads, "the guard store was read once, not once per pass")
}

// A retry after 429 or overload only goes to healthy idle accounts. Relaxing the
// slow marks there would hand it to an account the guard has reason to avoid.
func TestOpenAICacheFirstIdleFailoverKeepsSlowMarkedAccountsOut(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	groupID := int64(10205)
	cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}, slow: []int64{1, 2}}
	svc := newCacheFirstTestService(cache, cacheFirstTestAccounts(groupID, 1, 2), true)
	scheduler := svc.getOrCreateOpenAIAccountScheduler().(*defaultOpenAIAccountScheduler)
	req := OpenAIAccountScheduleRequest{GroupID: &groupID, Platform: PlatformOpenAI, RequestedModel: "gpt-5.1"}

	selection, _, _, _, err := scheduler.selectByLoadBalance(context.Background(), req)
	require.NoError(t, err, "an ordinary placement falls back to slow-marked accounts")
	selection.ReleaseFunc()

	cache.poolReads = 0
	req.idleFailover = true
	_, _, _, _, err = scheduler.selectByLoadBalance(context.Background(), req)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.Equal(t, 1, cache.poolReads, "idle failover must not run a second pass that ignores the marks")
}

// A new session that has just been assigned to an account publishes a
// short-lived provisional binding before its slot is acquired, so a concurrent
// request of the same session routes to the same account instead of a cold
// one. Requests that only preserve an existing binding don't publish, and a
// failed request leaves nothing permanent behind (the 30 s TTL expires).
func TestOpenAICacheFirstProvisionalBindPublishesNewSessionPlaceholder(t *testing.T) {
	const sessionHash = "warm-new-session"
	groupID := int64(10301)
	sticky := &schedulerTestGatewayCache{sessionBindings: map[string]int64{}}
	compare := &guardedStickyTestCache{schedulerTestGatewayCache: *sticky}
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.PreserveCacheAffinity = true
	svc := &OpenAIGatewayService{cfg: cfg, cache: compare, pluginManager: manager,
		accountRepo: schedulerTestOpenAIAccountRepo{accounts: cacheFirstTestAccounts(groupID, 1, 2)}}
	ctx := svc.WithOpenAISchedulerStickyWriteback(context.Background(), sessionHash, 1)
	require.NotNil(t, openAISchedulerStickyWritebackFromContext(ctx), "WithOpenAISchedulerStickyWriteback requires the GatewayStickySessionCompareCache capability which guardedStickyTestCache implements")

	// PreserveStickyBinding selections (warm spillover) must not publish.
	svc.ProvisionalBindOpenAISchedulerStickyAccount(ctx, &groupID, sessionHash,
		&AccountSelectionResult{Account: &Account{ID: 2, Platform: PlatformOpenAI}, preserveStickyBinding: true})
	require.Empty(t, sticky.sessionBindings)

	// A new-session selection publishes the placeholder for 30 seconds.
	svc.ProvisionalBindOpenAISchedulerStickyAccount(ctx, &groupID, sessionHash,
		&AccountSelectionResult{Account: &Account{ID: 2, Platform: PlatformOpenAI}})
	require.EqualValues(t, 2, sticky.sessionBindings[svc.openAISessionCacheKey(sessionHash)])

	// A request without the write-back state (WebSocket, Chat Completions, ...)
	// never publishes.
	svc.ProvisionalBindOpenAISchedulerStickyAccount(context.Background(), &groupID, sessionHash,
		&AccountSelectionResult{Account: &Account{ID: 2, Platform: PlatformOpenAI}})
	require.Len(t, sticky.sessionBindings, 1)
}

// The provisional binding uses the sticky-session compare cache; when that
// capability is missing, the call is a no-op rather than a panic.
func TestOpenAICacheFirstProvisionalBindWithoutCompareCache(t *testing.T) {
	manager := &PluginManager{}
	manager.schedulerGuardID.Store(1)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, pluginManager: manager}
	ctx := svc.WithOpenAISchedulerStickyWriteback(context.Background(), "s", 1)
	if openAISchedulerStickyWritebackFromContext(ctx) == nil {
		t.Skip("write-back needs a compare-capable cache")
	}
	svc.ProvisionalBindOpenAISchedulerStickyAccount(ctx, nil, "s",
		&AccountSelectionResult{Account: &Account{ID: 1, Platform: PlatformOpenAI}})
}

// The timeout observer only acts on guarded OpenAI accounts and live requests.
func TestOpenAICacheFirstFirstOutputTimeoutObserverSkipsOtherRequests(t *testing.T) {
	const elapsed = 31 * time.Second
	newService := func() (*OpenAIGatewayService, *cacheFirstGuardTestCache) {
		cache := &cacheFirstGuardTestCache{schedulerGuardSlotTestCache: schedulerGuardSlotTestCache{active: map[int64]int{}}}
		return newCacheFirstTestService(cache, nil, true), cache
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	svc, cache := newService()
	svc.ObserveOpenAISchedulerGuardFirstOutputTimeout(context.Background(), nil, elapsed)
	svc.ObserveOpenAISchedulerGuardFirstOutputTimeout(context.Background(), &Account{ID: 8, Platform: PlatformGrok}, elapsed)
	svc.ObserveOpenAISchedulerGuardFirstOutputTimeout(canceled, &Account{ID: 7, Platform: PlatformOpenAI}, elapsed)
	require.Empty(t, cache.timeouts)
	require.Empty(t, cache.latency)
	require.Zero(t, cache.cooldown)

	svc.ObserveOpenAISchedulerGuardFirstOutputTimeout(context.Background(), &Account{ID: 7, Platform: PlatformOpenAI}, elapsed)
	require.Len(t, cache.timeouts, 1, "a live request on a guarded OpenAI account is recorded")
}

// Only an empty pool is worth a second pass without the slow marks. Any other
// failure would just repeat, and an unreadable guard store must not be read twice.
func TestOpenAISelectionMayIgnoreSlowMarks(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"no accounts", ErrNoAvailableAccounts, true},
		{"wrapped no accounts", fmt.Errorf("select: %w", ErrNoAvailableAccounts), true},
		{"no accounts for a model", noAvailableOpenAISelectionError("gpt-5.1", false, "pool=2"), true},
		{"no compact accounts", ErrNoAvailableCompactAccounts, true},
		{"compact blocked", noAvailableOpenAISelectionError("gpt-5.1", true, ""), true},
		{"guard store unreadable", errOpenAISchedulerGuardUnavailable, false},
		{"wrapped guard store unreadable", fmt.Errorf("select: %w", errOpenAISchedulerGuardUnavailable), false},
		{"request canceled", context.Canceled, false},
		{"unrelated failure", errors.New("database unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, openAISelectionMayIgnoreSlowMarks(tc.err))
		})
	}
}
