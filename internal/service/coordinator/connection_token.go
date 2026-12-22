// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	connectionAccessDenied = "connection access denied"
	// connectionErrorDomain is the domain of the error details that a
	// connection token answer carries.
	connectionErrorDomain = "dagu.connection"
)

// legacyConnectionConsumers are the connection consumers that a worker ran
// before workers reported them.
var legacyConnectionConsumers = []string{spec.ConnectionConsumerMCP, spec.ConnectionConsumerSecret}

// ConnectionNeedsAttentionReason is the error detail reason of a token
// answer for a connection that needs reconnecting or whose app is invalid.
const ConnectionNeedsAttentionReason = "CONNECTION_NEEDS_ATTENTION"

// ConnectionTokenClient answers, for a run on a worker, the connections its
// DAG declares.
type ConnectionTokenClient interface {
	// ResolveConnectionToken sends req to owner, or to any coordinator when
	// owner is empty. An error from the coordinator keeps its gRPC status.
	ResolveConnectionToken(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error)
}

func (cli *clientImpl) ResolveConnectionToken(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	var resp *coordinatorv1.ResolveConnectionTokenResponse
	err := cli.callOwnerOrAny(ctx, owner, "connection token", func(ctx context.Context, member serviceregistry.HostInfo, client *client) error {
		var err error
		resp, err = client.client.ResolveConnectionToken(ctx, req)
		if err != nil {
			return err
		}
		if resp == nil {
			return fmt.Errorf("coordinator %s returned empty connection token response", member.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// callOwnerOrAny runs call on owner, or on any coordinator when owner is
// empty. what names what the call asks for.
func (cli *clientImpl) callOwnerOrAny(ctx context.Context, owner serviceregistry.HostInfo, what string, call func(context.Context, serviceregistry.HostInfo, *client) error) error {
	if completeCoordinatorOwner(owner) {
		return cli.callOwner(ctx, owner, false, call)
	}
	if !emptyCoordinatorOwner(owner) {
		return fmt.Errorf("%s owner coordinator endpoint is incomplete", what)
	}
	members, err := cli.getCoordinatorMembers(ctx)
	if err != nil {
		return err
	}
	return cli.attemptCall(ctx, members, call)
}

// ResolveConnectionToken answers a connection that the DAG of an attempt
// dispatched to the calling worker declares, resolved in the attempt's
// namespace while namespaces are on, and otherwise in the DAG's workspace. The
// notification connection, which belongs to neither, never resolves.
func (h *Handler) ResolveConnectionToken(ctx context.Context, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	// Only the coordinator's switch counts for a run on a worker, so the
	// refusal names the coordinator.
	if !h.connectionsEnabled {
		return nil, status.Errorf(codes.PermissionDenied,
			"connection %q: connections are not enabled on the coordinator; set experimental_connections: true on it to use them", req.GetConnection())
	}
	if h.connectionStore == nil || h.connectionTokens == nil {
		return nil, status.Error(codes.Unavailable, "connection store is not configured")
	}
	if req.GetConnection() == "" {
		return nil, status.Error(codes.InvalidArgument, "connection is required")
	}
	ctx, dag, err := h.connectionDAG(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.GetInherited() {
		return h.inheritedConnectionBinding(ctx, dag, req)
	}
	ref, ok := declaredConnection(dag, req.GetConnection())
	// A connection that the DAG names only in mcp_servers serves the MCP
	// gateway alone: a check answers it, and no token request does (Spec
	// 107 "Workers").
	gatewayOnly := false
	if !ok && req.GetCheckOnly() {
		ref, gatewayOnly = gatewayConnection(dag, req.GetConnection())
	}
	if !ok && !gatewayOnly {
		if req.GetCheckOnly() && inheritsConnection(dag, req.GetConnection()) {
			return h.inheritedConnectionBinding(ctx, dag, req)
		}
		return nil, status.Error(codes.PermissionDenied, connectionAccessDenied)
	}
	owner, ok := h.connectionOwner(ctx, dag)
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "connection %q: the DAG's workspace labels name no single valid workspace", ref.Name)
	}
	key := connection.Key{Workspace: owner, Name: ref.Name}

	if req.GetCheckOnly() {
		if err := h.admitConnection(ctx, owner, ref); err != nil {
			return nil, connectionRPCError(err, codes.InvalidArgument)
		}
	}
	conn, err := h.connectionStore.Get(ctx, key)
	if err != nil {
		return nil, connectionRPCError(fmt.Errorf("connection %q: %w", ref.Name, err), codes.Internal)
	}
	if gatewayOnly {
		if err := conn.AdmitOnWorker(); err != nil {
			return nil, connectionRPCError(err, codes.InvalidArgument)
		}
		return &coordinatorv1.ResolveConnectionTokenResponse{Binding: gatewayBinding(conn)}, nil
	}
	if err := conn.Provider.NoToken(); err != nil && !req.GetCheckOnly() {
		return nil, status.Errorf(codes.PermissionDenied, "connection %q: %v", ref.Name, err)
	}
	// A model connection's key stays with the coordinator, so no worker
	// gets a binding of one. A check that admission passed, for model steps
	// alone, answers its provider.
	if conn.Provider.HoldsModelKey() {
		if err := conn.AdmitOnWorker(); err != nil {
			return nil, connectionRPCError(err, codes.InvalidArgument)
		}
		return &coordinatorv1.ResolveConnectionTokenResponse{Binding: &coordinatorv1.ConnectionBinding{
			Provider: string(conn.Provider), ModelProtocols: modelProtocols(conn),
		}}, nil
	}
	// A static mcp connection's values stay with the coordinator too, and
	// its binding shows only the origin of its MCP server.
	if conn.Grant == connection.GrantStatic {
		if !req.GetCheckOnly() {
			return nil, status.Errorf(codes.PermissionDenied, "connection %q: %v", ref.Name, connection.ErrStaticConnection)
		}
		if err := conn.AdmitOnWorker(); err != nil {
			return nil, connectionRPCError(err, codes.InvalidArgument)
		}
	}
	if conn.Identity != nil {
		if err := h.checkIdentity(ctx, dag, conn.Name); err != nil {
			return nil, err
		}
	}
	resp := &coordinatorv1.ResolveConnectionTokenResponse{Binding: connectionBinding(conn)}
	if req.GetCheckOnly() {
		return resp, nil
	}

	// At least a second, so a token never expires before its answer is read.
	minTTL := time.Duration(max(req.GetMinTtlSeconds(), 1)) * time.Second
	var expiresIn time.Duration
	if rejected := req.GetRejectedToken(); rejected != "" {
		resp.AccessToken, expiresIn, err = h.connectionTokens.Rejected(ctx, conn, req.GetResource(), rejected, minTTL)
	} else {
		resp.AccessToken, expiresIn, err = h.connectionTokens.Token(ctx, conn, req.GetResource(), minTTL)
	}
	if err != nil {
		return nil, connectionRPCError(err, codes.Internal)
	}
	resp.ExpiresInSeconds = expiresInSeconds(expiresIn)
	// Only a token answer reads the account, so admission reads no token
	// state (Spec 107 §Admission Checks).
	resp.Binding.Account = h.connectionAccount(ctx, conn)
	return resp, nil
}

// inheritedConnectionBinding answers a check of the llm.connection of dag,
// the DAG that req acts for, that harness.run attempts naming no connection
// can take: the provider and the protocols of a model connection, from
// which the worker checks the attempts' CLIs under its own
// ai.require_connections (Spec 093 "Keys"). It admits none of the DAG's
// other uses of the connection, and answers no token.
func (h *Handler) inheritedConnectionBinding(ctx context.Context, dag *ir.DAG, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	if !req.GetCheckOnly() || !inheritsConnection(dag, req.GetConnection()) {
		return nil, status.Error(codes.PermissionDenied, connectionAccessDenied)
	}
	owner, ok := h.connectionOwner(ctx, dag)
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "connection %q: the DAG's workspace labels name no single valid workspace", req.GetConnection())
	}
	conn, err := h.connectionStore.Get(ctx, connection.Key{Workspace: owner, Name: req.GetConnection()})
	if err != nil {
		return nil, connectionRPCError(fmt.Errorf("connection %q: %w", req.GetConnection(), err), codes.Internal)
	}
	binding := &coordinatorv1.ConnectionBinding{Provider: string(conn.Provider)}
	if conn.Provider.HoldsModelKey() {
		if err := conn.AdmitOnWorker(); err != nil {
			return nil, connectionRPCError(err, codes.InvalidArgument)
		}
		binding.ModelProtocols = modelProtocols(conn)
	}
	return &coordinatorv1.ResolveConnectionTokenResponse{Binding: binding}, nil
}

// connectionOwner returns the owner of the connections of a run of dag in
// the namespace ctx addresses: the namespace while namespaces are on, and
// otherwise the DAG's workspace, secretpkg.GlobalWorkspace for a DAG without
// the label. It reports false when the run has no owner, as for a DAG whose
// workspace labels name no single valid workspace.
func (h *Handler) connectionOwner(ctx context.Context, dag *ir.DAG) (string, bool) {
	if h.namespacesEnabled {
		name := h.stores(ctx).Name
		if scopeOf(ctx) == (dispatch.NamespaceScope{}) {
			name = namespace.DefaultName
		}
		return name, name != ""
	}
	ws, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	return secretpkg.NormalizeWorkspace(ws), state != workspace.WorkspaceLabelInvalid
}

// admitConnection admits ref among the connections of owner, as
// connectionOwner returns it.
func (h *Handler) admitConnection(ctx context.Context, owner string, ref ir.ConnectionRef) error {
	err := connection.Admit(ctx, h.connectionStore, owner, ref.Name, spec.RefConsumers(ref.Consumers), ref.Servers, ref.Origins)
	if h.namespacesEnabled && errors.Is(err, connection.ErrNotFound) {
		return fmt.Errorf("%w: %q in namespace %q", connection.ErrNotFound, ref.Name, owner)
	}
	return err
}

// connectionAccount returns the account that conn acts as. A token state
// that cannot be read leaves it empty, since the account is only shown.
func (h *Handler) connectionAccount(ctx context.Context, conn *connection.Connection) string {
	state, err := h.connectionStore.TokenState(ctx, conn)
	if err != nil {
		logger.Debug(ctx, "Failed to read the account of a connection", tag.Name(conn.Name), tag.Error(err))
		return ""
	}
	return state.Account
}

// connectionDAG returns the DAG that req acts for, of an attempt whose lease
// the calling worker holds and that was dispatched to it, with ctx
// addressing the attempt's namespace. A coordinator that cannot check leases
// fails as Internal, since FailedPrecondition tells the worker that the
// connection needs reconnecting. A child the run reaches only by a
// reference is denied with the reason.
func (h *Handler) connectionDAG(ctx context.Context, req *coordinatorv1.ResolveConnectionTokenRequest) (context.Context, *ir.DAG, error) {
	// Such a call is refused whatever the lease holds, so it is refused
	// before the lease is read and tells nothing about the attempt.
	if req.GetClaimToken() == "" && h.callerCertificate(ctx) == nil {
		return ctx, nil, status.Errorf(codes.PermissionDenied,
			"connection %q: %s: a worker on the peer token must send the attempt's claim token; upgrade the worker", req.GetConnection(), connectionAccessDenied)
	}
	lease, err := h.heldLease(ctx, req.GetWorkerId(), req.GetAttemptKey(), req.GetAttemptId(), connectionAccessDenied)
	if err != nil {
		return ctx, nil, notReconnect(err)
	}
	if !h.dispatchedToCaller(ctx, lease, req.GetClaimToken()) {
		return ctx, nil, status.Error(codes.PermissionDenied, connectionAccessDenied)
	}
	// The request names no namespace: the attempt's lease tells it.
	ctx, err = h.inNamespace(ctx, lease.Namespace)
	if err != nil {
		return ctx, nil, notReconnect(err)
	}
	attempt, err := h.authorizedAttempt(ctx, lease, connectionAccessDenied)
	if err != nil {
		return ctx, nil, notReconnect(err)
	}
	dag, err := h.authorizedDAG(ctx, attempt, req.GetDagName(), connectionAccessDenied)
	if status.Code(err) == codes.PermissionDenied {
		return ctx, nil, status.Errorf(codes.PermissionDenied,
			"connection %q: %s: DAG %q is not a child the run names as written, and a child named by a reference cannot use connections on the worker that runs its parent; name the child as written or give it a worker_selector",
			req.GetConnection(), connectionAccessDenied, req.GetDagName())
	}
	if err != nil {
		return ctx, nil, notReconnect(err)
	}
	return ctx, dag, nil
}

// notReconnect turns FailedPrecondition, which tells a worker that the
// connection needs reconnecting, into Internal.
func notReconnect(err error) error {
	if status.Code(err) == codes.FailedPrecondition {
		return status.Error(codes.Internal, status.Convert(err).Message())
	}
	return err
}

// dispatchedToCaller reports whether the call comes from the worker that
// lease's attempt was dispatched to: one that sends the claim token issued
// with the attempt, or that carries the worker certificate that accepted
// it. Every worker on the peer token shares that credential, so such a
// worker proves the dispatch only by the claim token.
func (h *Handler) dispatchedToCaller(ctx context.Context, lease *dispatch.DAGRunLease, claimToken string) bool {
	if lease.ClaimToken != "" && subtle.ConstantTimeCompare([]byte(lease.ClaimToken), []byte(claimToken)) == 1 {
		return true
	}
	cert := h.callerCertificate(ctx)
	return cert != nil && lease.CertificateID != "" && lease.CertificateID == cert.Subject.CommonName
}

// workerConnectionConsumers returns the connection consumers a worker runs:
// those it reports, or, for a worker that reports only that it asks for
// tokens, those that workers ran before they reported them. Such a worker
// sends no claim token, so it proves its attempts only with a worker
// certificate, and on the peer token runs none.
func (h *Handler) workerConnectionConsumers(ctx context.Context, reported []string, tokens bool) []string {
	switch {
	case len(reported) > 0:
		return reported
	case tokens && h.callerCertificate(ctx) != nil:
		return legacyConnectionConsumers
	}
	return nil
}

// withLegacyConsumers returns record with the consumers of an older worker
// when a coordinator that predates connection consumers wrote only the flag
// for a worker with a certificate.
func withLegacyConsumers(record dispatch.WorkerHeartbeatRecord) dispatch.WorkerHeartbeatRecord {
	if len(record.ConnectionConsumers) == 0 && record.ConnectionTokens && record.CertificateID != "" {
		record.ConnectionConsumers = legacyConnectionConsumers
	}
	return record
}

// declaredConnection returns the connection named name that dag declares.
func declaredConnection(dag *ir.DAG, name string) (ir.ConnectionRef, bool) {
	for _, ref := range dag.Connections {
		if ref.Name == name {
			return ref, true
		}
	}
	return ir.ConnectionRef{}, false
}

// gatewayConnection returns the connection named name that dag declares
// only in mcp_servers.
func gatewayConnection(dag *ir.DAG, name string) (ir.ConnectionRef, bool) {
	for _, ref := range dag.MCPConnections {
		if ref.Name == name {
			return ref, true
		}
	}
	return ir.ConnectionRef{}, false
}

// inheritsConnection reports whether harness.run attempts of dag that name no
// connection can take the connection named name as llm.connection.
func inheritsConnection(dag *ir.DAG, name string) bool {
	return slices.ContainsFunc(dag.InheritedConnections, func(ref ir.ConnectionRef) bool { return ref.Name == name })
}

// gatewayBinding returns the binding that a check of a connection named only
// in mcp_servers answers: its provider, its grant, and the host of its
// resource, since the path and query of the resource can hold a secret.
func gatewayBinding(conn *connection.Connection) *coordinatorv1.ConnectionBinding {
	binding := &coordinatorv1.ConnectionBinding{Provider: string(conn.Provider), Grant: string(conn.Grant)}
	if u, err := url.Parse(conn.Resource); err == nil && u.Host != "" {
		binding.BoundHosts = []string{u.Host}
	}
	return binding
}

func connectionBinding(conn *connection.Connection) *coordinatorv1.ConnectionBinding {
	binding := &coordinatorv1.ConnectionBinding{
		Provider:         string(conn.Provider),
		BoundHosts:       conn.AllBoundHosts(),
		Resource:         conn.Resource,
		AllowTokenExport: conn.AllowTokenExport,
	}
	for _, svc := range conn.Services {
		binding.Services = append(binding.Services, &coordinatorv1.ConnectionService{Name: svc.Name, Access: string(svc.Access)})
	}
	if conn.Identity != nil {
		binding.Identity = convert.IdentityTargetToProto(conn.Identity.WithDefaults())
	}
	return binding
}

// modelProtocols returns the names of the protocols that the model
// connection conn serves, sorted.
func modelProtocols(conn *connection.Connection) []string {
	if conn.Model == nil {
		return nil
	}
	protocols := make([]string, 0, len(conn.Model.Protocols))
	for protocol := range conn.Model.Protocols {
		protocols = append(protocols, string(protocol))
	}
	slices.Sort(protocols)
	return protocols
}

// expiresInSeconds rounds up, and answers 1 for a token already past its
// expiry, so only a token without an expiry answers 0.
func expiresInSeconds(d time.Duration) int64 {
	switch {
	case d == 0:
		return 0
	case d < 0:
		return 1
	}
	return int64((d + time.Second - 1) / time.Second)
}

// connectionRPCError maps err to a status. fallback is the code of an error
// of no known kind.
func connectionRPCError(err error, fallback codes.Code) error {
	code := fallback
	switch {
	case errors.Is(err, connection.ErrNotFound):
		code = codes.NotFound
	case errors.Is(err, broker.ErrReconnectRequired):
		code = codes.FailedPrecondition
	case errors.Is(err, connection.ErrInvalid):
		code = codes.InvalidArgument
	case errors.Is(err, context.Canceled):
		code = codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	}
	st := status.New(code, err.Error())
	// A detail, which an older worker ignores, tells a broken connection
	// from a pending one.
	if errors.Is(err, broker.ErrNeedsAttention) {
		if detailed, detailErr := st.WithDetails(&errdetails.ErrorInfo{Reason: ConnectionNeedsAttentionReason, Domain: connectionErrorDomain}); detailErr == nil {
			st = detailed
		}
	}
	return st.Err()
}
