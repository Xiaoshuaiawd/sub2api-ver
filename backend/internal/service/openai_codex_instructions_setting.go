package service

import "context"

// isOpenAICodexInstructionsInjectionEnabled 返回是否自动补全官方 Codex 提示词。
// 缺少 SettingService（仅测试或误配可达）时保持默认开启，避免静默改变行为。
func (s *OpenAIGatewayService) isOpenAICodexInstructionsInjectionEnabled(ctx context.Context) bool {
	if s == nil || s.settingService == nil {
		return true
	}
	return s.settingService.IsOpenAICodexInstructionsInjectionEnabled(ctx)
}
