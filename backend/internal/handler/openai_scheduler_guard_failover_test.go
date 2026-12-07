//go:build unit

package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type schedulerGuardFailoverCache struct {
	service.ConcurrencyCache
	beforeSelection func()
	observeCooldown func(int64, time.Duration)
	denyAdmission   bool
	cooling         []int64
	recovering      []int64
	busyProbes      []int64
	activeSlots     map[int64]int
	slotRaceAccount int64
}

func (cache schedulerGuardFailoverCache) OpenAISchedulerGuardAccounts(context.Context) ([]int64, []int64, error) {
	if cache.beforeSelection != nil {
		cache.beforeSelection()
	}
	return cache.cooling, cache.recovering, nil
}

func (cache schedulerGuardFailoverCache) AdmitOpenAISchedulerGuardAccount(_ context.Context, id int64, _ string) (bool, bool, error) {
	return !cache.denyAdmission && !slices.Contains(cache.busyProbes, id), false, nil
}

func (cache schedulerGuardFailoverCache) OpenAISchedulerGuardBusyProbes(context.Context, []int64, string) ([]int64, error) {
	return cache.busyProbes, nil
}

func (cache schedulerGuardFailoverCache) OpenAISchedulerGuardAccountAvailable(_ context.Context, id int64, _ string) (bool, error) {
	return !slices.Contains(cache.cooling, id) && !slices.Contains(cache.busyProbes, id), nil
}

func (cache schedulerGuardFailoverCache) ObserveOpenAISchedulerGuardOutput(_ context.Context, id int64, _ string, cooldown time.Duration) error {
	if cache.observeCooldown != nil {
		cache.observeCooldown(id, cooldown)
	}
	return nil
}

func (schedulerGuardFailoverCache) ReleaseOpenAISchedulerGuardProbe(context.Context, int64, string) error {
	return nil
}

func (cache schedulerGuardFailoverCache) AcquireAccountSlot(_ context.Context, id int64, limit int, _ string) (bool, error) {
	if id == cache.slotRaceAccount {
		// Another request acquired the account after the load snapshot.
		return 1 < limit, nil
	}
	return cache.activeSlots[id] < limit, nil
}

func (schedulerGuardFailoverCache) ReleaseAccountSlot(context.Context, int64, string) error {
	return nil
}

func (cache schedulerGuardFailoverCache) GetAccountsLoadBatch(_ context.Context, accounts []service.AccountWithConcurrency) (map[int64]*service.AccountLoadInfo, error) {
	if cache.activeSlots == nil {
		return nil, nil
	}
	loads := make(map[int64]*service.AccountLoadInfo, len(accounts))
	for _, account := range accounts {
		loads[account.ID] = &service.AccountLoadInfo{AccountID: account.ID, CurrentConcurrency: cache.activeSlots[account.ID]}
	}
	return loads, nil
}

type schedulerGuardFailoverPluginRepo struct {
	service.PluginRepository
	plugin *service.PluginInstallation
}

func (r *schedulerGuardFailoverPluginRepo) GetByKey(context.Context, string) (*service.PluginInstallation, error) {
	return nil, sql.ErrNoRows
}

func (r *schedulerGuardFailoverPluginRepo) GetByID(context.Context, int64) (*service.PluginInstallation, error) {
	plugin := *r.plugin
	return &plugin, nil
}

func (r *schedulerGuardFailoverPluginRepo) Install(_ context.Context, p *service.PluginInstallation, bindings []service.PluginBinding) (*service.PluginInstallation, error) {
	p.ID = 1
	p.Bindings = bindings
	r.plugin = p
	return p, nil
}

func (r *schedulerGuardFailoverPluginRepo) UpdateBindingsAndState(_ context.Context, _ int64, bindings []service.PluginBinding, state, _ string, _ *time.Time, _, _ string) error {
	r.plugin.Bindings = bindings
	r.plugin.State = state
	return nil
}

func enableSchedulerGuardForFailoverTest(t *testing.T, handler *OpenAIGatewayHandler) {
	t.Helper()
	const index = "ui/index.html"
	const html = "<p>OpenAI scheduling guard</p>"
	digest := sha256.Sum256([]byte(html))
	manifest, err := json.Marshal(service.PluginManifest{
		SchemaVersion: 1, ID: "test.openai-scheduler-guard", Name: "OpenAI scheduling guard", Version: "0.1.0",
		Requires: service.PluginRequirements{
			Sub2API: ">=0.1.0", PluginProtocol: pluginv1.ProtocolVersion,
			TransportAPI: pluginv1.TransportAPIVersion, UIBridge: pluginv1.UIBridgeVersion,
		},
		Capabilities: []service.PluginCapability{{
			ID: service.PluginCapabilityOpenAISchedulerGuard, Platform: service.PlatformOpenAI, AccountType: "all",
		}},
		Runtimes: map[string]service.PluginRuntime{},
		UI:       service.PluginUIManifest{Entrypoint: index},
		Files:    map[string]string{index: hex.EncodeToString(digest[:])},
	})
	require.NoError(t, err)
	var artifact bytes.Buffer
	archive := zip.NewWriter(&artifact)
	for path, data := range map[string][]byte{"manifest.json": manifest, index: []byte(html)} {
		file, err := archive.Create(path)
		require.NoError(t, err)
		_, err = file.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, archive.Close())

	cfg := &config.Config{Plugins: config.PluginConfig{
		DataDir: t.TempDir(), AllowUnsigned: true, MaxUploadBytes: 64 << 10, MaxUncompressedBytes: 64 << 10,
	}}
	manager := service.NewPluginManager(&schedulerGuardFailoverPluginRepo{}, nil, cfg, service.PluginHostInfo{Version: "0.2.27"}, nil)
	plugin, err := manager.Install(context.Background(), &artifact, nil)
	require.NoError(t, err)
	_, err = manager.Enable(context.Background(), plugin.ID, true, 100)
	require.NoError(t, err)
	handler.gatewayService.SetPluginManager(manager)
	require.True(t, handler.gatewayService.OpenAISchedulerGuardEnabled())
}

func TestOpenAISchedulerGuardRetriesOverloadAnd429OnHealthyIdleAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name     string
		failure  *http.Response
		cooldown time.Duration
		slotRace bool
		want     int64
	}{
		{"HTTP", capacityShedHTTPOverloadResponse("10"), 30 * time.Second, false, 5},
		{"SSE", capacityShedSSEOverloadResponse("90"), 90 * time.Second, false, 5},
		{"429", schedulerGuardTemporaryHTTPError(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`), 5 * time.Second, false, 5},
		{"slot race", capacityShedHTTPOverloadResponse("10"), 30 * time.Second, true, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := newAstraProCapturedUpstream(tc.failure, astra200(), astra200())
			sticky := &schedulerGuardStickyTestCache{stickyWritebackCache: stickyWritebackCache{accountID: 1}}
			cache := &schedulerGuardFailoverCache{activeSlots: map[int64]int{3: 1}}
			if tc.slotRace {
				cache.slotRaceAccount = 5
			}
			cache.observeCooldown = func(id int64, cooldown time.Duration) {
				require.Equal(t, int64(1), id)
				if tc.name == "429" {
					require.Positive(t, cooldown)
				} else {
					require.Equal(t, tc.cooldown, cooldown)
				}
				cache.cooling = append(cache.cooling, id)
			}
			candidate := func(id int64, priority int) service.Account {
				return service.Account{ID: id, Priority: priority, Concurrency: 8, Type: service.AccountTypeOAuth,
					Platform: service.PlatformOpenAI, Status: service.StatusActive, Schedulable: true,
					Credentials: map[string]any{"access_token": "test-token"}}
			}
			busy, failing, preferred, lowerPriority := candidate(3, -100), candidate(4, -50), candidate(5, -20), candidate(6, 90)
			handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cache, sticky, busy, failing, preferred, lowerPriority)
			enableSchedulerGuardForFailoverTest(t, handler)
			handler.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 10
			fast, slow := 100, 850
			for range 5 {
				handler.gatewayService.ReportOpenAIAccountScheduleResult(&preferred, "gpt-5.4", true, &fast)
				handler.gatewayService.ReportOpenAIAccountScheduleResult(&lowerPriority, "gpt-5.4", true, &slow)
				handler.gatewayService.ReportOpenAIAccountScheduleResult(&failing, "gpt-5.4", false, nil)
				handler.gatewayService.ReportOpenAIAccountScheduleResult(&busy, "gpt-5.4", true, &fast)
			}
			const body = `{"model":"gpt-5.4","input":"hello","store":false,"prompt_cache_key":"warm-cache"}`
			for range 2 {
				c, rec := newAstraProFailoverContext(t, body)
				sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(body))
				handler.Responses(c)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, int64(1), sticky.accountID)
				cache.cooling = nil
			}
			_, ids, bodies := upstream.snapshot()
			require.Equal(t, []int64{1, tc.want, 1}, ids)
			require.NotEmpty(t, gjson.GetBytes(bodies[0], "prompt_cache_key").String())
			require.JSONEq(t, string(bodies[0]), string(bodies[2]))
		})
	}
}

func TestOpenAISchedulerGuardReturnsUpstreamFailureWhenNoIdleAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(capacityShedHTTPOverloadResponse("10"), astra200())
	sticky := &schedulerGuardStickyTestCache{stickyWritebackCache: stickyWritebackCache{accountID: 1}}
	cache := &schedulerGuardFailoverCache{activeSlots: map[int64]int{2: 1}}
	handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cache, sticky)
	enableSchedulerGuardForFailoverTest(t, handler)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(astraProRequestBody))

	handler.Responses(c)

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "Our servers are currently overloaded. Please try again later.", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
	_, ids, _ := upstream.snapshot()
	require.Equal(t, []int64{1}, ids)
	require.EqualValues(t, 1, sticky.accountID)
}

func TestOpenAISchedulerGuardSchedulesExpiredAccountWithHealthyCandidates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(astra200())
	cache := schedulerGuardFailoverCache{recovering: []int64{1}}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream, cache)
	enableSchedulerGuardForFailoverTest(t, handler)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	handler.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestOpenAISchedulerGuardAdmissionRejectionsDoNotReportProfitControl(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream()
	var accounts []service.Account
	for id := int64(3); id <= maxProfitVetoAttempts; id++ {
		accounts = append(accounts, service.Account{
			ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Priority: int(id),
			Credentials: map[string]any{"access_token": "test-token"},
		})
	}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream, schedulerGuardFailoverCache{denyAdmission: true}, accounts...)
	enableSchedulerGuardForFailoverTest(t, handler)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	handler.Responses(c)

	_, selected, _ := upstream.snapshot()
	require.Empty(t, selected)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "No available accounts", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
}

func TestOpenAISchedulerGuardSkipsBusyProbesBeforeSelectingAnotherAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(astra200())
	var busyProbes []int64
	var accounts []service.Account
	for id := int64(1); id <= maxProfitVetoAttempts; id++ {
		busyProbes = append(busyProbes, id)
	}
	const availableID int64 = maxProfitVetoAttempts + 1
	for id := int64(3); id <= availableID; id++ {
		accounts = append(accounts, service.Account{
			ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Priority: int(id),
			Credentials: map[string]any{"access_token": "test-token"},
		})
	}
	cache := schedulerGuardFailoverCache{recovering: busyProbes, busyProbes: busyProbes}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream, cache, accounts...)
	enableSchedulerGuardForFailoverTest(t, handler)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	handler.Responses(c)

	_, selected, _ := upstream.snapshot()
	require.Equal(t, []int64{availableID}, selected)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestOpenAISchedulerGuardSkipsOAuth429AccountOnNextRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	limited := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": {"12"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded"}}`)),
	}
	upstream := newAstraProCapturedUpstream(limited, astra200(), astra200())
	cache := &schedulerGuardFailoverCache{}
	cache.observeCooldown = func(id int64, cooldown time.Duration) {
		require.Equal(t, 12*time.Second, cooldown)
		cache.cooling = append(cache.cooling, id)
		cache.activeSlots = make(map[int64]int)
	}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream, cache)
	enableSchedulerGuardForFailoverTest(t, handler)

	for range 2 {
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		handler.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code)
	}
	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2, 2}, accountIDs)
}

type schedulerGuardStickyTestCache struct {
	stickyWritebackCache
	key string
}

func TestOpenAISchedulerGuardReusesSuccessfulTemporaryAccountAcrossGateways(t *testing.T) {
	gin.SetMode(gin.TestMode)
	backup := service.Account{ID: 3, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 2,
		Credentials: map[string]any{"access_token": "temporary-token"}}
	upstream := newAstraProCapturedUpstream(astra200(), astra200(), astra200(), astra200(), astra200(), astra200(), astra200(),
		schedulerGuardTemporaryHTTPError(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`), astra200())
	server := miniredis.RunT(t)
	blueRedis := redis.NewClient(&redis.Options{Addr: server.Addr()})
	greenRedis := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = blueRedis.Close(); _ = greenRedis.Close() })
	blueSticky := repository.NewGatewayCache(blueRedis)
	greenSticky := repository.NewGatewayCache(greenRedis)
	const groupID int64 = 3132 // newAstraProFailoverContext's OpenAI group.
	const sessionID = "keep-warm-while-cooling"
	key := "openai:" + service.DeriveSessionHashFromSeed(sessionID)
	require.NoError(t, blueSticky.SetSessionAccountID(context.Background(), groupID, key, 1, time.Hour))
	pool := &schedulerGuardFailoverCache{activeSlots: make(map[int64]int)}
	blue := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, blueSticky, backup)
	green := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, greenSticky, backup)
	enableSchedulerGuardForFailoverTest(t, blue)
	enableSchedulerGuardForFailoverTest(t, green)

	for _, step := range []struct {
		gateway  *OpenAIGatewayHandler
		cooling  []int64
		busy     map[int64]int
		attempts []int64
	}{
		{blue, []int64{1}, map[int64]int{2: 3}, []int64{3}}, // Find a fallback and bind it after success.
		{green, []int64{1}, nil, []int64{3}},                // Reuse it across instances even with 2 available.
		{blue, []int64{1}, map[int64]int{3: 1}, []int64{2}}, // A full temporary account does not block other work.
		{green, []int64{1}, nil, []int64{3}},                // Keep the temporary binding after the slot race.
		{blue, []int64{1, 3}, nil, []int64{2}},              // Replace a temporary account in cooldown.
		{green, []int64{1}, nil, []int64{2}},                // Keep the replacement while 1 is still cooling.
		{blue, nil, nil, []int64{1}},                        // Recover the original account when eligible.
		{green, nil, map[int64]int{2: 1}, []int64{1, 3}},    // A fresh 429 must prefer an idle account over busy 2.
	} {
		pool.cooling, pool.activeSlots = step.cooling, step.busy
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		c.Request.Header.Set("session_id", sessionID)
		_, before, _ := upstream.snapshot()
		step.gateway.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		_, after, _ := upstream.snapshot()
		require.Equal(t, step.attempts, after[len(before):])
		account, err := greenSticky.GetSessionAccountID(context.Background(), groupID, key)
		require.NoError(t, err)
		require.Equal(t, int64(1), account)
	}
	temporaryKeys := []string{}
	for _, redisKey := range server.Keys() {
		if strings.Contains(redisKey, "openai:temporary:") {
			temporaryKeys = append(temporaryKeys, redisKey)
		}
	}
	require.Len(t, temporaryKeys, 1)
	require.Equal(t, 10*time.Minute, server.TTL(temporaryKeys[0]))
	server.FastForward(10 * time.Minute)
	require.False(t, server.Exists(temporaryKeys[0]))
}

func TestOpenAISchedulerGuardTemporarySuccessPreservesLegacyPrimary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	sticky := repository.NewGatewayCache(client)
	pool := &schedulerGuardFailoverCache{cooling: []int64{1}}
	upstream := newAstraProCapturedUpstream(astra200(), astra200())
	handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, pool, sticky)
	handler.cfg.Gateway.OpenAIWS.SessionHashReadOldFallback = true
	enableSchedulerGuardForFailoverTest(t, handler)
	const groupID int64 = 3132
	const sessionID = "legacy-primary-cooling"
	legacyHash := sha256.Sum256([]byte(sessionID))
	legacyKey := "openai:" + hex.EncodeToString(legacyHash[:])
	primaryKey := "openai:" + service.DeriveSessionHashFromSeed(sessionID)
	require.NoError(t, sticky.SetSessionAccountID(context.Background(), groupID, legacyKey, 1, time.Hour))

	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	c.Request.Header.Set("session_id", sessionID)
	handler.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, err := sticky.GetSessionAccountID(context.Background(), groupID, primaryKey)
	require.ErrorIs(t, err, service.ErrStickySessionNotFound)

	pool.cooling = nil
	c, rec = newAstraProFailoverContext(t, astraProRequestBody)
	c.Request.Header.Set("session_id", sessionID)
	handler.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, accounts, _ := upstream.snapshot()
	require.Equal(t, []int64{2, 1}, accounts)
}

func TestOpenAISchedulerGuardResponsesReturnsToWarmAccountAfterSpillover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	warmAccount := service.Account{
		ID: 3, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 5,
		Credentials: map[string]any{"access_token": "warm-token"},
	}
	upstream := newAstraProCapturedUpstream(astra200(), astra200())
	sticky := &schedulerGuardStickyTestCache{stickyWritebackCache: stickyWritebackCache{accountID: warmAccount.ID}}
	cache := &schedulerGuardFailoverCache{activeSlots: make(map[int64]int)}
	handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cache, sticky, warmAccount)
	enableSchedulerGuardForFailoverTest(t, handler)

	for _, busySlots := range []int{warmAccount.Concurrency, warmAccount.Concurrency - 1} {
		cache.activeSlots[warmAccount.ID] = busySlots
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		c.Request.Header.Set("session_id", "warm-cache-capacity-spillover")
		sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(astraProRequestBody))
		handler.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, warmAccount.ID, sticky.accountID)
	}
	_, accounts, _ := upstream.snapshot()
	require.Len(t, accounts, 2)
	require.NotEqual(t, warmAccount.ID, accounts[0])
	require.Equal(t, warmAccount.ID, accounts[1])
}

func (c *schedulerGuardStickyTestCache) SetSessionAccountID(ctx context.Context, groupID int64, key string, accountID int64, ttl time.Duration) error {
	if key != c.key {
		return nil // Response ownership uses the same cache interface with independent keys.
	}
	return c.stickyWritebackCache.SetSessionAccountID(ctx, groupID, key, accountID, ttl)
}

func TestOpenAISchedulerGuardWritesStickyAccountAfterSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := strings.Replace(astraProRequestBody, `"hello"`, `"`+strings.Repeat("test prompt ", 6000)+`"`, 1)
	require.Greater(t, len(body), 64<<10)
	quotaLimit := schedulerGuardTemporaryHTTPError(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`)
	quotaLimit.Header.Set("x-codex-primary-used-percent", "100")
	quotaLimit.Header.Set("x-codex-primary-reset-after-seconds", "120")
	for _, tc := range []struct {
		name         string
		answers      []*http.Response
		cooling      []int64
		attempts     []int64
		bound        int64
		concurrentID int64
	}{
		{"all accounts fail", []*http.Response{schedulerGuardUpstreamBadGateway(), schedulerGuardUpstreamBadGateway()}, nil, []int64{1, 2}, 1, 0},
		{"temporary 503 preserves an existing binding", []*http.Response{schedulerGuardTemporaryHTTPError(http.StatusServiceUnavailable, `{"error":{"type":"api_error","message":"Upstream service temporarily unavailable"}}`), astra200(), astra200()}, nil, []int64{1, 2, 1}, 1, 0},
		{"transient 429 preserves an existing binding", []*http.Response{schedulerGuardTemporaryHTTPError(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`), astra200(), astra200()}, nil, []int64{1, 2, 1}, 1, 0},
		{"quota 429 moves binding after success", []*http.Response{quotaLimit, astra200(), astra200()}, nil, []int64{1, 2, 2}, 2, 0},
		{"upstream account failure moves binding after success", []*http.Response{schedulerGuardUpstreamBadGateway(), astra200(), astra200()}, nil, []int64{1, 2, 2}, 2, 0},
		{"cooldown uses a temporary fallback and returns to the original", []*http.Response{astra200(), astra200()}, []int64{1}, []int64{2, 1}, 1, 0},
		{"preserves a concurrent change", []*http.Response{schedulerGuardUpstreamBadGateway(), astra200()}, nil, []int64{1, 2}, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sticky := &schedulerGuardStickyTestCache{stickyWritebackCache: stickyWritebackCache{accountID: 1}}
			var bindingsDuringAttempts []int64
			upstream := schedulerGuardObservedUpstream{
				astraProCapturedUpstream: newAstraProCapturedUpstream(tc.answers...),
				beforeAttempt: func(_ *http.Request, accountID int64) {
					bindingsDuringAttempts = append(bindingsDuringAttempts, sticky.accountID)
					if tc.concurrentID != 0 && accountID == 2 {
						sticky.accountID = tc.concurrentID
					}
				},
			}
			cooldown := &schedulerGuardFailoverCache{cooling: tc.cooling, activeSlots: make(map[int64]int)}
			handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cooldown, sticky)
			enableSchedulerGuardForFailoverTest(t, handler)
			c, rec := newAstraProFailoverContext(t, body)
			core, logs := observer.New(zap.InfoLevel)
			c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core)))
			c.Request.Header.Set("session_id", "warm-cache-session")
			sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(body))
			handler.Responses(c)
			traces := logs.FilterMessage("openai.prompt_cache_trace_sticky").All()
			require.NotEmpty(t, traces)
			if len(tc.cooling) > 0 {
				require.NotEmpty(t, logs.FilterMessage("openai.prompt_cache_trace_sticky").FilterField(zap.String("outcome", "cooling_or_probe_busy")).All())
			}
			if tc.concurrentID > 0 {
				require.NotEmpty(t, logs.FilterMessage("openai.prompt_cache_trace_sticky").FilterField(zap.String("outcome", "preserved")).All())
			}
			for _, binding := range bindingsDuringAttempts {
				require.Equal(t, int64(1), binding, "attempts must leave the last served account bound until completion")
			}
			require.Equal(t, tc.bound, sticky.accountID)
			if len(bindingsDuringAttempts) < len(tc.attempts) {
				require.Equal(t, http.StatusOK, rec.Code)
				cooldown.cooling = nil
				c, rec = newAstraProFailoverContext(t, astraProRequestBody)
				c.Request.Header.Set("session_id", "warm-cache-session")
				handler.Responses(c)
				require.Equal(t, http.StatusOK, rec.Code)
			}
			_, accounts, _ := upstream.snapshot()
			require.Equal(t, tc.attempts, accounts)
		})
	}
}

func schedulerGuardTemporarySSEFailure() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(`event: error
data: {"type":"error","error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded"}}

`)),
	}
}

func schedulerGuardUpstreamBadGateway() *http.Response {
	return schedulerGuardTemporaryHTTPError(http.StatusBadGateway, `{"error":{"type":"server_error","message":"Bad gateway"}}`)
}

func schedulerGuardTemporaryHTTPError(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

type schedulerGuardObservedUpstream struct {
	*astraProCapturedUpstream
	beforeAttempt func(*http.Request, int64)
}

func TestOpenAISchedulerGuardKeepsSuccessfulFallbackWithProfitControl(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const originalID, fallbackID int64 = 3, 4
	for _, tc := range []struct {
		name         string
		originalRate float64
		cooling      []int64
		firstFailure *http.Response
		wantBound    int64
		wantNext     int64
	}{
		{"cooldown preserves the original binding", 0.25, []int64{originalID}, nil, originalID, originalID},
		{"upstream account failure moves binding after success", 0.25, nil, schedulerGuardUpstreamBadGateway(), fallbackID, fallbackID},
		{"profit rejection keeps the old binding", 0.75, nil, nil, originalID, fallbackID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := service.Account{
				ID: originalID, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, RateMultiplier: &tc.originalRate,
				Credentials: map[string]any{"access_token": "token-original"},
			}
			fallbackRate := 0.25
			fallback := service.Account{
				ID: fallbackID, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, RateMultiplier: &fallbackRate,
				Credentials: map[string]any{"access_token": "token-fallback"},
			}
			sticky := &schedulerGuardStickyTestCache{stickyWritebackCache: stickyWritebackCache{accountID: originalID}}
			responses := []*http.Response{astra200(), astra200()}
			wantAccounts := []int64{fallbackID, tc.wantNext}
			if tc.firstFailure != nil {
				responses = append([]*http.Response{tc.firstFailure}, responses...)
				wantAccounts = append([]int64{originalID}, wantAccounts...)
			}
			upstream := newAstraProCapturedUpstream(responses...)
			cooldown := &schedulerGuardFailoverCache{cooling: tc.cooling}
			handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cooldown, sticky, original, fallback)
			enableSchedulerGuardForFailoverTest(t, handler)

			group := &service.Group{
				ID: 3132, Platform: service.PlatformOpenAI, Status: service.StatusActive,
				Hydrated: true, RateMultiplier: 1.0, ProfitControlEnabled: true, ProfitMinMargin: 0.5,
			}
			for i := range 2 {
				c, rec := newAstraProFailoverContext(t, astraProRequestBody)
				c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
				c.Request.Header.Set("session_id", "warm-cache-session")
				sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(astraProRequestBody))
				handler.Responses(c)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, tc.wantBound, sticky.accountID)
				if i == 0 {
					cooldown.cooling = nil
				}
			}
			_, selected, _ := upstream.snapshot()
			require.Equal(t, wantAccounts, selected)
		})
	}
}

type schedulerGuardRecoveryTestCache struct {
	schedulerGuardFailoverCache
	recoveryAccountID int64
	claimedOwner      string
	recovered         []int64
}

func (cache *schedulerGuardRecoveryTestCache) AdmitOpenAISchedulerGuardAccount(_ context.Context, id int64, owner string) (bool, bool, error) {
	if id != cache.recoveryAccountID {
		return true, false, nil
	}
	cache.claimedOwner = owner
	return true, true, nil
}

func (cache *schedulerGuardRecoveryTestCache) ObserveOpenAISchedulerGuardOutput(_ context.Context, id int64, owner string, cooldown time.Duration) error {
	if cooldown == 0 && owner != "" && owner == cache.claimedOwner {
		cache.recovered = append(cache.recovered, id)
	}
	return nil
}

func TestOpenAISchedulerGuardCompletesBufferedResponsesRecoveryProbe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name           string
		passthrough    bool
		claimsRecovery bool
	}{
		{"native", false, true},
		{"passthrough", true, true},
		{"no recovery claim", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id int64 = 3
			account := service.Account{
				ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Priority: -1,
				Credentials: map[string]any{"access_token": "token-recovery"},
				Extra:       map[string]any{"openai_passthrough": tc.passthrough},
			}
			cache := &schedulerGuardRecoveryTestCache{}
			var wantRecovered []int64
			if tc.claimsRecovery {
				cache.recoveryAccountID = id
				cache.recovering = []int64{id}
				wantRecovered = []int64{id}
			}
			const stream = `data: {"type":"response.output_text.delta","delta":"OK"}

data: {"type":"response.completed","response":{"id":"resp_ok","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":2,"output_tokens":1}}}

`
			upstream := newAstraProCapturedUpstream(&http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(stream)),
			})
			handler := newOpenAIResponsesFailoverTestHandler(t, upstream, cache, account)
			enableSchedulerGuardForFailoverTest(t, handler)
			c, rec := newAstraProFailoverContext(t, astraProRequestBody)
			handler.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
			_, selected, _ := upstream.snapshot()
			require.Equal(t, []int64{id}, selected)
			require.Equal(t, tc.claimsRecovery, cache.claimedOwner != "")
			require.Equal(t, wantRecovered, cache.recovered)
		})
	}
}

func (u schedulerGuardObservedUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	u.beforeAttempt(req, accountID)
	return u.astraProCapturedUpstream.Do(req, proxy, accountID, concurrency)
}

func TestOpenAISchedulerGuardPreservesUpstreamResponsesStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const header = "X-Codex-Turn-State"
	body := `{"model":"gpt-5.4","input":"` + strings.Repeat("test prompt ", 6000) + `","stream":true,"store":false,"prompt_cache_key":"diagnostic-key"}`
	const stream = `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_upstream","status":"in_progress","output":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_upstream","type":"message","role":"assistant","content":[]}}

event: response.content_part.added
data: {"type":"response.content_part.added","sequence_number":2,"output_index":0,"content_index":0,"item_id":"msg_upstream","part":{"type":"output_text","text":""}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg_upstream","delta":"Hello"}

event: response.completed
data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_upstream","status":"completed","output":[{"id":"msg_upstream","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":2048,"input_tokens_details":{"cached_tokens":1024},"output_tokens":1}}}

`
	for _, tc := range []struct {
		name         string
		passthrough  bool
		firstError   string
		accounts     []int64
		disableTrace bool
	}{
		{"native generic 503", false, "Upstream service temporarily unavailable", []int64{1, 2}, false},
		{"passthrough chained gateway 503", true, profitVetoExhaustedMessage, []int64{3, 4}, false},
		{"passthrough generic 503", true, "Upstream service temporarily unavailable", []int64{3, 4}, false},
		{"trace disabled", false, "Upstream service temporarily unavailable", []int64{1, 2}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newAstraProFailoverContext(t, body)
			core, logs := observer.New(zap.InfoLevel)
			ctx := context.WithValue(c.Request.Context(), ctxkey.RequestID, "gateway-request")
			c.Request = c.Request.WithContext(logger.IntoContext(ctx, zap.New(core)))
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			c.Request.Header.Set("session_id", "codex-session")
			success := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, header: {"upstream-state"}, "X-Request-Id": {"winning-upstream-request"}},
				Body:       io.NopCloser(strings.NewReader(stream)),
			}
			failure := capacityShedHTTPOverloadResponse("10")
			if tc.firstError != "" {
				payload, err := json.Marshal(gin.H{"error": gin.H{"message": tc.firstError, "type": "api_error"}})
				require.NoError(t, err)
				require.NoError(t, failure.Body.Close())
				failure.Body = io.NopCloser(bytes.NewReader(payload))
			}
			upstream := schedulerGuardObservedUpstream{
				astraProCapturedUpstream: newAstraProCapturedUpstream(failure, success),
				beforeAttempt: func(*http.Request, int64) {
					require.False(t, rec.Flushed)
					require.Zero(t, rec.Body.Len())
				},
			}
			var accounts []service.Account
			if tc.passthrough {
				for i, id := range tc.accounts {
					accounts = append(accounts, service.Account{
						ID: id, Name: "responses-passthrough", Platform: service.PlatformOpenAI,
						Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Priority: i - 2,
						Credentials: map[string]any{"access_token": "passthrough-token"},
						Extra:       map[string]any{"openai_passthrough": true},
					})
				}
			}
			handler := newOpenAIResponsesFailoverTestHandler(t, upstream, schedulerGuardFailoverCache{}, accounts...)
			if tc.disableTrace {
				handler.cfg = &config.Config{Gateway: config.GatewayConfig{DisableOpenAIPromptCacheTrace: true}}
			}
			enableSchedulerGuardForFailoverTest(t, handler)
			handler.Responses(c)

			_, selected, sentBodies := upstream.snapshot()
			require.Equal(t, tc.accounts, selected)
			entries := logs.FilterMessage("openai.prompt_cache_diagnostic").All()
			require.Len(t, entries, 1)
			fields := entries[0].ContextMap()
			require.Equal(t, "gateway-request", fields["request_id"])
			require.Equal(t, "winning-upstream-request", fields["upstream_request_id"])
			require.Equal(t, tc.accounts[1], fields["account_id"])
			require.EqualValues(t, 2, fields["upstream_attempt"])
			require.EqualValues(t, 1024, fields["upstream_cached_tokens"])
			key := gjson.GetBytes(sentBodies[1], "prompt_cache_key").String()
			require.NotEmpty(t, key)
			sum := sha256.Sum256([]byte(key))
			require.Equal(t, hex.EncodeToString(sum[:]), fields["prompt_cache_key_sha256"])
			require.Len(t, fields["prompt_prefix_sha256"], 64)
			ingress := logs.FilterMessage("openai.prompt_cache_trace_ingress").All()
			attempts := logs.FilterMessage("openai.prompt_cache_trace_attempt").All()
			outcomes := logs.FilterMessage("openai.prompt_cache_trace_forward_result").All()
			selections := logs.FilterMessage("openai.prompt_cache_trace_selection").All()
			if !tc.disableTrace {
				require.Len(t, ingress, 1)
				in := ingress[0].ContextMap()
				require.Equal(t, "gateway-request", in["request_id"])
				require.Len(t, in["sticky_session_sha256"], 64)
				require.NotEqual(t, "diagnostic-key", in["prompt_cache_key_sha256"])
				require.Len(t, attempts, 2)
				require.Len(t, selections, 2)
				for i, entry := range attempts {
					attempt := entry.ContextMap()
					require.Equal(t, "gateway-request", attempt["request_id"])
					require.EqualValues(t, tc.accounts[i], attempt["account_id"])
					require.EqualValues(t, tc.accounts[i], selections[i].ContextMap()["account_id"])
					require.EqualValues(t, i+1, attempt["upstream_attempt"])
					require.Len(t, attempt["session_id_sha256"], 64)
					encoded, err := json.Marshal(attempt)
					require.NoError(t, err)
					require.NotContains(t, string(encoded), "test prompt")
				}
				require.EqualValues(t, http.StatusServiceUnavailable, attempts[0].ContextMap()["upstream_status"])
				require.EqualValues(t, http.StatusOK, attempts[1].ContextMap()["upstream_status"])
				require.Equal(t, fields["prompt_cache_key_sha256"], attempts[1].ContextMap()["prompt_cache_key_sha256"])
				require.Len(t, outcomes, 2)
				require.Equal(t, true, outcomes[0].ContextMap()["forward_error"])
				require.EqualValues(t, http.StatusServiceUnavailable, outcomes[0].ContextMap()["failover_status"])
				require.Equal(t, false, outcomes[1].ContextMap()["forward_error"])
				require.Contains(t, outcomes[1].ContextMap(), "first_token_ms")
			} else {
				require.Empty(t, ingress)
				require.Empty(t, attempts)
				require.Empty(t, outcomes)
				require.Empty(t, selections)
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "upstream-state", rec.Result().Header.Get(header))
			var events []gjson.Result
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				if data, ok := strings.CutPrefix(line, "data: "); ok {
					events = append(events, gjson.Parse(data))
				}
			}
			require.Len(t, events, 5)
			require.Equal(t, "resp_upstream", events[0].Get("response.id").String())
			require.Equal(t, "response.output_text.delta", events[3].Get("type").String())
			require.Equal(t, "Hello", events[3].Get("delta").String())
			require.Equal(t, "msg_upstream", events[3].Get("item_id").String())
			require.Len(t, events[4].Get("response.output").Array(), 1)
			require.Equal(t, "Hello", events[4].Get("response.output.0.content.0.text").String())
			require.Equal(t, int64(1024), events[4].Get("response.usage.input_tokens_details.cached_tokens").Int())
		})
	}
}

func TestOpenAISchedulerGuardResponsesSpacePrelude(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const winning = `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_b","status":"in_progress","output":[]}}

event: response.in_progress
data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_b","status":"in_progress","output":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg_real","type":"message","role":"assistant","content":[]}}

event: response.content_part.added
data: {"type":"response.content_part.added","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg_real","part":{"type":"output_text","text":""}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","sequence_number":4,"output_index":0,"content_index":0,"item_id":"msg_real","delta":"Hello"}

event: response.output_text.done
data: {"type":"response.output_text.done","sequence_number":5,"output_index":0,"content_index":0,"item_id":"msg_real","text":"Hello"}

event: response.content_part.done
data: {"type":"response.content_part.done","sequence_number":6,"output_index":0,"content_index":0,"item_id":"msg_real","part":{"type":"output_text","text":"Hello"}}

event: response.output_item.done
data: {"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":{"id":"msg_real","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}}

event: response.completed
data: {"type":"response.completed","sequence_number":8,"response":{"id":"resp_b","status":"completed","output":[{"id":"msg_real","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":2,"output_tokens":1}}}

`
	stream := func(body string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
	}
	success := func() *http.Response { return stream(winning) }
	successAtEOF := func() *http.Response { return stream(strings.TrimRight(winning, "\n")) }

	for _, tc := range []struct {
		name     string
		first    func() *http.Response
		second   func() *http.Response
		accounts []int64
		winner   bool
	}{
		{"HTTP overload", func() *http.Response { return capacityShedHTTPOverloadResponse("10") }, success, []int64{1, 2}, true},
		{"SSE overload before real text", func() *http.Response { return capacityShedSSEOverloadResponse("1") }, success, []int64{1, 2}, true},
		{"SSE temporary failure before real text", schedulerGuardTemporarySSEFailure, successAtEOF, []int64{1, 2}, true},
		{"overload after switching from a temporary failure", schedulerGuardTemporarySSEFailure, func() *http.Response { return capacityShedHTTPOverloadResponse("1000") }, []int64{1, 2}, false},
		{"SSE overload after real text", func() *http.Response {
			first, _, _ := strings.Cut(winning, "event: response.completed")
			failure := capacityShedSSEOverloadResponse("1")
			tail, err := io.ReadAll(failure.Body)
			require.NoError(t, err)
			require.NoError(t, failure.Body.Close())
			_, overload, found := strings.Cut(string(tail), "event: error")
			require.True(t, found)
			failure.Body = io.NopCloser(strings.NewReader(first + "event: error" + overload))
			return failure
		}, success, []int64{1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newAstraProFailoverContext(t, `{"model":"gpt-5.4","input":"hello","stream":true,"store":false}`)
			if tc.name == "SSE overload before real text" {
				// Simulate a keepalive while waiting for the user or account slot.
				setOpenAIClientTransportHTTP(c)
				written, err := c.Writer.WriteString(string(SSEPingFormatComment))
				require.NoError(t, err)
				recordGatewayStreamHeartbeat(c, written)
				c.Writer.Flush()
			}
			var firstSelection time.Time
			cache := &schedulerGuardFailoverCache{beforeSelection: func() {
				if firstSelection.IsZero() {
					firstSelection = time.Now()
				}
				require.True(t, rec.Flushed, "the first frame must not wait for account selection")
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"delta":" "`))
			}}
			upstream := schedulerGuardObservedUpstream{
				astraProCapturedUpstream: newAstraProCapturedUpstream(tc.first(), tc.second()),
				beforeAttempt: func(*http.Request, int64) {
					cache.activeSlots = make(map[int64]int)
					require.True(t, rec.Flushed)
					require.Equal(t, 1, strings.Count(rec.Body.String(), `"delta":" "`))
					require.NotContains(t, rec.Body.String(), "overloaded")
				},
			}
			handler := newOpenAIResponsesFailoverTestHandler(t, upstream, cache)
			handler.cfg.Gateway.OpenAIResponsesSpacePrelude = true
			enableSchedulerGuardForFailoverTest(t, handler)
			start := time.Now()
			handler.Responses(c)
			require.False(t, firstSelection.IsZero())
			elapsed := firstSelection.Sub(start)
			require.GreaterOrEqual(t, elapsed, time.Second)
			// Allow for scheduling and writing the frame after the sampled deadline.
			require.LessOrEqual(t, elapsed, 3500*time.Millisecond)

			_, accounts, _ := upstream.snapshot()
			require.Equal(t, tc.accounts, accounts)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
			require.NotContains(t, rec.Body.String(), `"id":"resp_shed"`)
			require.NotContains(t, rec.Body.String(), `"id":"resp_b"`)

			var events []gjson.Result
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				if payload, ok := strings.CutPrefix(line, "data: "); ok {
					events = append(events, gjson.Parse(payload))
				}
			}
			require.GreaterOrEqual(t, len(events), 6)
			for index, event := range events {
				require.Equal(t, int64(index), event.Get("sequence_number").Int())
			}
			require.Equal(t, "response.created", events[0].Get("type").String())
			require.Equal(t, "response.in_progress", events[1].Get("type").String())
			require.Equal(t, "response.output_item.added", events[2].Get("type").String())
			require.Equal(t, "response.content_part.added", events[3].Get("type").String())
			require.Equal(t, "response.output_text.delta", events[4].Get("type").String())
			require.Equal(t, " ", events[4].Get("delta").String())
			require.Equal(t, events[2].Get("item.id").String(), events[4].Get("item_id").String())
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"delta":" "`))
			last := events[len(events)-1]
			require.Equal(t, events[0].Get("response.id").String(), last.Get("response.id").String())
			for _, event := range events {
				if event.Get("type").String() == "response.output_item.done" {
					require.Equal(t, "Hello", event.Get("item.content.0.text").String())
				}
			}
			if tc.winner {
				require.Equal(t, "response.completed", last.Get("type").String())
				require.Len(t, last.Get("response.output").Array(), 1)
				require.Equal(t, "Hello", last.Get("response.output.0.content.0.text").String())
				require.Equal(t, "Hello", events[5].Get("delta").String())
				require.Equal(t, events[4].Get("item_id").String(), events[5].Get("item_id").String())
				require.Equal(t, events[4].Get("item_id").String(), last.Get("response.output.0.id").String())
				require.Equal(t, int64(1), last.Get("response.usage.output_tokens").Int())
				require.NotContains(t, rec.Body.String(), "overloaded")
			} else {
				require.Equal(t, "response.failed", last.Get("type").String())
				require.Empty(t, last.Get("response.output").Array())
				require.Contains(t, last.Get("response.error.message").String(), "overloaded")
			}
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.created"))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.completed")+strings.Count(rec.Body.String(), "event: response.failed"))
		})
	}

	t.Run("stored response keeps its upstream ID", func(t *testing.T) {
		upstream := newAstraProCapturedUpstream(success())
		handler := newOpenAIResponsesFailoverTestHandler(t, upstream, schedulerGuardFailoverCache{})
		handler.cfg.Gateway.OpenAIResponsesSpacePrelude = true
		enableSchedulerGuardForFailoverTest(t, handler)
		c, rec := newAstraProFailoverContext(t, `{"model":"gpt-5.4","input":"hello","stream":true,"store":true}`)
		handler.Responses(c)

		require.NotContains(t, rec.Body.String(), `"delta":" "`)
		require.Contains(t, rec.Body.String(), `"id":"resp_b"`)
		require.Contains(t, rec.Body.String(), `"delta":"Hello"`)
	})

	for _, route := range []struct {
		name        string
		passthrough bool
		accountIDs  [2]int64
	}{
		{"native", false, [2]int64{1, 2}},
		{"passthrough", true, [2]int64{3, 4}},
	} {
		t.Run("Codex early output and continuation/"+route.name, func(t *testing.T) {
			passthrough, accountIDs := route.passthrough, route.accountIDs
			const header = "X-Codex-Turn-State"
			firstUserItem := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("hello ", 12000) + `"}]}`
			body := `{"model":"gpt-6-luna","input":[` + firstUserItem + `],"prompt_cache_key":"codex-session","stream":true,"store":false,"reasoning":{"effort":"xhigh"}}`
			failed := schedulerGuardTemporarySSEFailure()
			failed.Header.Set(header, "abandoned-state")
			winner := success()
			winner.Header.Set(header, "winner-state")
			c, rec := newAstraProFailoverContext(t, body)
			core, logs := observer.New(zap.InfoLevel)
			c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core)))
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			c.Request.Header.Set("session_id", "codex-session")
			var sentStates []string
			var start time.Time
			cache := &schedulerGuardFailoverCache{}
			upstream := schedulerGuardObservedUpstream{
				astraProCapturedUpstream: newAstraProCapturedUpstream(failed, winner, schedulerGuardTemporaryHTTPError(http.StatusServiceUnavailable, `{"error":{"message":"Upstream service temporarily unavailable"}}`), success(), success()),
				beforeAttempt: func(req *http.Request, _ int64) {
					cache.activeSlots = make(map[int64]int)
					if len(sentStates) == 0 {
						require.True(t, rec.Flushed)
						require.Contains(t, rec.Body.String(), `"delta":" "`)
						require.LessOrEqual(t, time.Since(start), 3500*time.Millisecond)
					}
					sentStates = append(sentStates, req.Header.Get(header))
				},
			}
			var additionalAccounts []service.Account
			if passthrough {
				for i := range 2 {
					additionalAccounts = append(additionalAccounts, service.Account{
						ID: accountIDs[i], Name: "responses-passthrough", Platform: service.PlatformOpenAI,
						Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Priority: i - 2,
						Credentials: map[string]any{"access_token": "passthrough-token"},
						Extra:       map[string]any{"openai_passthrough": true},
					})
				}
			}
			handler := newOpenAIResponsesFailoverTestHandler(t, upstream, cache, additionalAccounts...)
			handler.cfg.Gateway.OpenAIResponsesSpacePrelude = true
			enableSchedulerGuardForFailoverTest(t, handler)
			start = time.Now()
			handler.Responses(c)

			turn := rec.Result().Header.Get(header)
			require.NotEmpty(t, turn)
			require.NotEqual(t, "winner-state", turn)
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"delta":" "`))
			require.Contains(t, rec.Body.String(), "event: response.completed")

			// Codex saves completed items and replays assistant messages without IDs.
			var history []json.RawMessage
			var joinedDeltas strings.Builder
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				payload, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				event := gjson.Parse(payload)
				if event.Get("type").String() == "response.output_text.delta" {
					joinedDeltas.WriteString(event.Get("delta").String())
				}
				if event.Get("type").String() == "response.output_item.done" {
					item := event.Get("item")
					message, err := json.Marshal(gin.H{"type": item.Get("type").String(), "role": item.Get("role").String(), "content": json.RawMessage(item.Get("content").Raw)})
					require.NoError(t, err)
					history = append(history, message)
				}
			}
			require.Len(t, history, 1)
			followupBody := strings.Replace(body, firstUserItem, firstUserItem+","+string(history[0])+`,{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}`, 1)
			followup, followupRec := newAstraProFailoverContext(t, followupBody)
			followup.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			followup.Request.Header.Set("session_id", "codex-session")
			followup.Request.Header.Set(header, turn)
			cache.activeSlots = nil
			handler.concurrencyHelper.concurrencyService.SetAccountLoadBatchCacheTTL(0)
			handler.Responses(followup)

			_, accounts, sentBodies := upstream.snapshot()
			require.Equal(t, []int64{accountIDs[0], accountIDs[1], accountIDs[0], accountIDs[1]}, accounts)
			require.Equal(t, []string{"", "", "", "winner-state"}, sentStates)
			first := gjson.ParseBytes(sentBodies[1])
			next := gjson.ParseBytes(sentBodies[3])
			require.NotEmpty(t, first.Get("prompt_cache_key").String())
			require.Equal(t, first.Get("prompt_cache_key").String(), next.Get("prompt_cache_key").String())
			require.JSONEq(t, first.Get("input.0").Raw, next.Get("input.0").Raw)
			require.Len(t, next.Get("input").Array(), 3)
			require.Equal(t, "Hello", next.Get("input.1.content.0.text").String())
			require.Equal(t, turn, followupRec.Result().Header.Get(header))
			require.Contains(t, followupRec.Body.String(), "event: response.completed")

			// Other clients persist concatenated deltas. Demonstrate the exact
			// extra byte surviving to upstream, even when they drop the item ID.
			require.Equal(t, " Hello", joinedDeltas.String())
			joined, err := json.Marshal(joinedDeltas.String())
			require.NoError(t, err)
			deltaReplayBody := strings.Replace(followupBody, `"text":"Hello"`, `"text":`+string(joined), 1)
			deltaReplay, deltaRec := newAstraProFailoverContext(t, deltaReplayBody)
			deltaReplay.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			deltaReplay.Request.Header.Set("session_id", "codex-session")
			handler.cfg.Gateway.OpenAIResponsesSpacePrelude = false
			handler.Responses(deltaReplay)
			require.Equal(t, http.StatusOK, deltaRec.Code)
			_, _, sentBodies = upstream.snapshot()
			require.Len(t, sentBodies, 5)
			require.Equal(t, " Hello", gjson.GetBytes(sentBodies[4], "input.1.content.0.text").String())
			trace := logs.FilterMessage("openai.prompt_cache_trace_prelude_text").All()
			require.Len(t, trace, 1)
			completedSum := sha256.Sum256([]byte("Hello"))
			joinedSum := sha256.Sum256([]byte(joinedDeltas.String()))
			require.Equal(t, hex.EncodeToString(completedSum[:]), trace[0].ContextMap()["completed_text_sha256"])
			require.Equal(t, hex.EncodeToString(joinedSum[:]), trace[0].ContextMap()["text_with_prelude_sha256"])
		})
	}
}
