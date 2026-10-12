package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPackCreatesInstallableLayoutWithDeclaredFiles(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "plugin")
	ui := filepath.Join(dir, "ui")
	require.NoError(t, os.MkdirAll(ui, 0o755))
	require.NoError(t, os.WriteFile(binary, []byte("binary"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ui, "index.html"), []byte("<html></html>"), 0o644))
	output := filepath.Join(dir, "policy.s2plugin")
	require.NoError(t, pack(output, binary, ui, runtime.GOOS, runtime.GOARCH, ">=0.1.179 <0.2.0", "", ""))
	archive, err := zip.OpenReader(output)
	require.NoError(t, err)
	defer archive.Close()
	paths := make(map[string]bool)
	for _, file := range archive.File {
		paths[file.Name] = true
	}
	require.True(t, paths["manifest.json"])
	require.True(t, paths["runtimes/"+runtime.GOOS+"-"+runtime.GOARCH+"/apikey-scheduler-plugin"])
	require.True(t, paths["ui/index.html"])
	packageBytes, err := os.ReadFile(output)
	require.NoError(t, err)
	installer := service.NewPluginPackageInstaller(&config.Config{Plugins: config.PluginConfig{
		DataDir: filepath.Join(dir, "installed"), AllowUnsigned: true,
		MaxUploadBytes: 64 << 20, MaxUncompressedBytes: 128 << 20,
	}}, service.PluginHostInfo{Version: "0.1.179"})
	installed, err := installer.Install(context.Background(), bytes.NewReader(packageBytes), nil)
	require.NoError(t, err)
	require.Equal(t, pluginID, installed.PluginKey)
}

func TestPackSignsPackageAcceptedByProductionInstaller(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "plugin")
	ui := filepath.Join(dir, "ui")
	require.NoError(t, os.MkdirAll(ui, 0o755))
	require.NoError(t, os.WriteFile(binary, []byte("binary"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ui, "index.html"), []byte("<html></html>"), 0o644))
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(privateKey)
	require.NoError(t, err)
	keyPath := filepath.Join(dir, "publisher.pem")
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600))
	output := filepath.Join(dir, "policy.s2plugin")
	require.NoError(t, pack(output, binary, ui, runtime.GOOS, runtime.GOARCH, ">=0.1.179 <0.2.0", keyPath, "test-publisher"))
	packageBytes, err := os.ReadFile(output)
	require.NoError(t, err)
	installer := service.NewPluginPackageInstaller(&config.Config{Plugins: config.PluginConfig{
		DataDir: filepath.Join(dir, "installed"), AllowUnsigned: false,
		TrustedPublishers: map[string]string{"test-publisher": base64.StdEncoding.EncodeToString(publicKey)},
		MaxUploadBytes:    64 << 20, MaxUncompressedBytes: 128 << 20,
	}}, service.PluginHostInfo{Version: "0.1.179"})
	installed, err := installer.Install(context.Background(), bytes.NewReader(packageBytes), nil)
	require.NoError(t, err)
	require.Equal(t, service.PluginSignatureTrusted, installed.SignatureStatus)
}
