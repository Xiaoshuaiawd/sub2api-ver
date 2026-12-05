package service

import (
	"context"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
)

type AccountIQReasoning struct {
	SupportedReasoningLevels []string `json:"supported_reasoning_levels"`
	DefaultReasoningLevel    string   `json:"default_reasoning_level"`
}

func (s *AccountTestService) AccountIQReasoning(ctx context.Context, account *Account, modelID string) AccountIQReasoning {
	empty := AccountIQReasoning{SupportedReasoningLevels: []string{}}
	if account == nil || (!account.IsOpenAI() && !account.IsAnthropic()) {
		return empty
	}

	target := modelID
	if account.IsOpenAI() {
		target = resolveOpenAIAccountTestModel(account, modelID)
		if isOpenAIImageModel(target) {
			return empty
		}
		if gateway := s.openaiGatewayService; gateway != nil {
			var response *OpenAIModelsResponse
			var err error
			if account.IsOpenAIOAuthLike() {
				version := CodexCanonicalClientVersion()
				if gateway.settingService != nil {
					version = gateway.settingService.GetOpenAICodexClientVersion(ctx)
				}
				response, err = gateway.FetchCodexModelsManifest(ctx, account, version, "")
			} else {
				response, err = gateway.FetchOpenAIModelsList(ctx, account)
			}
			if err == nil && response != nil {
				_, metadata, parseErr := extractUpstreamModelCatalog(response.Body, false)
				if parseErr == nil {
					if result, known := accountIQReasoningFromMetadata(metadata[target]); known {
						return result
					}
				}
			}
		}
	} else if account.Type == AccountTypeAPIKey {
		target = account.GetMappedModel(modelID)
	}

	metadata, found := account.GetUpstreamModelMetadata(target)
	if account.IsAnthropic() {
		levels := claude.EffortLevelsForModel(target)
		if len(levels) == 0 || (metadata.Reasoning != nil && !*metadata.Reasoning) {
			return empty
		}
		if advertised := normalizeReasoningLevels(metadata.SupportedReasoningLevels); len(advertised) > 0 {
			levels = slices.DeleteFunc(levels, func(level string) bool { return !slices.Contains(advertised, level) })
			if len(levels) == 0 {
				return empty
			}
		}
		preferred := normalizeReasoningLevel(metadata.DefaultReasoningLevel)
		if preferred == "" {
			preferred = "medium"
		}
		return newAccountIQReasoning(levels, preferred)
	}
	if found {
		if result, known := accountIQReasoningFromMetadata(metadata); known {
			return result
		}
	}

	descriptor := newConfiguredCodexModelDescriptor(target)
	levels := make([]string, 0, len(descriptor.SupportedReasoningLevels))
	for _, level := range descriptor.SupportedReasoningLevels {
		levels = append(levels, level.Effort)
	}
	// The generic descriptor uses "none" for unknown models. Omit the request field in that case.
	if len(levels) == 0 || (len(levels) == 1 && levels[0] == "none") {
		return empty
	}
	preferred := ""
	if descriptor.DefaultReasoningLevel != nil {
		preferred = *descriptor.DefaultReasoningLevel
	}
	return newAccountIQReasoning(levels, preferred)
}

func accountIQReasoningFromMetadata(metadata UpstreamModelMetadata) (AccountIQReasoning, bool) {
	if metadata.Reasoning != nil && !*metadata.Reasoning {
		return AccountIQReasoning{SupportedReasoningLevels: []string{}}, true
	}
	levels := normalizeReasoningLevels(metadata.SupportedReasoningLevels)
	if len(levels) == 0 {
		return AccountIQReasoning{}, false
	}
	return newAccountIQReasoning(levels, normalizeReasoningLevel(metadata.DefaultReasoningLevel)), true
}

func newAccountIQReasoning(levels []string, preferred string) AccountIQReasoning {
	if !slices.Contains(levels, preferred) {
		preferred = levels[0]
	}
	return AccountIQReasoning{SupportedReasoningLevels: levels, DefaultReasoningLevel: preferred}
}
