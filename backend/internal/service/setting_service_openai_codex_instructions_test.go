package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSettingService_IsOpenAICodexInstructionsInjectionEnabled(t *testing.T) {
	t.Run("defaults to enabled when unset", func(t *testing.T) {
		resetGatewayForwardingSettingsCacheForTest(t)
		svc := NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{}}, &config.Config{})

		require.True(t, svc.IsOpenAICodexInstructionsInjectionEnabled(context.Background()))
	})

	t.Run("honors explicit false", func(t *testing.T) {
		resetGatewayForwardingSettingsCacheForTest(t)
		svc := NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
			SettingKeyEnableOpenAICodexInstructionsInjection: "false",
		}}, &config.Config{})

		require.False(t, svc.IsOpenAICodexInstructionsInjectionEnabled(context.Background()))
	})

	t.Run("honors explicit true", func(t *testing.T) {
		resetGatewayForwardingSettingsCacheForTest(t)
		svc := NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
			SettingKeyEnableOpenAICodexInstructionsInjection: "true",
		}}, &config.Config{})

		require.True(t, svc.IsOpenAICodexInstructionsInjectionEnabled(context.Background()))
	})
}

func TestOpenAIGatewayService_IsOpenAICodexInstructionsInjectionEnabled(t *testing.T) {
	var nilService *OpenAIGatewayService
	require.True(t, nilService.isOpenAICodexInstructionsInjectionEnabled(context.Background()))
	require.True(t, (&OpenAIGatewayService{}).isOpenAICodexInstructionsInjectionEnabled(context.Background()))

	resetGatewayForwardingSettingsCacheForTest(t)
	settings := NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
		SettingKeyEnableOpenAICodexInstructionsInjection: "false",
	}}, &config.Config{})
	svc := &OpenAIGatewayService{settingService: settings}
	require.False(t, svc.isOpenAICodexInstructionsInjectionEnabled(context.Background()))
}
