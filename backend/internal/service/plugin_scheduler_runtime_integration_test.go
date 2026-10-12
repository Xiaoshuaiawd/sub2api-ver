//go:build unit

package service

import (
	"context"
	"os"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
)

func TestSchedulingPolicyRuntimeIntegration(t *testing.T) {
	packagePath := os.Getenv("SUB2API_TEST_POLICY_PACKAGE")
	if packagePath == "" {
		t.Skip("未提供 SUB2API_TEST_POLICY_PACKAGE")
	}
	packageFile, err := os.Open(packagePath)
	require.NoError(t, err)
	defer packageFile.Close()
	root := t.TempDir()
	installer := NewPluginPackageInstaller(testPluginConfig(root, true), PluginHostInfo{Version: "0.1.179"})
	installation, err := installer.Install(context.Background(), packageFile, nil)
	require.NoError(t, err)
	require.Equal(t, PluginCapabilityOpenAIAPIKeyPolicy, installation.Manifest.Capabilities[0].ID)
	manager := NewPluginManager(nil, nil, testPluginConfig(root, true), PluginHostInfo{Version: "0.1.179"}, nil)
	runtime, err := manager.prepareRuntime(context.Background(), installation, true)
	require.NoError(t, err)
	defer runtime.kill()
	require.NoError(t, runtime.validateAndApplyConfig(context.Background(), []byte(`{"mode":"active","near_cost_percent":5}`)))
	result, err := runtime.rankSchedulingCandidates(context.Background(), &pluginv1.SchedulingBatchRequest{
		GroupID: 1, Model: "model-a", Endpoint: "responses",
		Candidates: []pluginv1.SchedulingCandidate{
			{AccountID: 1, CostKnown: true, CostMultiplier: 0.25, TTFTP95Ms: 4000},
			{AccountID: 2, CostKnown: true, CostMultiplier: 0.26, TTFTP95Ms: 500},
		},
	})
	require.NoError(t, err)
	require.Equal(t, []int64{2, 1}, result.OrderedAccountIDs)
}
