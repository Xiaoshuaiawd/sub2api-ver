package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const accountIQFixtureCatalog = `{"questions":[{"id":"candy","title":"糖果","kind":"question","prompt":"How many candies?"},{"id":"fingerprint","title":"ModelTrace","kind":"modeltrace"}]}`

func accountIQFixtureManifest(catalog string) PluginManifest {
	manifest := testPluginManifest(map[string][]byte{
		"ui/index.html":     []byte("<html></html>"),
		"ui/questions.json": []byte(catalog),
	})
	manifest.ID = "com.example.account-iq"
	manifest.Capabilities = []PluginCapability{{ID: "account.iq_test.v1", Platform: "account", AccountType: "test"}}
	manifest.Runtimes = map[string]PluginRuntime{}
	return manifest
}

func accountIQFixtureArchive(t *testing.T, catalog string, privateKey ed25519.PrivateKey) []byte {
	t.Helper()
	raw, err := json.Marshal(accountIQFixtureManifest(catalog))
	require.NoError(t, err)
	signature, err := json.Marshal(PluginSignature{
		Algorithm: "ed25519",
		KeyID:     "local-test",
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, raw)),
	})
	require.NoError(t, err)
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	writeZipEntry(t, archive, "manifest.json", raw)
	writeZipEntry(t, archive, "signature.json", signature)
	writeZipEntry(t, archive, "ui/index.html", []byte("<html></html>"))
	writeZipEntry(t, archive, "ui/questions.json", []byte(catalog))
	require.NoError(t, archive.Close())
	return buffer.Bytes()
}

func TestAccountIQPluginInstallSignedCatalogWithoutRuntime(t *testing.T) {
	cfg := testPluginConfig(t.TempDir(), false)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cfg.Plugins.TrustedPublishers["local-test"] = base64.StdEncoding.EncodeToString(pub)
	installer := NewPluginPackageInstaller(cfg, PluginHostInfo{Version: "0.1.179"})

	installed, err := installer.Install(context.Background(), bytes.NewReader(accountIQFixtureArchive(t, accountIQFixtureCatalog, key)), nil)
	require.NoError(t, err)
	require.Empty(t, installed.BinaryPath)
	require.Len(t, installed.BinarySHA256, 64)
	require.Equal(t, PluginSignatureTrusted, installed.SignatureStatus)
	require.Equal(t, PluginStateDisabled, installed.State)
}

func TestAccountIQPluginRejectsCatalogWithDuplicateIDs(t *testing.T) {
	cfg := testPluginConfig(t.TempDir(), false)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cfg.Plugins.TrustedPublishers["local-test"] = base64.StdEncoding.EncodeToString(pub)
	installer := NewPluginPackageInstaller(cfg, PluginHostInfo{Version: "0.1.179"})
	catalog := `{"questions":[{"id":"candy","title":"糖果","kind":"question","prompt":"How many candies?"},{"id":"candy","title":"ModelTrace","kind":"modeltrace"}]}`
	_, err = installer.Install(context.Background(), bytes.NewReader(accountIQFixtureArchive(t, catalog, key)), nil)
	require.ErrorContains(t, err, "题目 ID 重复")
}

type accountIQTestRepository struct {
	pluginTokenRepository
}

func (r *accountIQTestRepository) UpdateBindingsAndState(_ context.Context, _ int64, bindings []PluginBinding, state, _ string, _ *time.Time, _, _ string) error {
	r.installation.Bindings = append([]PluginBinding(nil), bindings...)
	r.installation.State = state
	return nil
}

func TestAccountIQPluginLifecycleKeepsTransportRoute(t *testing.T) {
	ctx := context.Background()
	cfg := testPluginConfig(t.TempDir(), false)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cfg.Plugins.TrustedPublishers["local-test"] = base64.StdEncoding.EncodeToString(pub)
	host := PluginHostInfo{Version: "0.1.179"}
	repo := &accountIQTestRepository{}
	manager := NewPluginManager(repo, pluginTokenEncryptor{}, cfg, host, nil)
	repo.installation, err = manager.installer.Install(ctx, bytes.NewReader(accountIQFixtureArchive(t, accountIQFixtureCatalog, key)), nil)
	require.NoError(t, err)
	repo.installation.ID = 3
	route := &pluginRoute{pluginID: 10, rolloutPercent: 100}
	manager.route.Store(route)

	_, err = manager.AccountIQCatalog(ctx)
	require.ErrorIs(t, err, ErrAccountIQPluginDisabled)
	_, err = manager.Enable(ctx, 3, true, 100)
	require.NoError(t, err)
	require.Same(t, route, manager.route.Load())
	require.Empty(t, manager.runtimes)

	restarted := NewPluginManager(repo, pluginTokenEncryptor{}, cfg, host, nil)
	catalog, err := restarted.AccountIQCatalog(ctx)
	require.NoError(t, err)
	require.Len(t, catalog.Questions, 2)
	_, err = manager.Disable(ctx, 3)
	require.NoError(t, err)
	require.Same(t, route, manager.route.Load())
	_, err = restarted.AccountIQCatalog(ctx)
	require.ErrorIs(t, err, ErrAccountIQPluginDisabled)
}

func TestAccountIQPublishedPackage(t *testing.T) {
	path := os.Getenv("SUB2API_ACCOUNT_IQ_PACKAGE")
	if path == "" {
		t.Skip("published plugin package not provided")
	}
	file, err := os.Open(path)
	require.NoError(t, err)
	defer file.Close()
	cfg := testPluginConfig(t.TempDir(), false)
	cfg.Plugins.TrustedPublishers["account-iq-local-v1"] = os.Getenv("SUB2API_ACCOUNT_IQ_PUBLIC_KEY")
	installer := NewPluginPackageInstaller(cfg, PluginHostInfo{Version: "0.2.27"})
	installation, err := installer.Install(context.Background(), file, nil)
	require.NoError(t, err)
	require.Equal(t, PluginSignatureTrusted, installation.SignatureStatus)
	catalog, err := readLocalAccountIQCatalog(installation.InstallPath, installation.Manifest)
	require.NoError(t, err)
	require.Len(t, catalog.Questions, 5)
}
