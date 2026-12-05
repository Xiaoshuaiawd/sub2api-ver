package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountIQPayloadPreservesOrdinaryProbeAndUsesQuestion(t *testing.T) {
	base := createOpenAITestPayload("test-model", true)
	applyAccountIQPayload(context.Background(), base, "responses", "test-model", true)
	require.Equal(t, createOpenAITestPayload("test-model", true), base)

	ctx := context.WithValue(context.Background(), accountIQContextKey{}, &accountIQRun{prompt: "What is 2 + 2?", effort: "high"})
	applyAccountIQPayload(ctx, base, "responses", "test-model", true)
	input := base["input"].([]map[string]any)
	require.Equal(t, "What is 2 + 2?", input[0]["content"].([]map[string]any)[0]["text"])
	require.Equal(t, false, base["store"])
	require.Equal(t, map[string]any{"effort": "high"}, base["reasoning"])
}

func TestAccountIQCaptureBoundsOutputAndSuppressesUpstreamErrors(t *testing.T) {
	run := &accountIQRun{cancel: func() {}}
	run.capture(TestEvent{Type: "test_start", Model: "mapped"})
	run.capture(TestEvent{Type: "content", Text: "4"})
	run.capture(TestEvent{Type: "error", Error: "token that must not reach the UI"})
	require.Equal(t, "mapped", run.sample.Model)
	require.Equal(t, "4", run.output.String())
	require.Equal(t, "上游测试请求失败", run.sample.Error)

	run = &accountIQRun{cancel: func() {}}
	run.capture(TestEvent{Type: "content", Text: string(make([]byte, accountIQMaxOutput+1))})
	require.Empty(t, run.output.String())
	require.NotEmpty(t, run.sample.Error)
}
