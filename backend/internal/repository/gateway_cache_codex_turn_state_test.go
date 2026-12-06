package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewayCacheReadsLegacyCodexTurnState(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	reader := &gatewayCache{rdb: client}
	ctx := context.Background()
	const key = "turn-scope"

	require.NoError(t, client.Set(ctx, legacyCodexTurnStatePrefix+key, "first", time.Minute).Err())
	state, err := reader.GetLegacyCodexTurnState(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "first", state)

	mr.FastForward(time.Minute)
	state, err = reader.GetLegacyCodexTurnState(ctx, key)
	require.NoError(t, err)
	require.Empty(t, state)
}
