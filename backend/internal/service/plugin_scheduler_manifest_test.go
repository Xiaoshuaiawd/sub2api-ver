//go:build unit

package service

import (
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
)

func TestSchedulingPolicyManifestIsAcceptedWithoutCredentialScope(t *testing.T) {
	manifest := testPluginManifest(map[string][]byte{
		"bin/plugin":    []byte("binary"),
		"ui/index.html": []byte("<html></html>"),
	})
	manifest.Capabilities = []PluginCapability{{
		ID: pluginv1.SchedulingPolicyCapability, Platform: PlatformOpenAI, AccountType: AccountTypeAPIKey,
	}}
	require.NoError(t, manifest.Validate())
	require.True(t, pluginAccountScopeFromManifest(manifest).Empty())
	manifest.Capabilities = append(manifest.Capabilities, PluginCapability{
		ID: PluginCapabilityOpenAIOAuthOutbound, Platform: PlatformOpenAI, AccountType: AccountTypeOAuth,
	})
	require.Error(t, manifest.Validate(), "调度插件与 OAuth 出站插件应由两个独立进程承担")
}
