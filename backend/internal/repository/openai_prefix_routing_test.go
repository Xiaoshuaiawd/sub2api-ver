package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestSharedPrefixSessionAliasRefreshesWithoutReplacing(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	ctx := context.Background()
	route, err := cache.ClaimSharedPrefixSession(ctx, "api1-group2-session3", "route-A", time.Minute)
	require.NoError(t, err)
	require.Equal(t, "route-A", route)
	server.FastForward(40 * time.Second)
	_, err = cache.ClaimSharedPrefixSession(ctx, "api1-group2-session3", "route-A", time.Minute)
	require.NoError(t, err)
	route, err = cache.ClaimSharedPrefixSession(ctx, "api1-group2-session3", "route-B", time.Minute)
	require.NoError(t, err)
	require.Equal(t, "route-A", route)
	server.FastForward(40 * time.Second)
	value, err := cache.GetSharedPrefixSession(ctx, "api1-group2-session3")
	require.NoError(t, err)
	require.Equal(t, "route-A", value)
	value, err = cache.GetSharedPrefixSession(ctx, "api2-group2-session3")
	require.NoError(t, err)
	require.Empty(t, value)
}
