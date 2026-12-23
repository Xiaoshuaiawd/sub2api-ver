package service

import (
	"context"
	"strings"
	"testing"
)

type intelligenceLLMTestSettingRepo struct {
	values map[string]string
}

func (r *intelligenceLLMTestSettingRepo) Get(context.Context, string) (*Setting, error) {
	return nil, nil
}
func (r *intelligenceLLMTestSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if r.values == nil {
		return "", nil
	}
	return r.values[key], nil
}
func (r *intelligenceLLMTestSettingRepo) Set(_ context.Context, key, value string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	return nil
}
func (r *intelligenceLLMTestSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, nil
}
func (r *intelligenceLLMTestSettingRepo) SetMultiple(context.Context, map[string]string) error {
	return nil
}
func (r *intelligenceLLMTestSettingRepo) GetAll(context.Context) (map[string]string, error) {
	return nil, nil
}
func (r *intelligenceLLMTestSettingRepo) Delete(context.Context, string) error { return nil }

func TestIntelligenceLLMSettingsRoundTripPreservesKeyAndPrompt(t *testing.T) {
	t.Setenv("INTELLIGENCE_LLM_ENABLED", "true")
	t.Setenv("INTELLIGENCE_LLM_ENDPOINT", "http://127.0.0.1:8443/v1/responses")
	t.Setenv("INTELLIGENCE_LLM_API_KEY", "env-test-key")
	t.Setenv("INTELLIGENCE_LLM_MODEL", "gpt-6-luna")
	repo := &intelligenceLLMTestSettingRepo{}
	svc := NewSettingService(repo, nil)
	cfg, err := svc.GetIntelligenceLLMSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "env-test-key" || !strings.Contains(cfg.Prompt, "Ciallo") || !strings.Contains(cfg.Prompt, "检修员") {
		t.Fatalf("unexpected defaults: enabled=%v key=%q prompt-len=%d", cfg.Enabled, cfg.APIKey, len(cfg.Prompt))
	}
	cfg.TimeoutMS = 7000
	cfg.Prompt = "custom prompt"
	cfg.APIKey = "" // keep existing
	cfg.MultiTurnMode = "candidate"
	saved, err := svc.SetIntelligenceLLMSettings(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if saved.APIKey != "env-test-key" || saved.TimeoutMS != 7000 || saved.Prompt != "custom prompt" || saved.MultiTurnMode != "candidate" {
		t.Fatalf("unexpected saved: %+v", saved)
	}
	got, err := svc.GetIntelligenceLLMSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.APIKey != "env-test-key" || got.Prompt != "custom prompt" || got.TimeoutMS != 7000 || got.MultiTurnMode != "candidate" {
		t.Fatalf("unexpected reload: %+v", got)
	}
	effective := svc.GetIntelligenceLLMConfig(context.Background())
	if !effective.Enabled || effective.Endpoint != "http://127.0.0.1:8443/v1/responses" || effective.Prompt != "custom prompt" || effective.Timeout.Milliseconds() != 7000 {
		t.Fatalf("unexpected effective config: %+v", effective)
	}
}
