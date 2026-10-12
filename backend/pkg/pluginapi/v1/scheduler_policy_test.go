package pluginv1

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type schedulerPolicyEcho struct{}

func (schedulerPolicyEcho) RankBatch(_ context.Context, req *SchedulingBatchRequest) (*SchedulingBatchResponse, error) {
	return &SchedulingBatchResponse{OrderedAccountIDs: []int64{req.Candidates[1].AccountID, req.Candidates[0].AccountID}, ValidForMS: 5000}, nil
}

type schedulingOnlyTransport struct {
	UnimplementedTransportPluginServer
	schedulerPolicyEcho
}

func TestSchedulingPolicyGRPCRoundTrip(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	RegisterSchedulingPolicyServer(server, schedulerPolicyEcho{})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("bufnet", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	client := NewSchedulingPolicyClient(conn)
	response, err := client.RankBatch(context.Background(), &SchedulingBatchRequest{
		GroupID: 1, Model: "model-a", Endpoint: "responses",
		Candidates: []SchedulingCandidate{{AccountID: 10, CostMultiplier: 0.8}, {AccountID: 20, CostMultiplier: 0.25}},
	})
	require.NoError(t, err)
	require.Equal(t, []int64{20, 10}, response.OrderedAccountIDs)
	require.Equal(t, int64(5000), response.ValidForMS)
}

func TestGRPCPluginRegistersOptionalSchedulingPolicy(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	require.NoError(t, (&GRPCPlugin{Impl: schedulingOnlyTransport{}}).GRPCServer(nil, server))
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("bufnet", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	response, err := NewSchedulingPolicyClient(conn).RankBatch(context.Background(), &SchedulingBatchRequest{
		Candidates: []SchedulingCandidate{{AccountID: 10}, {AccountID: 20}},
	})
	require.NoError(t, err)
	require.Equal(t, []int64{20, 10}, response.OrderedAccountIDs)
}
