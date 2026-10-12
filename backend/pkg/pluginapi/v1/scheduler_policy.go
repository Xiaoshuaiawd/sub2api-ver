package pluginv1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	SchedulingPolicyCapability = "openai.apikey.routing_policy.v1"
	schedulingPolicyMethod     = "/sub2api.plugin.v1.SchedulingPolicy/RankBatch"
	schedulingPolicyMaxBytes   = 1 << 20
)

// SchedulingCandidate is deliberately credential-free. Never add API keys,
// base URLs, request bodies, or customer content to this plugin contract.
type SchedulingCandidate struct {
	AccountID         int64   `json:"account_id"`
	Priority          int     `json:"priority"`
	CostMultiplier    float64 `json:"cost_multiplier"`
	CostKnown         bool    `json:"cost_known"`
	EstimatedUnitCost float64 `json:"estimated_unit_cost"`
	UnitCostKnown     bool    `json:"unit_cost_known"`
	Samples           int     `json:"samples"`
	ErrorRate         float64 `json:"error_rate"`
	TTFTP95Ms         int     `json:"ttft_p95_ms"`
	LoadRate          float64 `json:"load_rate"`
}

type SchedulingBatchRequest struct {
	GroupID    int64                 `json:"group_id"`
	Model      string                `json:"model"`
	Endpoint   string                `json:"endpoint"`
	Candidates []SchedulingCandidate `json:"candidates"`
}

type SchedulingBatchResponse struct {
	OrderedAccountIDs []int64 `json:"ordered_account_ids"`
	ValidForMS        int64   `json:"valid_for_ms"`
}

type SchedulingPolicyServer interface {
	RankBatch(context.Context, *SchedulingBatchRequest) (*SchedulingBatchResponse, error)
}

type SchedulingPolicyClient interface {
	RankBatch(context.Context, *SchedulingBatchRequest) (*SchedulingBatchResponse, error)
}

type schedulingPolicyClient struct{ conn grpc.ClientConnInterface }

func NewSchedulingPolicyClient(conn grpc.ClientConnInterface) SchedulingPolicyClient {
	return &schedulingPolicyClient{conn: conn}
}

func (c *schedulingPolicyClient) RankBatch(ctx context.Context, request *SchedulingBatchRequest) (*SchedulingBatchResponse, error) {
	if c == nil || c.conn == nil || request == nil {
		return nil, errors.New("调度插件请求不可用")
	}
	data, err := json.Marshal(request)
	if err != nil || len(data) > schedulingPolicyMaxBytes {
		return nil, errors.New("调度插件请求无效或过大")
	}
	var response wrapperspb.BytesValue
	if err := c.conn.Invoke(ctx, schedulingPolicyMethod, wrapperspb.Bytes(data), &response); err != nil {
		return nil, err
	}
	if len(response.Value) > schedulingPolicyMaxBytes {
		return nil, errors.New("调度插件响应过大")
	}
	var decoded SchedulingBatchResponse
	decoder := json.NewDecoder(bytes.NewReader(response.Value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("调度插件响应包含多余内容")
	}
	return &decoded, nil
}

func RegisterSchedulingPolicyServer(registrar grpc.ServiceRegistrar, server SchedulingPolicyServer) {
	registrar.RegisterService(&grpc.ServiceDesc{
		ServiceName: "sub2api.plugin.v1.SchedulingPolicy",
		HandlerType: (*SchedulingPolicyServer)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "RankBatch", Handler: schedulingPolicyRankBatchHandler}},
	}, server)
}

func schedulingPolicyRankBatchHandler(server any, ctx context.Context, decode func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	input := new(wrapperspb.BytesValue)
	if err := decode(input); err != nil {
		return nil, err
	}
	invoke := func(ctx context.Context, _ any) (any, error) {
		if len(input.Value) > schedulingPolicyMaxBytes {
			return nil, errors.New("调度插件请求过大")
		}
		var request SchedulingBatchRequest
		if err := json.Unmarshal(input.Value, &request); err != nil {
			return nil, err
		}
		response, err := server.(SchedulingPolicyServer).RankBatch(ctx, &request)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(response)
		if err != nil || len(data) > schedulingPolicyMaxBytes {
			return nil, errors.New("调度插件响应无效或过大")
		}
		return wrapperspb.Bytes(data), nil
	}
	if interceptor == nil {
		return invoke(ctx, input)
	}
	info := &grpc.UnaryServerInfo{Server: server, FullMethod: schedulingPolicyMethod}
	return interceptor(ctx, input, info, invoke)
}
