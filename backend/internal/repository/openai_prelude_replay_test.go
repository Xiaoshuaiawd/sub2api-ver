package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOpenAIPreludeReplayProvenance(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &gatewayCache{rdb: client}
	ctx := context.Background()
	const ttl = time.Hour
	require.NoError(t, cache.RememberResponsesPreludeText(ctx, "session", "original", "padded", ttl))
	matches, err := cache.MatchResponsesPreludeText(ctx, "session", []string{"original", "padded", "unknown"})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true, false}, matches)
	matches, err = cache.MatchResponsesPreludeText(ctx, "other-api-key-session", []string{"padded"})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, matches)

	// A later original text can have the same hash as an older padded value.
	// That ambiguity must preserve the incoming text.
	require.NoError(t, cache.RememberResponsesPreludeText(ctx, "session", "padded", "double-padded", ttl))
	matches, err = cache.MatchResponsesPreludeText(ctx, "session", []string{"padded", "double-padded"})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, matches)
	server.FastForward(ttl)
	matches, err = cache.MatchResponsesPreludeText(ctx, "session", []string{"double-padded"})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, matches)
}
