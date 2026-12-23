package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const intelligenceLLMSettingKey = "intelligence_llm_config_v1"

var ErrInvalidIntelligenceLLMSettings = errors.New("invalid intelligence llm settings")

type IntelligenceLLMSettings struct {
	Enabled            bool   `json:"enabled"`
	Endpoint           string `json:"endpoint"`
	APIKey             string `json:"api_key,omitempty"`
	Model              string `json:"model"`
	TimeoutMS          int    `json:"timeout_ms"`
	ImageTimeoutMS     int    `json:"image_timeout_ms"`
	CacheTTLSeconds    int    `json:"cache_ttl_seconds"`
	SingleTurnMode     string `json:"single_turn_mode"`
	MultiTurnMode      string `json:"multi_turn_mode"`
	ShadowMode         bool   `json:"shadow_mode"`
	MaxInputRunes      int    `json:"max_input_runes"`
	MaxImages          int    `json:"max_images"`
	MaxImageBytes      int    `json:"max_image_bytes"`
	MaxOutputTokens    int    `json:"max_output_tokens"`
	Prompt             string `json:"prompt"`
	DisableStickyReuse bool   `json:"disable_sticky_reuse"`
}

func intelligenceLLMSettingsFromConfig(cfg IntelligenceLLMConfig) IntelligenceLLMSettings {
	cfg = cfg.normalized()
	return IntelligenceLLMSettings{
		Enabled:            cfg.Enabled,
		Endpoint:           cfg.Endpoint,
		APIKey:             cfg.APIKey,
		Model:              cfg.Model,
		TimeoutMS:          int(cfg.Timeout / time.Millisecond),
		ImageTimeoutMS:     int(cfg.ImageTimeout / time.Millisecond),
		CacheTTLSeconds:    int(cfg.CacheTTL / time.Second),
		SingleTurnMode:     cfg.SingleTurnMode,
		MultiTurnMode:      cfg.MultiTurnMode,
		ShadowMode:         cfg.ShadowMode,
		MaxInputRunes:      cfg.MaxInputRunes,
		MaxImages:          cfg.MaxImages,
		MaxImageBytes:      cfg.MaxImageBytes,
		MaxOutputTokens:    cfg.MaxOutputTokens,
		Prompt:             cfg.Prompt,
		DisableStickyReuse: cfg.DisableStickyReuse,
	}
}

func (s IntelligenceLLMSettings) toConfig() IntelligenceLLMConfig {
	return IntelligenceLLMConfig{
		Enabled:            s.Enabled,
		Endpoint:           strings.TrimSpace(s.Endpoint),
		APIKey:             strings.TrimSpace(s.APIKey),
		Model:              strings.TrimSpace(s.Model),
		Timeout:            time.Duration(s.TimeoutMS) * time.Millisecond,
		ImageTimeout:       time.Duration(s.ImageTimeoutMS) * time.Millisecond,
		CacheTTL:           time.Duration(s.CacheTTLSeconds) * time.Second,
		SingleTurnMode:     strings.ToLower(strings.TrimSpace(s.SingleTurnMode)),
		MultiTurnMode:      strings.ToLower(strings.TrimSpace(s.MultiTurnMode)),
		ShadowMode:         s.ShadowMode,
		MaxInputRunes:      s.MaxInputRunes,
		MaxImages:          s.MaxImages,
		MaxImageBytes:      s.MaxImageBytes,
		MaxOutputTokens:    s.MaxOutputTokens,
		Prompt:             s.Prompt,
		DisableStickyReuse: s.DisableStickyReuse,
	}.normalized()
}

func DefaultIntelligenceLLMSettings() IntelligenceLLMSettings {
	return intelligenceLLMSettingsFromConfig(intelligenceLLMConfigFromEnv())
}

func (s IntelligenceLLMSettings) normalizedAndValidated() (IntelligenceLLMSettings, error) {
	s.Endpoint = strings.TrimSpace(s.Endpoint)
	s.APIKey = strings.TrimSpace(s.APIKey)
	s.Model = strings.TrimSpace(s.Model)
	s.SingleTurnMode = strings.ToLower(strings.TrimSpace(s.SingleTurnMode))
	s.MultiTurnMode = strings.ToLower(strings.TrimSpace(s.MultiTurnMode))
	if s.SingleTurnMode == "" {
		s.SingleTurnMode = "candidate"
	}
	if s.MultiTurnMode == "" {
		s.MultiTurnMode = "candidate"
	}
	if s.Endpoint == "" {
		s.Endpoint = "http://127.0.0.1:8443/v1/responses"
	}
	if len(s.Endpoint) > 2048 {
		return s, fmt.Errorf("%w: endpoint is too long", ErrInvalidIntelligenceLLMSettings)
	}
	u, err := url.ParseRequestURI(s.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return s, fmt.Errorf("%w: endpoint must be an http(s) URL", ErrInvalidIntelligenceLLMSettings)
	}
	if s.Model == "" {
		s.Model = "gpt-6-luna"
	}
	if len(s.Model) > 128 {
		return s, fmt.Errorf("%w: model is too long", ErrInvalidIntelligenceLLMSettings)
	}
	if s.TimeoutMS < 100 || s.TimeoutMS > 60000 {
		return s, fmt.Errorf("%w: timeout_ms must be 100..60000", ErrInvalidIntelligenceLLMSettings)
	}
	if s.ImageTimeoutMS < 100 || s.ImageTimeoutMS > 120000 {
		return s, fmt.Errorf("%w: image_timeout_ms must be 100..120000", ErrInvalidIntelligenceLLMSettings)
	}
	if s.CacheTTLSeconds < 0 || s.CacheTTLSeconds > 604800 {
		return s, fmt.Errorf("%w: cache_ttl_seconds must be 0..604800", ErrInvalidIntelligenceLLMSettings)
	}
	if s.SingleTurnMode != "always" && s.SingleTurnMode != "candidate" && s.SingleTurnMode != "off" {
		return s, fmt.Errorf("%w: single_turn_mode must be always, candidate or off", ErrInvalidIntelligenceLLMSettings)
	}
	if s.MultiTurnMode != "all" && s.MultiTurnMode != "candidate" && s.MultiTurnMode != "off" {
		return s, fmt.Errorf("%w: multi_turn_mode must be all, candidate or off", ErrInvalidIntelligenceLLMSettings)
	}
	if s.MaxInputRunes < 100 || s.MaxInputRunes > 200000 {
		return s, fmt.Errorf("%w: max_input_runes must be 100..200000", ErrInvalidIntelligenceLLMSettings)
	}
	if s.MaxImages < 0 || s.MaxImages > 8 {
		return s, fmt.Errorf("%w: max_images must be 0..8", ErrInvalidIntelligenceLLMSettings)
	}
	if s.MaxImageBytes < 1024 || s.MaxImageBytes > 64<<20 {
		return s, fmt.Errorf("%w: max_image_bytes must be 1024..67108864", ErrInvalidIntelligenceLLMSettings)
	}
	if s.MaxOutputTokens < 32 || s.MaxOutputTokens > 4096 {
		return s, fmt.Errorf("%w: max_output_tokens must be 32..4096", ErrInvalidIntelligenceLLMSettings)
	}
	if strings.TrimSpace(s.Prompt) == "" {
		s.Prompt = IntelligenceLLMInstructions
	}
	if len(s.Prompt) > 200000 {
		return s, fmt.Errorf("%w: prompt is too long", ErrInvalidIntelligenceLLMSettings)
	}
	if s.APIKey != "" && len(s.APIKey) > 4096 {
		return s, fmt.Errorf("%w: api_key is too long", ErrInvalidIntelligenceLLMSettings)
	}
	return s, nil
}

func (s *SettingService) GetIntelligenceLLMSettings(ctx context.Context) (IntelligenceLLMSettings, error) {
	defaults := DefaultIntelligenceLLMSettings()
	if s == nil || s.settingRepo == nil {
		return defaults, nil
	}
	raw, err := s.settingRepo.GetValue(ctx, intelligenceLLMSettingKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return defaults, nil
	}
	settings := defaults
	settings.APIKey = ""
	settings.Prompt = ""
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return defaults, nil
	}
	if settings.Prompt == "" {
		settings.Prompt = defaults.Prompt
	}
	if settings.Endpoint == "" {
		settings.Endpoint = defaults.Endpoint
	}
	if settings.Model == "" {
		settings.Model = defaults.Model
	}
	if settings.TimeoutMS <= 0 {
		settings.TimeoutMS = defaults.TimeoutMS
	}
	if settings.ImageTimeoutMS <= 0 {
		settings.ImageTimeoutMS = defaults.ImageTimeoutMS
	}
	if settings.SingleTurnMode == "" {
		settings.SingleTurnMode = defaults.SingleTurnMode
	}
	if settings.MultiTurnMode == "" {
		settings.MultiTurnMode = defaults.MultiTurnMode
	}
	if settings.MaxInputRunes <= 0 {
		settings.MaxInputRunes = defaults.MaxInputRunes
	}
	if settings.MaxImages <= 0 && defaults.MaxImages > 0 {
		settings.MaxImages = defaults.MaxImages
	}
	if settings.MaxImageBytes <= 0 {
		settings.MaxImageBytes = defaults.MaxImageBytes
	}
	if settings.MaxOutputTokens <= 0 {
		settings.MaxOutputTokens = defaults.MaxOutputTokens
	}
	return settings, nil
}

func (s *SettingService) GetIntelligenceLLMConfig(ctx context.Context) IntelligenceLLMConfig {
	settings, err := s.GetIntelligenceLLMSettings(ctx)
	if err != nil {
		return intelligenceLLMConfigFromEnv().normalized()
	}
	return settings.toConfig()
}

func (s *SettingService) SetIntelligenceLLMSettings(ctx context.Context, settings IntelligenceLLMSettings) (IntelligenceLLMSettings, error) {
	if s == nil || s.settingRepo == nil {
		return settings, errors.New("settings repository unavailable")
	}
	current, _ := s.GetIntelligenceLLMSettings(ctx)
	if strings.TrimSpace(settings.APIKey) == "" {
		settings.APIKey = current.APIKey
	}
	if strings.TrimSpace(settings.Prompt) == "" {
		settings.Prompt = current.Prompt
	}
	normalized, err := settings.normalizedAndValidated()
	if err != nil {
		return settings, err
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return settings, err
	}
	if err := s.settingRepo.Set(ctx, intelligenceLLMSettingKey, string(raw)); err != nil {
		return settings, err
	}
	if s.onUpdate != nil {
		s.onUpdate()
	}
	ApplyIntelligenceLLMSettings(normalized)
	return normalized, nil
}

// ApplyIntelligenceLLMSettings updates the in-process classifier immediately
// after an admin save. Other replicas read the setting from the database on
// their next request.
func ApplyIntelligenceLLMSettings(settings IntelligenceLLMSettings) {
	GetIntelligenceLLMClassifier().ApplyConfig(settings.toConfig())
}

func MaskIntelligenceLLMAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "..." + key[len(key)-4:]
}
