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
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type schedulerGuardFailoverCache struct {
	service.ConcurrencyCache
}

func (schedulerGuardFailoverCache) OpenAISchedulerGuardAccounts(context.Context) ([]int64, []int64, error) {
	return nil, nil, nil
}

func (schedulerGuardFailoverCache) AdmitOpenAISchedulerGuardAccount(context.Context, int64, string) (bool, bool, error) {
	return true, false, nil
}

func (schedulerGuardFailoverCache) ObserveOpenAISchedulerGuardOutput(context.Context, int64, string, time.Duration) error {
	return nil
}

func (schedulerGuardFailoverCache) ReleaseOpenAISchedulerGuardProbe(context.Context, int64, string) error {
	return nil
}

func (schedulerGuardFailoverCache) GetAccountsLoadBatch(context.Context, []service.AccountWithConcurrency) (map[int64]*service.AccountLoadInfo, error) {
	return nil, nil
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
