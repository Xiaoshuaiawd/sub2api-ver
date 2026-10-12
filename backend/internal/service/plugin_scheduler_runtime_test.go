//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
)

type policyClientStub struct{ calls int }

func (s *policyClientStub) RankBatch(_ context.Context, req *pluginv1.SchedulingBatchRequest) (*pluginv1.SchedulingBatchResponse, error) {
	s.calls++
	return &pluginv1.SchedulingBatchResponse{OrderedAccountIDs: []int64{req.Candidates[0].AccountID}, ValidForMS: 5000}, nil
}

func TestPluginRuntimeRanksSchedulingCandidates(t *testing.T) {
	stub := &policyClientStub{}
	runtime := &pluginRuntime{policy: stub}
	result, err := runtime.rankSchedulingCandidates(context.Background(), &pluginv1.SchedulingBatchRequest{
		Candidates: []pluginv1.SchedulingCandidate{{AccountID: 17}},
	})
	require.NoError(t, err)
	require.Equal(t, []int64{17}, result.OrderedAccountIDs)
	require.Equal(t, 1, stub.calls)
}

type failingPolicyClient struct{}

func (failingPolicyClient) RankBatch(context.Context, *pluginv1.SchedulingBatchRequest) (*pluginv1.SchedulingBatchResponse, error) {
	return nil, errors.New("unimplemented")
}

func TestPluginRuntimeRejectsMissingDeclaredSchedulingService(t *testing.T) {
	manifest := PluginManifest{Capabilities: []PluginCapability{{ID: PluginCapabilityOpenAIAPIKeyPolicy}}}
	info := &pluginv1.GetInfoResponse{Capabilities: []string{PluginCapabilityOpenAIAPIKeyPolicy}}
	require.Error(t, validateSchedulingPolicyRuntime(context.Background(), manifest, info, &pluginRuntime{policy: failingPolicyClient{}}))
	require.Error(t, validateSchedulingPolicyRuntime(context.Background(), manifest, &pluginv1.GetInfoResponse{}, &pluginRuntime{policy: &policyClientStub{}}))
	require.NoError(t, validateSchedulingPolicyRuntime(context.Background(), manifest, info, &pluginRuntime{policy: &policyClientStub{}}))
}
