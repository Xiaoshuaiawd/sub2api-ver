package service

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func schedulerGuardFixtureManifest() PluginManifest {
	manifest := testPluginManifest(map[string][]byte{"ui/index.html": []byte("<html></html>")})
	manifest.ID = "com.example.openai-scheduler-guard"
	manifest.Capabilities = []PluginCapability{{ID: "openai.scheduler.guard.v1", Platform: "openai", AccountType: "all"}}
	manifest.Runtimes = map[string]PluginRuntime{}
	return manifest
}

type schedulerGuardTestRepository struct {
	accountIQTestRepository
	iqInstallation *PluginInstallation
}

func (r *schedulerGuardTestRepository) List(ctx context.Context) ([]*PluginInstallation, error) {
	installations, err := r.accountIQTestRepository.List(ctx)
	if err != nil {
		return nil, err
	}
	return append(installations, r.iqInstallation), nil
}

func TestOpenAISchedulerGuardPluginLifecycle(t *testing.T) {
	ctx := context.Background()
	cfg := testPluginConfig(t.TempDir(), false)
	public, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cfg.Plugins.TrustedPublishers["local-test"] = base64.StdEncoding.EncodeToString(public)
	host := PluginHostInfo{Version: "0.1.179"}
	repo := &schedulerGuardTestRepository{}
	manager := NewPluginManager(repo, pluginTokenEncryptor{}, cfg, host, nil)
	var nilManager *PluginManager
	require.False(t, nilManager.OpenAISchedulerGuardEnabled())
	archive := buildPluginArchive(t, schedulerGuardFixtureManifest(), key, "local-test", nil)
	repo.installation, err = manager.installer.Install(ctx, bytes.NewReader(archive), nil)
	require.NoError(t, err)
	require.Empty(t, repo.installation.BinaryPath)
	repo.installation.ID = 3

	iqArchive := accountIQFixtureArchive(t, accountIQFixtureCatalog, key)
	repo.iqInstallation, err = manager.installer.Install(ctx, bytes.NewReader(iqArchive), nil)
	require.NoError(t, err)
	repo.iqInstallation.ID = 4
	repo.iqInstallation.State = PluginStateEnabled
	repo.iqInstallation.Bindings = []PluginBinding{{
		Capability: PluginCapabilityAccountIQTest, Platform: "account", AccountType: "test", Enabled: true,
	}}

	route := &pluginRoute{pluginID: 10, rolloutPercent: 100}
	manager.route.Store(route)
	require.False(t, manager.OpenAISchedulerGuardEnabled())
	enabled, err := manager.Enable(ctx, 3, false, 100)
	require.NoError(t, err)
	require.True(t, enabled.RuntimeHealthy)
	require.Same(t, route, manager.route.Load())
	require.Empty(t, manager.runtimes)
	require.True(t, manager.OpenAISchedulerGuardEnabled())
	catalog, err := manager.AccountIQCatalog(ctx)
	require.NoError(t, err)
	require.Len(t, catalog.Questions, 2)

	restarted := NewPluginManager(repo, pluginTokenEncryptor{}, cfg, host, nil)
	require.NoError(t, restarted.reconcileOnce(ctx))
	require.True(t, restarted.OpenAISchedulerGuardEnabled())

	_, err = manager.Disable(ctx, 3)
	require.NoError(t, err)
	require.False(t, manager.OpenAISchedulerGuardEnabled())
	require.Same(t, route, manager.route.Load())
	require.NoError(t, restarted.reconcileOnce(ctx))
	require.False(t, restarted.OpenAISchedulerGuardEnabled())
	catalog, err = restarted.AccountIQCatalog(ctx)
	require.NoError(t, err)
	require.Len(t, catalog.Questions, 2)
}

func TestOpenAISchedulerGuardPublishedPackage(t *testing.T) {
	path := os.Getenv("SUB2API_SCHEDULER_GUARD_PACKAGE")
	if path == "" {
		t.Skip("published plugin package not provided")
	}
	file, err := os.Open(path)
	require.NoError(t, err)
	defer file.Close()
	cfg := testPluginConfig(t.TempDir(), false)
	cfg.Plugins.TrustedPublishers["account-iq-local-v1"] = os.Getenv("SUB2API_SCHEDULER_GUARD_PUBLIC_KEY")
	host := PluginHostInfo{Version: "0.2.27"}
	installed, err := NewPluginPackageInstaller(cfg, host).Install(context.Background(), file, nil)
	require.NoError(t, err)
	require.Equal(t, PluginSignatureTrusted, installed.SignatureStatus)
	require.True(t, installed.Manifest.IsOpenAISchedulerGuard())
	require.Empty(t, installed.BinaryPath)
	require.Equal(t, PluginStateDisabled, installed.State)
}
