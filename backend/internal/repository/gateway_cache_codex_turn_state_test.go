package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewayCacheOpenAICodexPreludeTurnState(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	writer := &gatewayCache{rdb: client}
	reader := &gatewayCache{rdb: client}
	ctx := context.Background()
	const key = "turn-scope"

	require.NoError(t, writer.BindOpenAICodexPreludeTurnState(ctx, key, "first", time.Minute))
	require.NoError(t, writer.BindOpenAICodexPreludeTurnState(ctx, key, "second", time.Hour))
	state, err := reader.GetOpenAICodexPreludeTurnState(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "first", state)

	mr.FastForward(time.Minute)
	state, err = reader.GetOpenAICodexPreludeTurnState(ctx, key)
	require.NoError(t, err)
	require.Empty(t, state)
}
