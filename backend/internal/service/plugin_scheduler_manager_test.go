//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type policyListRepository struct {
	PluginRepository
	installations []*PluginInstallation
}

func (r *policyListRepository) List(context.Context) ([]*PluginInstallation, error) {
	return r.installations, nil
}

func TestPluginManagerKeepsOAuthAndSchedulerRoutesSeparate(t *testing.T) {
	manager := &PluginManager{runtimes: make(map[int64]*pluginRuntime)}
	oauth := &PluginInstallation{ID: 1, Bindings: []PluginBinding{{
		Capability: PluginCapabilityOpenAIOAuthOutbound, Platform: PlatformOpenAI,
		AccountType: AccountTypeOAuth, Enabled: true, RolloutPercent: 100,
	}}}
	policy := &PluginInstallation{ID: 2, Bindings: []PluginBinding{{
		Capability: PluginCapabilityOpenAIAPIKeyPolicy, Platform: PlatformOpenAI,
		AccountType: AccountTypeAPIKey, Enabled: true, RolloutPercent: 25,
	}}}
	manager.publishRuntimeLocked(oauth, &pluginRuntime{})
	manager.publishRuntimeLocked(policy, &pluginRuntime{})
	require.Equal(t, int64(1), manager.route.Load().pluginID)
	require.Equal(t, int64(2), manager.policyRoute.Load().pluginID)
	require.Equal(t, 25, manager.policyRoute.Load().rolloutPercent)
	manager.removeRuntimeLocked(2)
	require.Nil(t, manager.policyRoute.Load())
	require.Equal(t, int64(1), manager.route.Load().pluginID)
}

func TestSchedulingPolicyBindingDoesNotGrantOAuthCredentials(t *testing.T) {
	bindings := []PluginBinding{{Capability: PluginCapabilityOpenAIAPIKeyPolicy, Platform: PlatformOpenAI, AccountType: AccountTypeAPIKey, Enabled: true, RolloutPercent: 25}}
	require.True(t, hasEnabledAPIKeyPolicyBinding(bindings))
	require.False(t, hasEnabledOpenAIBinding(bindings))
	require.Equal(t, 25, bindingRolloutFor(bindings, PluginCapabilityOpenAIAPIKeyPolicy))
}

func TestPluginManagerOAuthReconcileDoesNotDrainSchedulingPolicy(t *testing.T) {
	oauth, policy := &pluginRuntime{}, &pluginRuntime{}
	manager := &PluginManager{runtimes: map[int64]*pluginRuntime{1: oauth, 2: policy}}
	manager.route.Store(&pluginRoute{pluginID: 1, runtime: oauth})
	manager.policyRoute.Store(&pluginRoute{pluginID: 2, runtime: policy})
	detached := manager.detachOAuthRuntime()
	require.Equal(t, []*pluginRuntime{oauth}, detached)
	require.Nil(t, manager.route.Load())
	require.Same(t, policy, manager.runtimes[2])
	require.Same(t, policy, manager.policyRoute.Load().runtime)
}

func TestPluginManagerPolicyDetachDoesNotDrainOAuth(t *testing.T) {
	oauth, policy := &pluginRuntime{}, &pluginRuntime{}
	manager := &PluginManager{runtimes: map[int64]*pluginRuntime{1: oauth, 2: policy}}
	manager.route.Store(&pluginRoute{pluginID: 1, runtime: oauth})
	manager.policyRoute.Store(&pluginRoute{pluginID: 2, runtime: policy})
	detached := manager.detachPolicyRuntime()
	require.Equal(t, []*pluginRuntime{policy}, detached)
	require.Nil(t, manager.policyRoute.Load())
	require.Same(t, oauth, manager.runtimes[1])
	require.Same(t, oauth, manager.route.Load().runtime)
}

func TestPluginManagerFindsOneEnabledPolicy(t *testing.T) {
	policyBinding := []PluginBinding{{Capability: PluginCapabilityOpenAIAPIKeyPolicy, Platform: PlatformOpenAI, AccountType: AccountTypeAPIKey, Enabled: true}}
	policy := &PluginInstallation{ID: 2, Bindings: policyBinding}
	found, err := findEnabledAPIKeyPolicy([]*PluginInstallation{{ID: 1}, policy})
	require.NoError(t, err)
	require.Same(t, policy, found)
	_, err = findEnabledAPIKeyPolicy([]*PluginInstallation{policy, {ID: 3, Bindings: policyBinding}})
	require.Error(t, err)
}

func TestPluginManagerPolicyReconcileLeavesOAuthRunningWhenPolicyDisabled(t *testing.T) {
	oauth := &pluginRuntime{done: make(chan struct{})}
	policy := &pluginRuntime{done: make(chan struct{})}
	manager := &PluginManager{
		repo:     &policyListRepository{},
		runtimes: map[int64]*pluginRuntime{1: oauth, 2: policy},
	}
	manager.route.Store(&pluginRoute{pluginID: 1, runtime: oauth})
	manager.policyRoute.Store(&pluginRoute{pluginID: 2, runtime: policy})
	require.NoError(t, manager.reconcilePolicyOnce(context.Background()))
	require.Nil(t, manager.policyRoute.Load())
	require.Same(t, oauth, manager.route.Load().runtime)
	require.Same(t, oauth, manager.runtimes[1])
}

func TestPluginManagerInvalidatesStalePolicyRouteBeforeRestart(t *testing.T) {
	manager := &PluginManager{}
	route := &pluginRoute{pluginID: 2, runtime: &pluginRuntime{}}
	manager.policyRoute.Store(route)
	manager.invalidatePolicyRoute(route)
	require.Nil(t, manager.policyRoute.Load())
}
