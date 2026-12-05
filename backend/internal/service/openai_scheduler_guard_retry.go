package service

// OpenAISchedulerGuardForAccount reports whether the guard applies to the
// selected upstream account, including in groups with mixed providers.
func (s *OpenAIGatewayService) OpenAISchedulerGuardForAccount(account *Account) bool {
	return account != nil && account.Platform == PlatformOpenAI && s.OpenAISchedulerGuardEnabled()
}
