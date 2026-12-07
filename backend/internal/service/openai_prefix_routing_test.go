package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type prefixRoutingClaimCache struct {
	GatewayCache
	route  string
	claims int
}

func (c *prefixRoutingClaimCache) GetSharedPrefixSession(context.Context, string) (string, error) {
	return c.route, nil
}
func (c *prefixRoutingClaimCache) ClaimSharedPrefixSession(_ context.Context, _, route string, _ time.Duration) (string, error) {
	c.claims++
	if c.route == "" {
		c.route = route
	}
	return c.route, nil
}

func TestSharedPrefixRoutingKeepsWarmAndUnreadableSessions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account int64
		err     error
	}{
		{"warm existing session", 7, nil},
		{"primary Redis unavailable", 0, errors.New("Redis temporarily unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &prefixRoutingClaimCache{}
			svc := &OpenAIGatewayService{cache: cache}
			state := &openAISharedPrefixRouting{scope: "client", route: "candidate"}
			svc.activateSharedPrefixRouting(context.Background(), state, tc.account, tc.err)
			headers := http.Header{"Session_id": {"warm-identity"}}
			ctx := context.WithValue(context.Background(), openAISharedPrefixRoutingKey{}, state)
			applyOpenAISharedPrefixRoutingHeader(ctx, headers, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, 99, "gpt-6-luna")
			require.False(t, state.active)
			require.Zero(t, cache.claims)
			require.Equal(t, "warm-identity", headers.Get("session_id"))
		})
	}
}

func TestSharedPrefixRoutingConcurrentColdClaimsUseWinner(t *testing.T) {
	cache := &prefixRoutingClaimCache{}
	svc := &OpenAIGatewayService{cache: cache}
	first := &openAISharedPrefixRouting{scope: "same-client", route: "prefix-A"}
	second := &openAISharedPrefixRouting{scope: "same-client", route: "prefix-B"}
	svc.activateSharedPrefixRouting(context.Background(), first, 0, ErrStickySessionNotFound)
	svc.activateSharedPrefixRouting(context.Background(), second, 0, ErrStickySessionNotFound)
	require.True(t, first.active)
	require.True(t, second.active)
	require.Equal(t, first.route, second.route)
}
