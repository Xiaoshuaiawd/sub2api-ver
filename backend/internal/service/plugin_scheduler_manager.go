package service

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func findEnabledAPIKeyPolicy(installations []*PluginInstallation) (*PluginInstallation, error) {
	var enabled *PluginInstallation
	for _, installation := range installations {
		if installation == nil || !hasEnabledAPIKeyPolicyBinding(installation.Bindings) {
			continue
		}
		if enabled != nil {
			return nil, errors.New("检测到多个 OpenAI APIKEY 调度插件同时启用")
		}
		enabled = installation
	}
	return enabled, nil
}

// detachPolicyRuntime is called with no policy binding. The OAuth route can
// share a process with the policy capability, so only its own route is cleared.
func (m *PluginManager) detachPolicyRuntime() []*pluginRuntime {
	m.mu.Lock()
	defer m.mu.Unlock()
	route := m.policyRoute.Load()
	m.policyRoute.Store(nil)
	if route == nil || route.runtime == nil {
		return nil
	}
	if oauth := m.route.Load(); oauth != nil && oauth.runtime == route.runtime {
		return nil
	}
	delete(m.runtimes, route.pluginID)
	route.runtime.draining.Store(true)
	return []*pluginRuntime{route.runtime}
}

func (m *PluginManager) invalidatePolicyRoute(route *pluginRoute) {
	if m != nil && route != nil {
		m.policyRoute.CompareAndSwap(route, nil)
	}
}

// reconcilePolicyOnce is independent from the OAuth transport route. A broken
// policy must never block normal account selection or the OAuth plugin.
func (m *PluginManager) reconcilePolicyOnce(ctx context.Context) error {
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	installations, err := m.repo.List(ctx)
	if err != nil {
		return fmt.Errorf("读取调度插件状态: %w", err)
	}
	enabled, err := findEnabledAPIKeyPolicy(installations)
	if err != nil {
		return err
	}
	if enabled == nil {
		for _, runtime := range m.detachPolicyRuntime() {
			runtime.drain(10 * time.Second)
		}
		return nil
	}
	rollout := bindingRolloutFor(enabled.Bindings, PluginCapabilityOpenAIAPIKeyPolicy)
	current := m.policyRoute.Load()
	if current != nil && current.pluginID == enabled.ID && current.runtime != nil &&
		current.runtime.client != nil && !current.runtime.client.Exited() &&
		current.rolloutPercent == rollout &&
		current.runtime.installation.BinarySHA256 == enabled.BinarySHA256 &&
		current.runtime.installation.ConfigEncrypted == enabled.ConfigEncrypted {
		healthCtx, cancel := context.WithTimeout(ctx, pluginHealthTimeout)
		healthErr := current.runtime.checkHealth(healthCtx)
		cancel()
		if healthErr == nil {
			if enabled.State == PluginStateError || (enabled.State == PluginStateStarting && m.startingStateExpired(enabled)) {
				return m.repo.MarkRuntimeHealthy(ctx, enabled.ID, enabled.BinarySHA256, enabled.ConfigEncrypted)
			}
			return nil
		}
	}
	m.invalidatePolicyRoute(current)
	if enabled.State == PluginStateStarting && !m.startingStateExpired(enabled) {
		return nil
	}
	local, err := m.ensureLocalInstallation(ctx, enabled)
	if err != nil {
		return err
	}
	runtime, err := m.prepareRuntime(ctx, local, true)
	if err != nil {
		return err
	}
	latest, err := m.repo.GetByID(ctx, enabled.ID)
	if err != nil {
		runtime.kill()
		return err
	}
	if !hasEnabledAPIKeyPolicyBinding(latest.Bindings) || latest.BinarySHA256 != enabled.BinarySHA256 ||
		latest.ConfigEncrypted != enabled.ConfigEncrypted ||
		bindingRolloutFor(latest.Bindings, PluginCapabilityOpenAIAPIKeyPolicy) != rollout {
		runtime.kill()
		return nil
	}
	if latest.State == PluginStateStarting && !m.startingStateExpired(latest) {
		runtime.kill()
		return nil
	}
	if err := m.repo.MarkRuntimeHealthy(ctx, enabled.ID, enabled.BinarySHA256, enabled.ConfigEncrypted); err != nil {
		runtime.kill()
		if errors.Is(err, ErrPluginStateChanged) {
			return nil
		}
		return err
	}
	m.mu.Lock()
	previous := m.policyRoute.Load()
	m.publishRuntimeLocked(local, runtime)
	m.mu.Unlock()
	if previous != nil && previous.runtime != nil && previous.runtime != runtime {
		previous.runtime.drain(10 * time.Second)
	}
	return nil
}
