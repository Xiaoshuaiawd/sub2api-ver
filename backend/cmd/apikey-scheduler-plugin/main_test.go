package main

import (
	"context"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
)

func TestPolicyPluginShadowAndActiveModes(t *testing.T) {
	plugin := newPolicyPlugin()
	request := &pluginv1.SchedulingBatchRequest{Candidates: []pluginv1.SchedulingCandidate{
		{AccountID: 1, CostKnown: true, CostMultiplier: 0.25, TTFTP95Ms: 4000},
		{AccountID: 2, CostKnown: true, CostMultiplier: 0.26, TTFTP95Ms: 500},
	}}
	shadow, err := plugin.RankBatch(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, []int64{1, 2}, shadow.OrderedAccountIDs)

	validation, err := plugin.ValidateConfig(context.Background(), &pluginv1.ValidateConfigRequest{ConfigJson: []byte(`{"mode":"active","near_cost_percent":5}`)})
	require.NoError(t, err)
	require.True(t, validation.Valid)
	applied, err := plugin.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: validation.NormalizedConfigJson})
	require.NoError(t, err)
	require.True(t, applied.Applied)
	active, err := plugin.RankBatch(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, []int64{2, 1}, active.OrderedAccountIDs)
}

func TestPolicyPluginRejectsInvalidConfigurationAndCandidates(t *testing.T) {
	plugin := newPolicyPlugin()
	validation, err := plugin.ValidateConfig(context.Background(), &pluginv1.ValidateConfigRequest{ConfigJson: []byte(`{"mode":"active","near_cost_percent":99}`)})
	require.NoError(t, err)
	require.False(t, validation.Valid)
	_, err = plugin.RankBatch(context.Background(), &pluginv1.SchedulingBatchRequest{Candidates: []pluginv1.SchedulingCandidate{{AccountID: 1}, {AccountID: 1}}})
	require.Error(t, err)
}

func TestPolicyPluginUsesMappedModelUnitCostWhenKnown(t *testing.T) {
	plugin := newPolicyPlugin()
	_, err := plugin.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: []byte(`{"mode":"active","near_cost_percent":0}`)})
	require.NoError(t, err)
	result, err := plugin.RankBatch(context.Background(), &pluginv1.SchedulingBatchRequest{Candidates: []pluginv1.SchedulingCandidate{
		{AccountID: 1, CostKnown: true, CostMultiplier: 0.25, UnitCostKnown: true, EstimatedUnitCost: 2.5},
		{AccountID: 2, CostKnown: true, CostMultiplier: 0.8, UnitCostKnown: true, EstimatedUnitCost: 0.8},
	}})
	require.NoError(t, err)
	require.Equal(t, []int64{2, 1}, result.OrderedAccountIDs)
}

func TestPolicyPluginSnapshotIntervalIsConfigurable(t *testing.T) {
	plugin := newPolicyPlugin()
	applied, err := plugin.ApplyConfig(context.Background(), &pluginv1.ApplyConfigRequest{ConfigJson: []byte(`{"mode":"active","snapshot_ms":1200}`)})
	require.NoError(t, err)
	require.True(t, applied.Applied)
	result, err := plugin.RankBatch(context.Background(), &pluginv1.SchedulingBatchRequest{Candidates: []pluginv1.SchedulingCandidate{{AccountID: 1}}})
	require.NoError(t, err)
	require.Equal(t, int64(1200), result.ValidForMS)
}
