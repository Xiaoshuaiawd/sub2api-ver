package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountIQReasoningUsesMappedModelMetadata(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"custom-alias": "upstream-model"},
		},
	}
	account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
		Models: map[string]UpstreamModelMetadata{
			"upstream-model": {
				SupportedReasoningLevels: []string{"low", "extra-high"},
				DefaultReasoningLevel:    "extra-high",
			},
		},
	})
	result := (&AccountTestService{}).AccountIQReasoning(context.Background(), account, "custom-alias")
	require.Equal(t, []string{"low", "xhigh"}, result.SupportedReasoningLevels)
	require.Equal(t, "xhigh", result.DefaultReasoningLevel)
}

func TestAccountIQReasoningClaudeDefaultsAndUnsupportedModels(t *testing.T) {
	service := &AccountTestService{}
	account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	result := service.AccountIQReasoning(context.Background(), account, "claude-opus-5-5")
	require.Contains(t, result.SupportedReasoningLevels, "medium")
	require.Equal(t, "medium", result.DefaultReasoningLevel)

	result = service.AccountIQReasoning(context.Background(), account, "claude-haiku-4-5")
	require.Empty(t, result.SupportedReasoningLevels)
	require.Empty(t, result.DefaultReasoningLevel)
}
