package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
	"strings"
	"sync/atomic"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

const (
	policyPluginID      = "sub2api.intelligent-apikey"
	policyPluginVersion = "0.1.0"
)

type policyConfig struct {
	Mode            string  `json:"mode"`
	NearCostPercent float64 `json:"near_cost_percent"`
	SnapshotMS      int     `json:"snapshot_ms"`
}

type policyPlugin struct {
	pluginv1.UnimplementedTransportPluginServer
	config atomic.Pointer[policyConfig]
	calls  atomic.Int64
}

func newPolicyPlugin() *policyPlugin {
	plugin := &policyPlugin{}
	plugin.config.Store(&policyConfig{Mode: "shadow", NearCostPercent: 5, SnapshotMS: 5000})
	return plugin
}

func (p *policyPlugin) GetInfo(context.Context, *pluginv1.GetInfoRequest) (*pluginv1.GetInfoResponse, error) {
	return &pluginv1.GetInfoResponse{
		PluginId: policyPluginID, PluginVersion: policyPluginVersion,
		ProtocolVersion: pluginv1.ProtocolVersion, TransportApiVersion: pluginv1.TransportAPIVersion,
		Capabilities: []string{pluginv1.SchedulingPolicyCapability},
	}, nil
}

func (p *policyPlugin) Health(context.Context, *pluginv1.HealthRequest) (*pluginv1.HealthResponse, error) {
	status, _ := json.Marshal(map[string]any{"mode": p.config.Load().Mode, "batches": p.calls.Load()})
	return &pluginv1.HealthResponse{Healthy: true, Message: "调度策略就绪", StatusJson: string(status)}, nil
}

func parsePolicyConfig(raw []byte) (policyConfig, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte(`{}`)
	}
	var input struct {
		Mode            string   `json:"mode"`
		NearCostPercent *float64 `json:"near_cost_percent"`
		SnapshotMS      *int     `json:"snapshot_ms"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return policyConfig{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return policyConfig{}, errors.New("配置中包含多余内容")
	}
	config := policyConfig{Mode: strings.TrimSpace(input.Mode), NearCostPercent: 5, SnapshotMS: 5000}
	if config.Mode == "" {
		config.Mode = "shadow"
	}
	if config.Mode != "shadow" && config.Mode != "active" {
		return policyConfig{}, errors.New("mode 只能是 shadow 或 active")
	}
	if input.NearCostPercent != nil {
		config.NearCostPercent = *input.NearCostPercent
	}
	if input.SnapshotMS != nil {
		config.SnapshotMS = *input.SnapshotMS
	}
	if config.NearCostPercent < 0 || config.NearCostPercent > 50 || math.IsNaN(config.NearCostPercent) || math.IsInf(config.NearCostPercent, 0) {
		return policyConfig{}, errors.New("near_cost_percent 必须在 0 到 50 之间")
	}
	if config.SnapshotMS < 500 || config.SnapshotMS > 10000 {
		return policyConfig{}, errors.New("snapshot_ms 必须在 500 到 10000 毫秒之间")
	}
	return config, nil
}

func (p *policyPlugin) ValidateConfig(_ context.Context, request *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	if request == nil {
		return &pluginv1.ValidateConfigResponse{Message: "缺少配置"}, nil
	}
	config, err := parsePolicyConfig(request.ConfigJson)
	if err != nil {
		return &pluginv1.ValidateConfigResponse{Message: err.Error()}, nil
	}
	normalized, _ := json.Marshal(config)
	return &pluginv1.ValidateConfigResponse{Valid: true, NormalizedConfigJson: normalized}, nil
}

func (p *policyPlugin) ApplyConfig(_ context.Context, request *pluginv1.ApplyConfigRequest) (*pluginv1.ApplyConfigResponse, error) {
	if request == nil {
		return &pluginv1.ApplyConfigResponse{Message: "缺少配置"}, nil
	}
	config, err := parsePolicyConfig(request.ConfigJson)
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
	}
	p.config.Store(&config)
	return &pluginv1.ApplyConfigResponse{Applied: true, Message: "配置已生效"}, nil
}

func (p *policyPlugin) TestConfig(context.Context, *pluginv1.TestConfigRequest) (*pluginv1.TestConfigResponse, error) {
	return &pluginv1.TestConfigResponse{Success: true, Message: "调度策略可用"}, nil
}

func (p *policyPlugin) RankBatch(ctx context.Context, request *pluginv1.SchedulingBatchRequest) (*pluginv1.SchedulingBatchResponse, error) {
	if request == nil || len(request.Candidates) == 0 || len(request.Candidates) > 256 {
		return nil, errors.New("候选账号数量无效")
	}
	candidates := append([]pluginv1.SchedulingCandidate(nil), request.Candidates...)
	seen := make(map[int64]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate.AccountID <= 0 || math.IsNaN(candidate.CostMultiplier) || math.IsInf(candidate.CostMultiplier, 0) ||
			math.IsNaN(candidate.EstimatedUnitCost) || math.IsInf(candidate.EstimatedUnitCost, 0) || candidate.EstimatedUnitCost < 0 ||
			math.IsNaN(candidate.ErrorRate) || math.IsInf(candidate.ErrorRate, 0) ||
			math.IsNaN(candidate.LoadRate) || math.IsInf(candidate.LoadRate, 0) {
			return nil, errors.New("候选指标无效")
		}
		if _, duplicate := seen[candidate.AccountID]; duplicate {
			return nil, errors.New("候选账号重复")
		}
		seen[candidate.AccountID] = struct{}{}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	config := p.config.Load()
	if config.Mode == "active" {
		useUnitCost := false
		for _, candidate := range candidates {
			useUnitCost = useUnitCost || candidate.UnitCostKnown
		}
		costKnown := func(candidate pluginv1.SchedulingCandidate) bool {
			if useUnitCost {
				return candidate.UnitCostKnown
			}
			return candidate.CostKnown
		}
		cost := func(candidate pluginv1.SchedulingCandidate) float64 {
			if useUnitCost {
				return candidate.EstimatedUnitCost
			}
			return candidate.CostMultiplier
		}
		minCost := math.Inf(1)
		for _, candidate := range candidates {
			if costKnown(candidate) && cost(candidate) >= 0 && cost(candidate) < minCost {
				minCost = cost(candidate)
			}
		}
		near := func(candidate pluginv1.SchedulingCandidate) bool {
			return costKnown(candidate) && cost(candidate) <= minCost*(1+config.NearCostPercent/100)
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			a, b := candidates[i], candidates[j]
			if costKnown(a) != costKnown(b) {
				return costKnown(a)
			}
			if near(a) != near(b) {
				return near(a)
			}
			if near(a) && near(b) && a.TTFTP95Ms > 0 && b.TTFTP95Ms > 0 && a.TTFTP95Ms != b.TTFTP95Ms {
				return a.TTFTP95Ms < b.TTFTP95Ms
			}
			if cost(a) != cost(b) {
				return cost(a) < cost(b)
			}
			if a.LoadRate != b.LoadRate {
				return a.LoadRate < b.LoadRate
			}
			return a.AccountID < b.AccountID
		})
	}
	order := make([]int64, len(candidates))
	for i, candidate := range candidates {
		order[i] = candidate.AccountID
	}
	p.calls.Add(1)
	return &pluginv1.SchedulingBatchResponse{OrderedAccountIDs: order, ValidForMS: int64(config.SnapshotMS)}, nil
}

func main() { pluginv1.Serve(newPolicyPlugin()) }
