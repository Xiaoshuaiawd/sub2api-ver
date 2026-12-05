package service

import (
	"context"
	"log/slog"
	"time"
)

// OpenAISchedulerGuardEnabled reports the locally reconciled plugin state.
func (m *PluginManager) OpenAISchedulerGuardEnabled() bool {
	return m != nil && m.schedulerGuardID.Load() > 0
}

func schedulerGuardInstallationEnabled(installation *PluginInstallation) bool {
	if installation == nil || installation.State != PluginStateEnabled || !installation.Manifest.IsOpenAISchedulerGuard() ||
		len(installation.Bindings) != 1 {
		return false
	}
	binding := installation.Bindings[0]
	return binding.Enabled && binding.Capability == PluginCapabilityOpenAISchedulerGuard &&
		binding.Platform == PlatformOpenAI && binding.AccountType == "all"
}

func (m *PluginManager) enableOpenAISchedulerGuard(ctx context.Context, installation *PluginInstallation) (*PluginInstallation, error) {
	if _, err := m.ensureLocalInstallation(ctx, installation); err != nil {
		return nil, err
	}
	if !schedulerGuardInstallationEnabled(installation) {
		capability := installation.Manifest.Capabilities[0]
		bindings := []PluginBinding{{
			Capability: capability.ID, Platform: capability.Platform, AccountType: capability.AccountType,
			Enabled: true, RolloutPercent: 100,
		}}
		now := time.Now()
		if err := m.repo.UpdateBindingsAndState(ctx, installation.ID, bindings, PluginStateEnabled, "", &now,
			installation.State, installation.BinarySHA256); err != nil {
			return nil, err
		}
	}
	m.schedulerGuardID.Store(installation.ID)
	return m.Get(ctx, installation.ID)
}

func (m *PluginManager) reconcileOpenAISchedulerGuard(ctx context.Context, installations []*PluginInstallation) {
	var enabled *PluginInstallation
	for _, installation := range installations {
		if !schedulerGuardInstallationEnabled(installation) || !EvaluatePluginCompatibility(installation.Manifest, m.hostInfo).Compatible {
			continue
		}
		if enabled != nil {
			m.schedulerGuardID.Store(0)
			slog.Warn("openai_scheduler_guard_duplicate_binding")
			return
		}
		enabled = installation
	}
	if enabled == nil {
		m.schedulerGuardID.Store(0)
		return
	}
	if _, err := m.ensureLocalInstallation(ctx, enabled); err != nil {
		m.schedulerGuardID.Store(0)
		slog.Warn("openai_scheduler_guard_package_unavailable", "plugin_id", enabled.ID, "error", err)
		return
	}
	m.schedulerGuardID.Store(enabled.ID)
}

func (m *PluginManager) updateStaticPluginStatus(installation *PluginInstallation) bool {
	switch {
	case installation.Manifest.IsOpenAISchedulerGuard():
		installation.RuntimeHealthy = schedulerGuardInstallationEnabled(installation) &&
			installation.Compatibility.Compatible && m.schedulerGuardID.Load() == installation.ID
		installation.RuntimeMessage = "OpenAI 调度保护未启用"
		if installation.RuntimeHealthy {
			installation.RuntimeMessage = "OpenAI 调度保护已启用"
		}
		return true
	case accountIQInstallationEnabled(installation) && installation.Compatibility.Compatible:
		installation.RuntimeHealthy = true
		installation.RuntimeMessage = "账号智商测试题库已启用"
		return true
	default:
		return false
	}
}
