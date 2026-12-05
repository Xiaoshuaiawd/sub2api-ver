package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponsesPreludeDelayVariesAcrossRange(t *testing.T) {
	var buckets [4]bool
	for range 128 {
		delay := openAIResponsesPreludeDelay()
		require.GreaterOrEqual(t, delay, time.Second)
		require.LessOrEqual(t, delay, 3*time.Second)
		bucket := min(int((delay-time.Second)/(500*time.Millisecond)), len(buckets)-1)
		buckets[bucket] = true
	}
	require.Equal(t, [4]bool{true, true, true, true}, buckets)
}

func TestOpenAIResponsesPreludePreservesHeartbeatFrames(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writer := &openAIResponsesPreludeWriter{ResponseWriter: c.Writer}
	const heartbeat = "event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n"
	for _, fragment := range []string{"event: keepalive\n", "data: {\"type\":\"keepalive\"}\n", "\n"} {
		written, err := writer.WriteString(fragment)
		require.NoError(t, err)
		require.Equal(t, len(fragment), written)
		RecordOpenAIStreamKeepaliveBytes(c, written)
	}
	require.Equal(t, heartbeat, rec.Body.String())
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
}

func TestOpenAIResponsesPreludePreservesDoneSentinel(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writer := &openAIResponsesPreludeWriter{ResponseWriter: c.Writer}
	const done = "data: [DONE]\n\n"
	_, err := writer.WriteString(done)
	require.NoError(t, err)
	writer.finish()
	require.Equal(t, done, rec.Body.String())
}
