//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMappedTargetBypassesChannelPricingRestriction(t *testing.T) {
	const source = "gpt-6.1-sol"
	const target = "gpt-6-luna"
	const groupID = int64(10)

	newChannel := func(billingSource string, allowed ...string) Channel {
		return Channel{
			ID:                 1,
			Status:             StatusActive,
			GroupIDs:           []int64{groupID},
			RestrictModels:     true,
			BillingModelSource: billingSource,
			ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: allowed}},
			ModelMapping:       map[string]map[string]string{PlatformOpenAI: {source: target}},
		}
	}

	for _, billingSource := range []string{BillingModelSourceChannelMapped, BillingModelSourceRequested} {
		t.Run(billingSource, func(t *testing.T) {
			channelSvc := newTestChannelService(makeStandardRepo(newChannel(billingSource, source), map[int64]string{groupID: PlatformOpenAI}))
			gateway := &GatewayService{channelService: channelSvc}
			openai := &OpenAIGatewayService{channelService: channelSvc}

			mappedCtx := WithAccountModelMapping(context.Background(), source, target)
			directCtx := WithAccountModelMapping(context.Background(), target, target)

			require.False(t, openai.checkChannelPricingRestriction(mappedCtx, ptrInt64(groupID), target),
				"allowed source mapping must exempt mapped target from channel restriction")
			require.False(t, gateway.checkChannelPricingRestriction(mappedCtx, ptrInt64(groupID), target))
			require.True(t, openai.checkChannelPricingRestriction(directCtx, ptrInt64(groupID), target),
				"direct request for the target must remain restricted")
			require.True(t, gateway.checkChannelPricingRestriction(directCtx, ptrInt64(groupID), target))
		})
	}

	t.Run("source_restricted_too", func(t *testing.T) {
		channelSvc := newTestChannelService(makeStandardRepo(newChannel(BillingModelSourceChannelMapped, "other-model"), map[int64]string{groupID: PlatformOpenAI}))
		openai := &OpenAIGatewayService{channelService: channelSvc}
		mappedCtx := WithAccountModelMapping(context.Background(), source, target)
		require.True(t, openai.checkChannelPricingRestriction(mappedCtx, ptrInt64(groupID), target),
			"mapping bypass requires the source model itself to be allowed")
	})
}

func TestMappedTargetBypassesUpstreamChannelRestriction(t *testing.T) {
	const source = "gpt-6.1-sol"
	const target = "gpt-6-luna"
	const groupID = int64(10)

	channel := Channel{
		ID:                 1,
		Status:             StatusActive,
		GroupIDs:           []int64{groupID},
		RestrictModels:     true,
		BillingModelSource: BillingModelSourceUpstream,
		ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{source}}},
		ModelMapping:       map[string]map[string]string{PlatformOpenAI: {source: target}},
	}
	channelSvc := newTestChannelService(makeStandardRepo(channel, map[int64]string{groupID: PlatformOpenAI}))
	gateway := &GatewayService{channelService: channelSvc}
	openai := &OpenAIGatewayService{channelService: channelSvc}
	account := &Account{
		ID:          7,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{},
	}

	mappedCtx := WithAccountModelMapping(context.Background(), source, target)
	directCtx := WithAccountModelMapping(context.Background(), target, target)
	require.False(t, openai.isUpstreamModelRestrictedByChannel(mappedCtx, groupID, account, target, false))
	require.True(t, openai.isUpstreamModelRestrictedByChannel(directCtx, groupID, account, target, false))
	require.False(t, gateway.isUpstreamModelRestrictedByChannel(mappedCtx, groupID, account, target))
	require.True(t, gateway.isUpstreamModelRestrictedByChannel(directCtx, groupID, account, target))
}

func TestMappedTargetUsesSourceAccountWhitelist(t *testing.T) {
	const source = "gpt-6.1-sol"
	const target = "gpt-6-luna"

	account := &Account{
		ID:       7,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{source: source},
		},
	}

	require.False(t, supportsOpenAIRequestModel(account, target, false))
	require.True(t, supportsOpenAIRequestModel(account, source, false))

	mappedCtx := WithAccountModelMapping(context.Background(), source, target)
	require.True(t, supportsOpenAIRequestModelWithContext(mappedCtx, account, target, false),
		"mapped target must be allowed when the source model is whitelisted")

	directCtx := WithAccountModelMapping(context.Background(), target, target)
	require.False(t, supportsOpenAIRequestModelWithContext(directCtx, account, target, false),
		"direct request for the unlisted target must remain rejected")

	unlistedSourceCtx := WithAccountModelMapping(context.Background(), "gpt-6.1-unknown", target)
	require.False(t, supportsOpenAIRequestModelWithContext(unlistedSourceCtx, account, target, false),
		"mapping bypass requires the source model itself to be whitelisted")
}
