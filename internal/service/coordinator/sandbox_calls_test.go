// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// sandboxCluster is a server, a worker, and the coordinators between them.
type sandboxCluster struct {
	handlers       []*coordinator.Handler
	server, worker coordinator.Client
}

// newSandboxCluster starts n coordinators whose sandbox calls wait wait for
// their worker.
func newSandboxCluster(t *testing.T, n int, wait time.Duration) *sandboxCluster {
	t.Helper()
	c := &sandboxCluster{}
	members := make([]serviceregistry.HostInfo, 0, n)
	for i := range n {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		host, port := parseHostPort(listener.Addr().String())
		id := fmt.Sprintf("coord-%d", i)
		handler := coordinator.NewHandler(coordinator.HandlerConfig{
			Owner: dispatch.CoordinatorEndpoint{ID: id, Host: host, Port: port},
		})
		coordinator.SetSandboxCallWaitForTest(handler, wait)
		server := grpc.NewServer()
		coordinatorv1.RegisterCoordinatorServiceServer(server, handler)
		grpc_health_v1.RegisterHealthServer(server, health.NewServer())
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(server.Stop)
		c.handlers = append(c.handlers, handler)
		members = append(members, serviceregistry.HostInfo{ID: id, Host: host, Port: port, Status: serviceregistry.ServiceStatusActive})
	}
	for _, client := range []*coordinator.Client{&c.server, &c.worker} {
		*client = coordinator.New(&mockServiceMonitor{members: members}, coordinator.DefaultConfig())
		t.Cleanup(func() { _ = (*client).Cleanup(context.Background()) })
	}
	return c
}

// heartbeat sends the heartbeat of the worker worker-1, with the sandbox
// host host unless it is empty, to the coordinator i, and returns the calls that
// its answer hands the worker.
func (c *sandboxCluster) heartbeat(t *testing.T, i int, host string) []*coordinatorv1.SandboxTicket {
	t.Helper()
	req := &coordinatorv1.HeartbeatRequest{WorkerId: "worker-1"}
	if host != "" {
		req.SandboxHost = &coordinatorv1.SandboxHost{Id: host, Name: "worker-1", Ready: true}
	}
	resp, err := c.handlers[i].Heartbeat(t.Context(), req)
	require.NoError(t, err)
	return resp.SandboxCalls
}

// call makes the call call-1 of the server to worker-1 of host-1 in the
// background.
func (c *sandboxCluster) call(ctx context.Context) <-chan sandboxCallResult {
	result := make(chan sandboxCallResult, 1)
	go func() {
		stream, err := c.server.CallSandbox(ctx, &coordinatorv1.SandboxCall{Id: "call-1", WorkerId: "worker-1", HostId: "host-1"})
		result <- sandboxCallResult{stream: stream, err: err}
	}()
	return result
}

type sandboxCallResult struct {
	stream coordinatorv1.CoordinatorService_CallSandboxClient
	err    error
}

// answer takes the call that waits on the coordinator i as worker-1 does:
// it waits for the ticket in a heartbeat, and joins the call.
func (c *sandboxCluster) answer(ctx context.Context, t *testing.T, i int) coordinatorv1.CoordinatorService_AnswerSandboxClient {
	t.Helper()
	var tickets []*coordinatorv1.SandboxTicket
	require.Eventually(t, func() bool {
		tickets = c.heartbeat(t, i, "host-1")
		return len(tickets) > 0
	}, 5*time.Second, 10*time.Millisecond)
	require.Len(t, tickets, 1)
	assert.Equal(t, "call-1", tickets[0].CallId)
	assert.Equal(t, fmt.Sprintf("coord-%d", i), tickets[0].OwnerCoordinatorId)
	stream, err := c.worker.AnswerSandboxTo(ctx, tickets[0])
	require.NoError(t, err)
	require.NoError(t, stream.Send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Join{
		Join: &coordinatorv1.SandboxJoin{WorkerId: "worker-1", CallId: "call-1"},
	}}))
	return stream
}

// A call that the server makes through every coordinator reaches the worker
// through the one that handed it to the worker, and passes messages both
// ways, until the worker ends it. The other coordinators hold it no more.
func TestSandboxCallRelays(t *testing.T) {
	t.Parallel()
	c := newSandboxCluster(t, 2, coordinator.SandboxCallWait)
	ctx := guardedContext(t)

	result := c.call(ctx)
	worker := c.answer(ctx, t, 1)
	called := <-result
	require.NoError(t, called.err)
	server := called.stream

	require.NoError(t, server.Send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Action{
		Action: &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_LIST},
	}}))
	request, err := worker.Recv()
	require.NoError(t, err)
	assert.Equal(t, coordinatorv1.SandboxOperation_SANDBOX_OPERATION_LIST, request.GetAction().GetOperation())

	require.NoError(t, worker.Send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_List{
		List: &coordinatorv1.SandboxList{Sandboxes: []*coordinatorv1.SandboxInfo{{Name: "dev"}}},
	}}))
	require.NoError(t, worker.CloseSend())
	reply, err := server.Recv()
	require.NoError(t, err)
	assert.Equal(t, "dev", reply.GetList().GetSandboxes()[0].GetName())
	_, err = server.Recv()
	assert.ErrorIs(t, err, io.EOF)

	assert.Eventually(t, func() bool { return len(c.heartbeat(t, 0, "host-1")) == 0 }, 5*time.Second, 10*time.Millisecond)
}

// A call that the worker did not take in time fails with
// ErrSandboxCallNotTaken, and waits on no coordinator after. A heartbeat
// without a sandbox host, of a worker that manages none, hands no call, nor
// does one of a worker of the same ID on another host.
func TestSandboxCallNotTaken(t *testing.T) {
	t.Parallel()
	c := newSandboxCluster(t, 2, 300*time.Millisecond)
	ctx := guardedContext(t)

	result := c.call(ctx)
	for range 5 {
		assert.Empty(t, c.heartbeat(t, 0, ""))
		assert.Empty(t, c.heartbeat(t, 1, "host-2"))
		time.Sleep(20 * time.Millisecond)
	}
	called := <-result
	require.ErrorIs(t, called.err, coordinator.ErrSandboxCallNotTaken)
	assert.Empty(t, c.heartbeat(t, 0, "host-1"))
	assert.Empty(t, c.heartbeat(t, 1, "host-1"))
}

// The end of either side ends the call for the other.
func TestSandboxCallEnds(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (serverCancel, workerCancel context.CancelFunc, server coordinatorv1.CoordinatorService_CallSandboxClient, worker coordinatorv1.CoordinatorService_AnswerSandboxClient) {
		c := newSandboxCluster(t, 1, coordinator.SandboxCallWait)
		serverCtx, serverCancel := context.WithCancel(guardedContext(t))
		workerCtx, workerCancel := context.WithCancel(guardedContext(t))
		t.Cleanup(serverCancel)
		t.Cleanup(workerCancel)
		result := c.call(serverCtx)
		worker = c.answer(workerCtx, t, 0)
		called := <-result
		require.NoError(t, called.err)
		return serverCancel, workerCancel, called.stream, worker
	}

	t.Run("Server", func(t *testing.T) {
		t.Parallel()
		serverCancel, _, _, worker := open(t)
		serverCancel()
		_, err := worker.Recv()
		assert.Equal(t, codes.Canceled, status.Code(err))
	})
	t.Run("Worker", func(t *testing.T) {
		t.Parallel()
		_, workerCancel, server, _ := open(t)
		workerCancel()
		_, err := server.Recv()
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.ErrorContains(t, err, "the worker worker-1 left the call")
	})
}

// A worker answers only a call that waits for it.
func TestSandboxAnswerWithoutCall(t *testing.T) {
	t.Parallel()
	c := newSandboxCluster(t, 1, coordinator.SandboxCallWait)
	ctx := guardedContext(t)
	c.heartbeat(t, 0, "host-1")

	stream, err := c.worker.AnswerSandboxTo(ctx, &coordinatorv1.SandboxTicket{CallId: "call-1", OwnerCoordinatorId: "coord-0"})
	require.NoError(t, err)
	require.NoError(t, stream.Send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Join{
		Join: &coordinatorv1.SandboxJoin{WorkerId: "worker-1", CallId: "call-1"},
	}}))
	_, err = stream.Recv()
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// Coordinators that predate the sandboxes of workers fail a call with an
// error that says so.
func TestSandboxCallOlderCoordinators(t *testing.T) {
	t.Parallel()
	server, addr := startMockServer(t, &mockCoordinatorService{})
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)
	members := []serviceregistry.HostInfo{{ID: "coord-0", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}}
	client := coordinator.New(&mockServiceMonitor{members: members}, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })

	_, err := client.CallSandbox(guardedContext(t), &coordinatorv1.SandboxCall{Id: "call-1", WorkerId: "worker-1", HostId: "host-1"})
	require.Error(t, err)
	assert.False(t, errors.Is(err, coordinator.ErrSandboxCallNotTaken))
	assert.ErrorContains(t, err, "upgrade them")
}
