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
	"github.com/Wei-Shaw/sub2api/internal/service"
	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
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

func TestOpenAISchedulerGuardSwitchesOverloadedAccountsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(
		capacityShedHTTPOverloadResponse("10"),
		capacityShedSSEOverloadResponse("1"),
		astra200(),
	)
	third := service.Account{
		ID: 3, Name: "responses-account-3", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Priority: 2,
		Credentials: map[string]any{"access_token": "token-3"},
	}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream, schedulerGuardFailoverCache{}, third)
	enableSchedulerGuardForFailoverTest(t, handler)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)
	handler.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2, 3}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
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

func TestOpenAISchedulerGuardResponsesReturnsToWarmAccountAfterSpillover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(astra200(), astra200())
	sticky := &schedulerGuardStickyTestCache{stickyWritebackCache: stickyWritebackCache{accountID: 1}}
	cache := &schedulerGuardFailoverCache{activeSlots: map[int64]int{1: 2}}
	handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cache, sticky)
	enableSchedulerGuardForFailoverTest(t, handler)

	for _, busySlots := range []int{2, 1} {
		cache.activeSlots[1] = busySlots
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		c.Request.Header.Set("session_id", "warm-cache-capacity-spillover")
		sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(astraProRequestBody))
		handler.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, int64(1), sticky.accountID)
	}
	_, accounts, _ := upstream.snapshot()
	require.Equal(t, []int64{2, 1}, accounts)
}

func (c *schedulerGuardStickyTestCache) SetSessionAccountID(ctx context.Context, groupID int64, key string, accountID int64, ttl time.Duration) error {
	if key != c.key {
		return nil // Response ownership uses the same cache interface with independent keys.
	}
	return c.stickyWritebackCache.SetSessionAccountID(ctx, groupID, key, accountID, ttl)
}

func TestOpenAISchedulerGuardWritesStickyAccountAfterSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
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
		{"all accounts fail", []*http.Response{capacityShedHTTPOverloadResponse("10"), capacityShedHTTPOverloadResponse("10")}, nil, []int64{1, 2}, 1, 0},
		{"request-scoped overload preserves an existing binding", []*http.Response{capacityShedHTTPOverloadResponse("10"), astra200(), astra200()}, nil, []int64{1, 2, 1}, 1, 0},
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
			cooldown := &schedulerGuardFailoverCache{cooling: tc.cooling}
			handler := newOpenAIResponsesFailoverTestHandlerWithCache(t, upstream, cooldown, sticky)
			enableSchedulerGuardForFailoverTest(t, handler)
			c, rec := newAstraProFailoverContext(t, astraProRequestBody)
			c.Request.Header.Set("session_id", "warm-cache-session")
			sticky.key = "openai:" + handler.gatewayService.GenerateSessionHash(c, []byte(astraProRequestBody))
			handler.Responses(c)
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
		{"request-scoped HTTP overload keeps the old binding", 0.25, nil, capacityShedHTTPOverloadResponse("10"), originalID, originalID},
		{"request-scoped SSE overload keeps the old binding", 0.25, nil, capacityShedSSEOverloadResponse("1"), originalID, originalID},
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
	const body = `{"model":"gpt-5.4","input":"hello","stream":true,"store":false}`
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
		name        string
		passthrough bool
		firstError  string
		accounts    []int64
	}{
		{"native", false, "", []int64{1, 2}},
		{"passthrough overload", true, "", []int64{3, 4}},
		{"passthrough chained gateway 503", true, profitVetoExhaustedMessage, []int64{3, 4}},
		{"passthrough generic 503", true, "Upstream service temporarily unavailable", []int64{3, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newAstraProFailoverContext(t, body)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			c.Request.Header.Set("session_id", "codex-session")
			success := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, header: {"upstream-state"}},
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
			enableSchedulerGuardForFailoverTest(t, handler)
			handler.Responses(c)

			_, selected, _ := upstream.snapshot()
			require.Equal(t, tc.accounts, selected)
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
