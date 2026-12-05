package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAISchedulerGuardPreservesExclusionsAcrossPasses(t *testing.T) {
	requestExcluded := map[int64]struct{}{3: {}}
	pool := openAISchedulerGuardPool{cooling: []int64{1}, recovering: []int64{2}}
	healthy := pool.exclude(requestExcluded, false)
	recovery := pool.exclude(requestExcluded, true)
	require.Equal(t, map[int64]struct{}{1: {}, 2: {}, 3: {}}, healthy)
	require.Equal(t, map[int64]struct{}{1: {}, 3: {}}, recovery)
	require.Equal(t, map[int64]struct{}{3: {}}, requestExcluded)
}

func TestOpenAISchedulerGuardCountsActualOutput(t *testing.T) {
	require.False(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.created"}`, ""))
	require.False(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.output_text.delta","delta":" "}`, ""))
	require.True(t, openAIResponsesPayloadHasGuardOutput(`{"type":"response.output_text.delta","delta":"Hello"}`, ""))
	require.False(t, openAIChatPayloadHasGuardOutput(`{"choices":[{"delta":{"role":"assistant","content":" "}}]}`))
	require.True(t, openAIChatPayloadHasGuardOutput(`{"choices":[{"delta":{"content":"Hello"}}]}`))
}
