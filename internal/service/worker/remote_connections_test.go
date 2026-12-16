// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

const tokenMinTTL = 5 * time.Minute

// tokenCoordinator answers ResolveConnectionToken with respond, recording
// each request.
type tokenCoordinator struct {
	respond func(*coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error)

	mu       sync.Mutex
	requests []*coordinatorv1.ResolveConnectionTokenRequest
}

func (c *tokenCoordinator) ResolveConnectionToken(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	c.mu.Lock()
	c.requests = append(c.requests, proto.Clone(req).(*coordinatorv1.ResolveConnectionTokenRequest))
	c.mu.Unlock()
	return c.respond(req)
}

func (c *tokenCoordinator) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

// issuing answers each token request with the next of tok-1, tok-2, ...,
// valid for an hour.
func issuing() *tokenCoordinator {
	var issued int
	return &tokenCoordinator{respond: func(req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		if req.GetCheckOnly() {
			return &coordinatorv1.ResolveConnectionTokenResponse{}, nil
		}
		issued++
		return &coordinatorv1.ResolveConnectionTokenResponse{
			AccessToken:      fmt.Sprintf("tok-%d", issued),
			ExpiresInSeconds: int64(time.Hour / time.Second),
		}, nil
	}}
}

// failing answers every request with code.
func failing(code codes.Code, message string) *tokenCoordinator {
	return &tokenCoordinator{respond: func(*coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		return nil, status.Error(code, message)
	}}
}

// testClock is a clock that moves only when the test moves it.
type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestConnections(client coordinator.ConnectionTokenClient) (*remoteConnections, *testClock) {
	clock := &testClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	c := newRemoteConnections(client, serviceregistry.HostInfo{}, coordinator.WorkerAttempt{
		WorkerID: "worker-1", AttemptKey: "key-1", AttemptID: "attempt-1", DAGName: "child",
	}, "claim-1")
	c.now = clock.Now
	return c, clock
}

var workConnection = &connection.Connection{Workspace: "ops", Name: "work"}

// A kept token serves requests until it falls below the asked lifetime, and
// each request names the run's attempt, its DAG, and its task's claim token.
func TestRemoteConnectionsKeepToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coord := issuing()
	conns, clock := newTestConnections(coord)

	// A lifetime counts from the request, less a second for the rounding.
	lifetime := time.Hour - time.Second
	token, expiresIn, err := conns.Token(ctx, workConnection, "", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-1", token)
	assert.Equal(t, lifetime, expiresIn)

	clock.Advance(lifetime - tokenMinTTL)
	token, expiresIn, err = conns.Token(ctx, workConnection, "", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-1", token)
	assert.Equal(t, tokenMinTTL, expiresIn)
	assert.Equal(t, 1, coord.calls())

	clock.Advance(time.Second)
	token, _, err = conns.Token(ctx, workConnection, "", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-2", token)

	// Another resource has a token of its own.
	token, _, err = conns.Token(ctx, workConnection, "https://other.example.com/mcp", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-3", token)

	// TestRemoteConnectionsKeepExactLifetime covers the asked lifetime.
	got := proto.Clone(coord.requests[0]).(*coordinatorv1.ResolveConnectionTokenRequest)
	got.MinTtlSeconds = 0
	want := &coordinatorv1.ResolveConnectionTokenRequest{
		WorkerId: "worker-1", AttemptKey: "key-1", AttemptId: "attempt-1", DagName: "child", ClaimToken: "claim-1",
		Connection: "work",
	}
	assert.True(t, proto.Equal(want, got), got)
}

// A token granted for exactly the lifetime the worker asked for is kept
// for the next call. The kept lifetime counts from the request, less a
// second, so a worker that asked for the caller's minTTL alone would ask
// again at once for the same token.
func TestRemoteConnectionsKeepExactLifetime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coord := &tokenCoordinator{respond: func(req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		return &coordinatorv1.ResolveConnectionTokenResponse{AccessToken: "tok-1", ExpiresInSeconds: req.GetMinTtlSeconds()}, nil
	}}
	conns, _ := newTestConnections(coord)

	for range 2 {
		token, _, err := conns.Token(ctx, workConnection, "", tokenMinTTL)
		require.NoError(t, err)
		assert.Equal(t, "tok-1", token)
	}
	assert.Equal(t, 1, coord.calls())
}

// A rejected token is reported and replaced. A token rejected after another
// caller replaced it is not reported: the newer kept token is returned
// without a request.
func TestRemoteConnectionsRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coord := issuing()
	conns, _ := newTestConnections(coord)

	_, _, err := conns.Token(ctx, workConnection, "", tokenMinTTL)
	require.NoError(t, err)
	token, _, err := conns.Rejected(ctx, workConnection, "", "tok-1", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-2", token)
	assert.Equal(t, "tok-1", coord.requests[1].GetRejectedToken())

	token, _, err = conns.Token(ctx, workConnection, "", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-2", token)

	token, _, err = conns.Rejected(ctx, workConnection, "", "tok-1", tokenMinTTL)
	require.NoError(t, err)
	assert.Equal(t, "tok-2", token)
	assert.Equal(t, 2, coord.calls())
}

// The binding an answer carries is kept, so the connection is built without
// another request.
func TestRemoteConnectionsKeepBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coord := &tokenCoordinator{respond: func(*coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		return &coordinatorv1.ResolveConnectionTokenResponse{Binding: &coordinatorv1.ConnectionBinding{
			Provider:         "google",
			Services:         []*coordinatorv1.ConnectionService{{Name: "gmail", Access: "read"}},
			BoundHosts:       []string{"gmailmcp.googleapis.com"},
			AllowTokenExport: true,
			Account:          "ops@example.com",
		}}, nil
	}}
	conns, _ := newTestConnections(coord)
	require.NoError(t, conns.CheckConnection(ctx, "ops", ir.ConnectionRef{Name: "work"}))

	conn, err := conns.Connection(ctx, "work")
	require.NoError(t, err)
	assert.Equal(t, &connection.Connection{
		Name:             "work",
		Provider:         connection.ProviderGoogle,
		Services:         []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
		BoundHosts:       []string{"gmailmcp.googleapis.com"},
		AllowTokenExport: true,
	}, conn)
	account, err := conns.Account(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, "ops@example.com", account)
	assert.Equal(t, 1, coord.calls())
}

// The check runs on the coordinator, and its failure names the connection.
func TestRemoteConnectionsCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ref := ir.ConnectionRef{Name: "work", Servers: []string{"gmail"}}

	coord := issuing()
	conns, _ := newTestConnections(coord)
	require.NoError(t, conns.CheckConnection(ctx, "ops", ref))
	require.Equal(t, 1, coord.calls())
	assert.True(t, coord.requests[0].GetCheckOnly())
	assert.Equal(t, "work", coord.requests[0].GetConnection())

	conns, _ = newTestConnections(failing(codes.InvalidArgument, `connection "work": server "gmail" is not one of its services (drive)`))
	assert.EqualError(t, conns.CheckConnection(ctx, "ops", ref), `connection "work": server "gmail" is not one of its services (drive)`)

	conns, _ = newTestConnections(failing(codes.PermissionDenied, "connection access denied"))
	assert.EqualError(t, conns.CheckConnection(ctx, "ops", ref), `connection "work": connection access denied`)
}

// A failure keeps the kind the coordinator reported.
func TestRemoteConnectionsErrorKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	conns, _ := newTestConnections(failing(codes.FailedPrecondition, `reconnect required: connection "work": the connection was never connected`))
	_, _, err := conns.Token(ctx, workConnection, "", tokenMinTTL)
	assert.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.NotErrorIs(t, err, broker.ErrNeedsAttention)
	assert.EqualError(t, err, `reconnect required: connection "work": the connection was never connected`)

	broken, detailErr := status.New(codes.FailedPrecondition, `reconnect required: connection "work": invalid_grant`).
		WithDetails(&errdetails.ErrorInfo{Reason: coordinator.ConnectionNeedsAttentionReason})
	require.NoError(t, detailErr)
	conns, _ = newTestConnections(&tokenCoordinator{respond: func(*coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		return nil, broken.Err()
	}})
	_, _, err = conns.Token(ctx, workConnection, "", tokenMinTTL)
	assert.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.ErrorIs(t, err, broker.ErrNeedsAttention)

	conns, _ = newTestConnections(failing(codes.NotFound, `connection not found: "work" in workspace "ops"`))
	err = conns.CheckConnection(ctx, "ops", ir.ConnectionRef{Name: "work"})
	assert.ErrorIs(t, err, connection.ErrNotFound)
}

// Under a coordinator without the RPC, the check passes and a token request
// fails, saying the coordinator must be upgraded.
func TestRemoteConnectionsOldCoordinator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conns, _ := newTestConnections(failing(codes.Unimplemented, "unknown method ResolveConnectionToken"))

	require.NoError(t, conns.CheckConnection(ctx, "ops", ir.ConnectionRef{Name: "work"}))
	_, _, err := conns.Token(ctx, workConnection, "", tokenMinTTL)
	assert.EqualError(t, err, `connection "work": the coordinator must be upgraded to hand out connection tokens to workers`)
}

// A model connection's binding names its protocols, so a step chooses one
// by the order of its consumer.
func TestRemoteConnectionsModelBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conns, _ := newTestConnections(modelBinding("anthropic-messages", "openai-chat"))

	conn, err := conns.Connection(ctx, "anthropic-main")
	require.NoError(t, err)
	protocol, err := conn.ProtocolFor(connection.ChatCompletion)
	require.NoError(t, err)
	assert.Equal(t, connection.ProtocolAnthropicMessages, protocol)
	assert.Len(t, conn.Model.Protocols, 2)
}

// The binding of llm.connection for CLIs that name no connection is asked
// apart from admission and is not kept, so a later read of the connection
// still asks for the admitted one.
func TestRemoteConnectionsInherited(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	coord := modelBinding("anthropic-messages")
	conns, _ := newTestConnections(coord)

	conn, err := conns.InheritedConnection(ctx, "anthropic-main")
	require.NoError(t, err)
	_, err = conn.ProtocolFor(spec.RefConsumer("claude"))
	require.NoError(t, err)
	_, err = conns.Connection(ctx, "anthropic-main")
	require.NoError(t, err)
	require.Equal(t, 2, coord.calls())
	assert.True(t, coord.requests[0].GetCheckOnly())
	assert.True(t, coord.requests[0].GetInherited())
	assert.False(t, coord.requests[1].GetInherited())
}

// A coordinator that names no protocol of a model connection does not relay
// model requests: admission fails with relay_unavailable, so no step of the
// run sends a request, and so does a later read of the binding.
func TestRemoteConnectionsModelOldCoordinator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conns, _ := newTestConnections(modelBinding())

	err := conns.CheckConnection(ctx, "ops", ir.ConnectionRef{Name: "anthropic-main"})
	require.ErrorIs(t, err, &aigateway.Failure{Reason: aigateway.ReasonRelayUnavailable})
	_, err = conns.Connection(ctx, "anthropic-main")
	require.ErrorIs(t, err, &aigateway.Failure{Reason: aigateway.ReasonRelayUnavailable})
	assert.EqualError(t, err, `connection "anthropic-main": relay_unavailable: the coordinator does not relay the model requests of workers; upgrade the coordinator`)
}

// A run's model gateway sends each request over the relay with the run's
// attempt, its DAG, the task's claim token, the step, the connection, and
// its protocol. The run of a child DAG in the worker's process names the
// child and the attempt of the task.
func TestRemoteModelGateway(t *testing.T) {
	t.Parallel()
	relay := &relayCoordinator{tokenCoordinator: modelBinding("anthropic-messages"), opened: make(chan *coordinatorv1.RelayOpen, 1)}
	conns, _ := newTestConnections(relay)

	gateway := conns.ModelGateway("run-2", "child")
	require.NotNil(t, gateway)
	conn, err := conns.Connection(context.Background(), "anthropic-main")
	require.NoError(t, err)
	stepLog := &bytes.Buffer{}
	client := &http.Client{Transport: gateway.Transport("ask", conn, connection.ProtocolAnthropicMessages, stepLog)}
	resp, err := client.Post("http://model-gateway.invalid/v1/messages", "application/json", strings.NewReader(`{"model":"m"}`))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "done", string(body))

	open := <-relay.opened
	assert.True(t, proto.Equal(&coordinatorv1.RelayOpen{
		WorkerId: "worker-1", AttemptKey: "key-1", AttemptId: "attempt-1", ClaimToken: "claim-1",
		DagName: "child", StepName: "ask", Connection: "anthropic-main", Protocol: "anthropic-messages",
		Method: http.MethodPost, Path: "/v1/messages", ContentLength: 13,
		Headers: []*coordinatorv1.RelayHeader{{Name: "Content-Type", Value: "application/json"}},
	}, open), open)

	// A coordinator client without the relay call gives the run no gateway.
	conns, _ = newTestConnections(issuing())
	assert.Nil(t, conns.ModelGateway("run-2", "child"))
}

// modelBinding answers the binding of a model connection that serves
// protocols.
func modelBinding(protocols ...string) *tokenCoordinator {
	return &tokenCoordinator{respond: func(*coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		return &coordinatorv1.ResolveConnectionTokenResponse{Binding: &coordinatorv1.ConnectionBinding{Provider: "model", ModelProtocols: protocols}}, nil
	}}
}

// relayCoordinator answers bindings as its tokenCoordinator does, and each
// relay stream with a whole answer, sending its open message to opened.
type relayCoordinator struct {
	*tokenCoordinator
	opened chan *coordinatorv1.RelayOpen
}

func (c *relayCoordinator) RelayModelRequest(context.Context, serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error) {
	return &answeringStream{opened: c.opened, answers: []*coordinatorv1.RelayServerMessage{
		{Kind: &coordinatorv1.RelayServerMessage_Accepted{Accepted: &coordinatorv1.RelayAccepted{MaxRequestBytes: 1024}}},
		{Kind: &coordinatorv1.RelayServerMessage_Head{Head: &coordinatorv1.RelayResponseHead{Status: http.StatusOK}}},
		{Kind: &coordinatorv1.RelayServerMessage_Body{Body: &coordinatorv1.RelayBody{Data: []byte("done")}}},
		{Kind: &coordinatorv1.RelayServerMessage_End{End: &coordinatorv1.RelayEnd{}}},
	}}, nil
}

// answeringStream sends its open message to opened and answers with
// answers.
type answeringStream struct {
	grpc.ClientStream
	opened  chan<- *coordinatorv1.RelayOpen
	answers []*coordinatorv1.RelayServerMessage
}

func (s *answeringStream) Send(msg *coordinatorv1.RelayClientMessage) error {
	if open := msg.GetOpen(); open != nil {
		s.opened <- open
	}
	return nil
}

func (s *answeringStream) Recv() (*coordinatorv1.RelayServerMessage, error) {
	if len(s.answers) == 0 {
		return nil, io.EOF
	}
	msg := s.answers[0]
	s.answers = s.answers[1:]
	return msg, nil
}

// mcpCoordinator answers check-only requests, and the listings and calls of
// the MCP gateway with list and call, recording each request.
type mcpCoordinator struct {
	*tokenCoordinator
	list func(*coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error)
	call func(*coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error)

	mu     sync.Mutex
	listed []*coordinatorv1.ListMCPToolsRequest
	called []*coordinatorv1.CallMCPToolRequest
}

func (c *mcpCoordinator) ListMCPTools(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error) {
	c.mu.Lock()
	c.listed = append(c.listed, proto.Clone(req).(*coordinatorv1.ListMCPToolsRequest))
	c.mu.Unlock()
	return c.list(req)
}

func (c *mcpCoordinator) CallMCPTool(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
	c.mu.Lock()
	c.called = append(c.called, proto.Clone(req).(*coordinatorv1.CallMCPToolRequest))
	c.mu.Unlock()
	return c.call(req)
}

// pagedCatalog answers the catalog of connection conn-1 at generation in two
// pages of one tool each, search, unattended, and read, and a restart for
// the second page restarts times.
func pagedCatalog(generation int64, restarts int) func(*coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error) {
	return func(req *coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error) {
		page := &coordinatorv1.ListMCPToolsResponse{ConnectionId: "conn-1", Generation: generation, AgeMs: 60_000}
		switch req.GetCursor() {
		case "":
			page.Tools = []*coordinatorv1.MCPTool{{Name: "search", InputSchema: []byte(`{"type":"object"}`), Hash: "h1", Unattended: true}}
			page.NextCursor = "next"
			page.Account = "docs-bot"
		default:
			if restarts > 0 {
				restarts--
				return &coordinatorv1.ListMCPToolsResponse{Restart: true}, nil
			}
			page.Tools = []*coordinatorv1.MCPTool{{Name: "read", Hash: "h2"}}
		}
		return page, nil
	}
}

func newMCPConnections(t *testing.T, client *mcpCoordinator) (*remoteConnections, *testClock, runtime.MCPAttempt) {
	t.Helper()
	conns, clock := newTestConnections(client)
	conns.servesMCP = true
	gateway := conns.MCPGateway()
	require.NoError(t, gateway.Admit(context.Background()))
	return conns, clock, gateway.Attempt("ask")
}

var docsConnection = &connection.Connection{Name: "docs", Provider: connection.ProviderMCP}

// A step on a worker reads its catalog from the coordinator page by page,
// as the step of the attempt, and starts again when the catalog changed
// between pages. The catalog keeps the coordinator's age, not its clock.
func TestRemoteMCPGatewayTools(t *testing.T) {
	t.Parallel()
	client := &mcpCoordinator{tokenCoordinator: issuing(), list: pagedCatalog(3, 1)}
	conns, clock, attempt := newMCPConnections(t, client)

	catalog, err := attempt.Tools(context.Background(), docsConnection)
	require.NoError(t, err)
	assert.Equal(t, []connection.Tool{
		{Name: "search", InputSchema: []byte(`{"type":"object"}`), Hash: "h1"},
		{Name: "read", Hash: "h2"},
	}, catalog.Tools)
	assert.EqualValues(t, 3, catalog.Generation)
	assert.Equal(t, clock.Now().Add(-time.Minute), catalog.ListedAt)
	require.Len(t, client.listed, 4, "two pages, a restart, and two pages again")
	assert.Equal(t, "ask", client.listed[0].GetCaller().GetStepName())
	assert.Equal(t, "claim-1", client.listed[0].GetCaller().GetClaimToken())
	assert.Equal(t, "next", client.listed[1].GetCursor())
	attended := attempt.(runctx.MCPAttendedTools)
	assert.False(t, attended.Attended(docsConnection, "search"))
	assert.True(t, attended.Attended(docsConnection, "read"), "a step of the name does not let read run unattended")
	account, err := conns.Account(context.Background(), docsConnection)
	require.NoError(t, err)
	assert.Equal(t, "docs-bot", account)
	account, err = attempt.Account(context.Background(), docsConnection, 3)
	require.NoError(t, err)
	assert.Equal(t, "docs-bot", account, "the account listed with the pinned catalog")
	_, err = attempt.Account(context.Background(), docsConnection, 2)
	require.ErrorContains(t, err, "connection_changed")

	// A listing that never settles fails.
	client.list = pagedCatalog(3, 10)
	_, err = attempt.Tools(context.Background(), docsConnection)
	var cerr *runctx.MCPCallError
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, runctx.MCPUpstreamUnavailable, cerr.Outcome)
}

// A check and a call go to the coordinator with the connection and the
// generation that the attempt started with, and get the coordinator's
// answer or its outcome, with the hold of a Retry-After on the worker's
// clock. A later listing of another generation fails the next check with
// connection_changed, without a request.
func TestRemoteMCPGatewayCall(t *testing.T) {
	t.Parallel()
	client := &mcpCoordinator{tokenCoordinator: issuing(), list: pagedCatalog(3, 0)}
	_, clock, attempt := newMCPConnections(t, client)
	ctx := context.Background()
	_, err := attempt.Tools(ctx, docsConnection)
	require.NoError(t, err)

	client.call = func(*coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
		return &coordinatorv1.CallMCPToolResponse{Text: "found", StructuredContent: []byte(`{"n":1}`)}, nil
	}
	require.NoError(t, attempt.Check(ctx, docsConnection, 3))
	checked := client.called[0]
	assert.True(t, checked.GetCheckOnly())
	assert.Equal(t, "conn-1", checked.GetConnectionId())
	assert.EqualValues(t, 3, checked.GetGeneration())
	res, err := attempt.Call(ctx, docsConnection, 3, "search", json.RawMessage(`{"q":"notes"}`))
	require.NoError(t, err)
	assert.Equal(t, &runtime.MCPResult{Text: "found", Structured: []byte(`{"n":1}`)}, res)
	sent := client.called[1]
	assert.False(t, sent.GetCheckOnly())
	assert.Equal(t, "conn-1", sent.GetConnectionId())
	assert.EqualValues(t, 3, sent.GetGeneration())
	assert.Equal(t, "search", sent.GetTool())
	assert.Equal(t, "ask", sent.GetCaller().GetStepName())

	client.call = func(*coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
		return &coordinatorv1.CallMCPToolResponse{Error: &coordinatorv1.MCPGatewayError{
			Outcome: "rate_limited", Message: "rate_limited: the server asked to wait", RetryAfter: "30", RetryAfterMs: 30_000,
		}}, nil
	}
	_, err = attempt.Call(ctx, docsConnection, 3, "search", json.RawMessage(`{}`))
	assert.Equal(t, &runctx.MCPCallError{
		Outcome: runctx.MCPRateLimited, Text: "the server asked to wait", RetryAfter: "30", RetryAt: clock.Now().Add(30 * time.Second),
	}, err)

	// The coordinator states that the server may have received a failed
	// call, and a call whose answer is lost may have reached the server.
	client.call = func(*coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
		return &coordinatorv1.CallMCPToolResponse{Error: &coordinatorv1.MCPGatewayError{
			Outcome: "upstream_unavailable", Message: "upstream_unavailable: reset", Dispatched: true,
		}}, nil
	}
	_, err = attempt.Call(ctx, docsConnection, 3, "search", json.RawMessage(`{}`))
	var cerr *runctx.MCPCallError
	require.ErrorAs(t, err, &cerr)
	assert.True(t, cerr.Dispatched)
	client.call = func(*coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
		return nil, status.Error(codes.DeadlineExceeded, "deadline")
	}
	_, err = attempt.Call(ctx, docsConnection, 3, "search", json.RawMessage(`{}`))
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, runctx.MCPUpstreamUnavailable, cerr.Outcome)
	assert.True(t, cerr.Dispatched)

	_, err = attempt.Call(ctx, docsConnection, 3, "search", json.RawMessage(`{"q":"`+strings.Repeat("x", 1<<20)+`"}`))
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, runctx.MCPRequestTooLarge, cerr.Outcome)
	assert.False(t, cerr.Dispatched)
	assert.Len(t, client.called, 5, "a call over 1 MiB is not sent")

	client.list = pagedCatalog(4, 0)
	_, err = attempt.Tools(ctx, docsConnection)
	require.NoError(t, err)
	err = attempt.Check(ctx, docsConnection, 3)
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, runctx.MCPConnectionChanged, cerr.Outcome)
	assert.Len(t, client.called, 5)
}

// A check fails with the connection_changed that the coordinator answers,
// before any hold of the worker's policy applies, and keeps it for the rest
// of the attempt.
func TestRemoteMCPGatewayCheck(t *testing.T) {
	t.Parallel()
	client := &mcpCoordinator{tokenCoordinator: issuing(), list: pagedCatalog(3, 0)}
	_, _, attempt := newMCPConnections(t, client)
	ctx := context.Background()
	_, err := attempt.Tools(ctx, docsConnection)
	require.NoError(t, err)

	client.call = func(*coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
		return &coordinatorv1.CallMCPToolResponse{Error: &coordinatorv1.MCPGatewayError{
			Outcome: "connection_changed", Message: "connection_changed: rotated",
		}}, nil
	}
	var cerr *runctx.MCPCallError
	for range 2 {
		require.ErrorAs(t, attempt.Check(ctx, docsConnection, 3), &cerr)
		assert.Equal(t, runctx.MCPConnectionChanged, cerr.Outcome)
	}
	assert.Len(t, client.called, 1, "a lost connection is not checked again")
}

// Under a coordinator that does not state that it serves the MCP gateway,
// admission asks nothing for a connection that the DAG names only in
// mcp_servers, and each step with mcp_servers fails when it starts with
// gateway_unavailable. A coordinator without the RPCs fails a listing the
// same way. A worker whose connections are off gives the run no gateway.
func TestRemoteMCPGatewayOldCoordinator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &mcpCoordinator{tokenCoordinator: issuing()}
	conns, _ := newTestConnections(client)

	gatewayOnly := ir.ConnectionRef{Name: "docs", Consumers: []string{connection.ConsumerMCPServers}}
	require.NoError(t, conns.CheckConnection(ctx, "ops", gatewayOnly))
	assert.Zero(t, client.calls())
	err := conns.MCPGateway().Admit(ctx)
	var cerr *runctx.MCPCallError
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, runctx.MCPGatewayUnavailable, cerr.Outcome)
	assert.Contains(t, err.Error(), "upgrade the coordinator")

	conns.servesMCP = true
	require.NoError(t, conns.CheckConnection(ctx, "ops", gatewayOnly))
	assert.Equal(t, 1, client.calls())
	client.list = func(*coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error) {
		return nil, status.Error(codes.Unimplemented, "unknown method ListMCPTools")
	}
	_, err = conns.MCPGateway().Attempt("ask").Tools(ctx, docsConnection)
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, runctx.MCPGatewayUnavailable, cerr.Outcome)

	// No step then dials a server, an inline one included.
	conns.connectionsOff = true
	assert.Nil(t, conns.MCPGateway())
}
