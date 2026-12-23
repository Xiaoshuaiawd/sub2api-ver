package admin

import (
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) GetIntelligenceLLMSettings(c *gin.Context) {
	settings, err := h.settingService.GetIntelligenceLLMSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, intelligenceLLMSettingsResponse(settings))
}

func (h *SettingHandler) UpdateIntelligenceLLMSettings(c *gin.Context) {
	var req service.IntelligenceLLMSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid intelligence llm settings")
		return
	}
	saved, err := h.settingService.SetIntelligenceLLMSettings(c.Request.Context(), req)
	if err != nil {
		if errors.Is(err, service.ErrInvalidIntelligenceLLMSettings) {
			response.BadRequest(c, err.Error())
			return
		}
		response.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	response.Success(c, intelligenceLLMSettingsResponse(saved))
}

func intelligenceLLMSettingsResponse(settings service.IntelligenceLLMSettings) gin.H {
	return gin.H{
		"enabled":              settings.Enabled,
		"endpoint":             settings.Endpoint,
		"api_key_configured":   settings.APIKey != "",
		"api_key_preview":      service.MaskIntelligenceLLMAPIKey(settings.APIKey),
		"model":                settings.Model,
		"timeout_ms":           settings.TimeoutMS,
		"image_timeout_ms":     settings.ImageTimeoutMS,
		"cache_ttl_seconds":    settings.CacheTTLSeconds,
		"single_turn_mode":     settings.SingleTurnMode,
		"multi_turn_mode":      settings.MultiTurnMode,
		"shadow_mode":          settings.ShadowMode,
		"max_input_runes":      settings.MaxInputRunes,
		"max_images":           settings.MaxImages,
		"max_image_bytes":      settings.MaxImageBytes,
		"max_output_tokens":    settings.MaxOutputTokens,
		"prompt":               settings.Prompt,
		"default_prompt":       service.IntelligenceLLMInstructions,
		"disable_sticky_reuse": settings.DisableStickyReuse,
	}
}

func (h *SettingHandler) GetIntelligenceLLMMetrics(c *gin.Context) {
	response.Success(c, service.GetIntelligenceLLMMetricsSnapshot())
}
