// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Spec 116, "Tokens on workers". A worker holds no signing key, so it asks its
// coordinator for the tokens of its runs. A request only selects a run, a
// step, and an identity among the coordinator's records, and every claim comes
// from those.

const identityTokenDenied = "identity token denied"

// errIdentityOff refuses what needs workload identity while the coordinator
// has it off. The switch of a worker does not count for the coordinator.
var errIdentityOff = status.Error(codes.PermissionDenied,
	identityTokenDenied+": workload identity is not enabled on the coordinator; set experimental_workload_identity: true on it to use it")

// IdentityTokenClient asks a coordinator for the identity tokens of a run on a
// worker.
type IdentityTokenClient interface {
	// MintIdentityToken sends req to owner, or to any coordinator when owner
	// is empty. An error from the coordinator keeps its gRPC status.
	MintIdentityToken(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error)
}

var _ IdentityTokenClient = (*clientImpl)(nil)

func (cli *clientImpl) MintIdentityToken(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	var resp *coordinatorv1.MintIdentityTokenResponse
	err := cli.callOwnerOrAny(ctx, owner, "identity token", func(ctx context.Context, member serviceregistry.HostInfo, client *client) error {
		var err error
		resp, err = client.client.MintIdentityToken(ctx, req)
		if err == nil && resp.GetToken() == "" {
			return fmt.Errorf("coordinator %s returned an empty identity token response", member.ID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// identityRun is a run on a worker as the coordinator's records hold it.
type identityRun struct {
	dagRun    ir.DAGRunRef
	attemptID string
	// status is the latest status of the run, which is not final.
	status *ir.DAGRunStatus
	dag    *ir.DAG
	root   ir.DAGRunRef
	// rootDAG is the DAG of root, which is dag unless the run is a child.
	rootDAG *ir.DAG
}

// MintIdentityToken answers a new token of an identity that the DAG of a run
// on the calling worker names for a step or for its secrets.
func (h *Handler) MintIdentityToken(ctx context.Context, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	if h.identityMinter == nil {
		return nil, errIdentityOff
	}
	name := cmp.Or(req.GetConnection(), req.GetProvider())
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "connection or provider is required")
	}
	ctx, run, err := h.identityRun(ctx, req)
	if err != nil {
		return nil, err
	}
	named, err := run.identity(req)
	if err != nil {
		return nil, err
	}
	target, err := h.identityTarget(ctx, run.dag, named)
	if err != nil {
		return nil, err
	}
	mint, err := h.identityRequest(ctx, run.dag, target)
	if err != nil {
		return nil, err
	}
	if mint.RootDAG, err = h.identityRootRef(ctx, run); err != nil {
		return nil, err
	}
	mint.Identity = name
	mint.RunID, mint.AttemptID = run.dagRun.ID, run.attemptID
	mint.RootRunID = run.root.ID
	mint.Step, mint.StepRetry = req.GetStepName(), int(req.GetStepRetry())
	token, err := h.identityMinter.Mint(ctx, mint)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "identity %q: %v", name, err)
	}
	return &coordinatorv1.MintIdentityTokenResponse{
		Token:           token.Value,
		LifetimeSeconds: int64(token.Lifetime / time.Second),
		TokenId:         token.ID,
		Issuer:          token.Issuer,
		Subject:         token.Subject,
		Target:          convert.IdentityTargetToProto(token.Target),
	}, nil
}

// identityRun returns the run that req acts for, with ctx addressing its
// namespace. The attempt whose lease the caller holds must have been
// dispatched to the caller and have no final status. The run is the one of
// that attempt, or the run of a child DAG that the attempt runs in its own
// process.
func (h *Handler) identityRun(ctx context.Context, req *coordinatorv1.MintIdentityTokenRequest) (context.Context, *identityRun, error) {
	lease, err := h.dispatchLease(ctx, relayIdentity{
		workerID: req.GetWorkerId(), attemptKey: req.GetAttemptKey(), attemptID: req.GetAttemptId(), claimToken: req.GetClaimToken(),
	}, identityTokenDenied)
	if err != nil {
		return ctx, nil, err
	}
	ctx, err = h.inNamespace(ctx, lease.Namespace)
	if err != nil {
		return ctx, nil, err
	}
	attempt, err := h.authorizedAttempt(ctx, lease, identityTokenDenied)
	if err != nil {
		return ctx, nil, err
	}
	run := &identityRun{dagRun: lease.DAGRun, attemptID: lease.AttemptID, root: lease.Root}
	if run.root.Zero() {
		run.root = lease.DAGRun
	}
	if run.status, err = relayAttemptStatus(ctx, attempt, identityTokenDenied); err != nil {
		return ctx, nil, err
	}
	snapshot, err := h.authorizedDAG(ctx, attempt, "", identityTokenDenied)
	if err != nil {
		return ctx, nil, err
	}
	run.dag = snapshot
	if id := req.GetDagRunId(); id != "" && id != lease.DAGRun.ID {
		if err := h.asChildRun(ctx, run, lease, attempt, req.GetDagName(), id); err != nil {
			return ctx, nil, err
		}
	} else if name := req.GetDagName(); name != "" && name != snapshot.Name {
		return ctx, nil, status.Errorf(codes.PermissionDenied, "%s: the DAG-run %s runs the DAG %q, not %q",
			identityTokenDenied, lease.DAGRun.ID, snapshot.Name, name)
	}
	if run.root == lease.DAGRun {
		run.rootDAG = snapshot
		return ctx, run, nil
	}
	rootAttempt, err := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, run.root)
	if err == nil {
		run.rootDAG, err = rootAttempt.ReadDAG(ctx)
	}
	if err != nil || run.rootDAG == nil {
		return ctx, nil, status.Errorf(codes.Internal, "the DAG of the root DAG-run %s cannot be read: %v", run.root, err)
	}
	return ctx, run, nil
}

// asChildRun makes run the DAG-run runID of the DAG called dagName, which the
// attempt of lease runs in its own process. The records must show it: the DAG
// is one that the attempt's DAG calls, and the latest status of the run, which
// is not final, names the DAG, the worker, and the attempt that claimed it.
func (h *Handler) asChildRun(ctx context.Context, run *identityRun, lease *dispatch.DAGRunLease, attempt dagrun.Attempt, dagName, runID string) error {
	dag, err := h.authorizedDAG(ctx, attempt, dagName, identityTokenDenied)
	if status.Code(err) == codes.PermissionDenied {
		return status.Errorf(codes.PermissionDenied, "%s: DAG %q is not a child the run names as written; name the child as written or give it a worker_selector",
			identityTokenDenied, dagName)
	}
	if err != nil {
		return err
	}
	child, err := h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, run.root, runID)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return status.Errorf(codes.PermissionDenied, "%s: the coordinator holds no status of the DAG-run %s of the DAG %q",
			identityTokenDenied, runID, dagName)
	}
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	childStatus, err := relayAttemptStatus(ctx, child, identityTokenDenied)
	if err != nil {
		return err
	}
	if childStatus.Name != dagName || !lease.MatchesClaim(childStatus.EffectiveClaimKey(), childStatus.WorkerID) {
		return status.Errorf(codes.PermissionDenied, "%s: the attempt does not run the DAG-run %s of the DAG %q", identityTokenDenied, runID, dagName)
	}
	run.dagRun, run.attemptID = childStatus.DAGRun(), childStatus.AttemptID
	run.status, run.dag = childStatus, dag
	return nil
}

// identity returns the identity that req names, once the run's DAG gives it
// to the step of req, which has no final status and the retry count of req,
// or, in a request without a step, to its secrets.
func (r *identityRun) identity(req *coordinatorv1.MintIdentityTokenRequest) (ir.Identity, error) {
	denied := func(user, reason string, args ...any) error {
		return status.Errorf(codes.PermissionDenied, "%s: %s: %s", identityTokenDenied, user, fmt.Sprintf(reason, args...))
	}
	name := cmp.Or(req.GetConnection(), req.GetProvider())
	stepName := req.GetStepName()
	if stepName == "" {
		named, ok := findIdentity(r.dag.SecretIdentities(), req)
		if !ok {
			return ir.Identity{}, denied("secrets", "no secret of the DAG %q can use the identity %q", r.dag.Name, name)
		}
		return named, nil
	}
	user := fmt.Sprintf("step %q", stepName)
	step, ok := r.dag.SecretStep(stepName)
	if !ok {
		return ir.Identity{}, denied(user, "the DAG %q has no such step", r.dag.Name)
	}
	named, ok := findIdentity(r.dag.IdentitiesOf(step), req)
	if !ok {
		return ir.Identity{}, denied(user, "the step neither names nor inherits the identity %q", name)
	}
	if final, ended := stepFinalStatus(r.dag, r.status, stepName); ended {
		return ir.Identity{}, denied(user, "the step has the final status %s", final)
	}
	retry := 0
	if node := statusNode(r.status, stepName); node != nil {
		retry = node.RetryCount
	}
	if retry != int(req.GetStepRetry()) {
		return ir.Identity{}, denied(user, "the step is at retry %d, not %d", retry, req.GetStepRetry())
	}
	return named, nil
}

// findIdentity returns the identity among identities that req names: a
// connection, or the provider of an inline identity.
func findIdentity(identities []ir.Identity, req *coordinatorv1.MintIdentityTokenRequest) (ir.Identity, bool) {
	for _, named := range identities {
		if name := req.GetConnection(); name != "" {
			if named.Connection == name {
				return named, true
			}
		} else if named.Target != nil && string(named.Target.Provider) == req.GetProvider() {
			return named, true
		}
	}
	return ir.Identity{}, false
}

// identityTarget returns the target of named: the inline one, or that of the
// identity connection of the run's namespace.
func (h *Handler) identityTarget(ctx context.Context, dag *ir.DAG, named ir.Identity) (ir.IdentityTarget, error) {
	if named.Connection == "" {
		return *named.Target, nil
	}
	if !h.connectionsEnabled || h.connectionStore == nil {
		return ir.IdentityTarget{}, status.Errorf(codes.PermissionDenied,
			"connection %q: connections are not enabled on the coordinator; set experimental_connections: true on it to use them", named.Connection)
	}
	owner, ok := h.connectionOwner(ctx, dag)
	if !ok {
		return ir.IdentityTarget{}, status.Errorf(codes.InvalidArgument, "connection %q: the DAG's workspace labels name no single valid workspace", named.Connection)
	}
	conn, err := h.connectionStore.Get(ctx, connection.Key{Workspace: owner, Name: named.Connection})
	if err != nil {
		return ir.IdentityTarget{}, connectionRPCError(fmt.Errorf("connection %q: %w", named.Connection, err), codes.Internal)
	}
	if conn.Identity == nil {
		return ir.IdentityTarget{}, status.Errorf(codes.PermissionDenied, "connection %q: %v", named.Connection, connection.ErrNotIdentityConnection)
	}
	return *conn.Identity, nil
}

// identityRequest returns the request of a token for target that says where
// dag, the DAG of a run in the namespace ctx addresses, comes from.
func (h *Handler) identityRequest(ctx context.Context, dag *ir.DAG, target ir.IdentityTarget) (identity.MintRequest, error) {
	owner, ok := h.connectionOwner(ctx, dag)
	if !ok {
		return identity.MintRequest{}, status.Error(codes.InvalidArgument, "the DAG's workspace labels name no single valid workspace")
	}
	if owner == secretpkg.GlobalWorkspace {
		owner = ""
	}
	ref, err := h.dagRef(ctx, dag.Name, dag.SourceFile)
	if err != nil {
		return identity.MintRequest{}, err
	}
	return identity.MintRequest{Target: target, Namespace: owner, DAG: ref}, nil
}

// checkIdentity reports why no token could be minted for the identity
// connection conn in a run of dag.
func (h *Handler) checkIdentity(ctx context.Context, dag *ir.DAG, conn *connection.Connection) error {
	if h.identityMinter == nil {
		return errIdentityOff
	}
	req, err := h.identityRequest(ctx, dag, *conn.Identity)
	if err != nil {
		return err
	}
	if err := h.identityMinter.Check(ctx, req); err != nil {
		return status.Errorf(codes.InvalidArgument, "connection %q: %v", conn.Name, err)
	}
	return nil
}

// dagRef names the DAG called name whose code file holds, or an inline DAG
// when file is empty, in the namespace ctx addresses.
func (h *Handler) dagRef(ctx context.Context, name, file string) (identity.DAGRef, error) {
	resolved, err := identity.DAGFile{
		Path: file, Name: name, DAGsDir: h.stores(ctx).DAGsDir, LibraryDir: h.libraryDir,
	}.Resolved()
	if err != nil {
		return identity.DAGRef{}, status.Error(codes.Internal, err.Error())
	}
	return resolved.Ref(), nil
}

// identityRootRef names the DAG of the root run of run. The dispatcher of a
// root run names its file, and recordedSourceFile checked that name only for a
// DAG that names an identity. Any other DAG counts as inline unless its file
// still holds it.
func (h *Handler) identityRootRef(ctx context.Context, run *identityRun) (identity.DAGRef, error) {
	file := run.rootDAG.SourceFile
	if !holdsIdentity(run.rootDAG) {
		claimed, err := h.dagRef(ctx, run.rootDAG.Name, file)
		if err != nil {
			return identity.DAGRef{}, err
		}
		if claimed.Source != identity.DAGSourceInline && !fileHolds(file, run.rootDAG.YamlData) {
			file = ""
		}
	}
	return h.dagRef(ctx, run.rootDAG.Name, file)
}

// recordedSourceFile returns the file that the record of the run of task names
// as the one that holds dag, its definition. The task's dispatcher names a
// file, and it can be a worker, while an identity token tells a cloud which
// file the DAG's code comes from. So a DAG that names an identity gets a file
// of the namespace or of the library only when that file holds the definition,
// or when the record of an earlier attempt or of the root run says that it did.
// Without one, the DAG counts as inline.
func (h *Handler) recordedSourceFile(ctx context.Context, task *coordinatorv1.Task, dag *ir.DAG) string {
	if h.identityMinter == nil || !holdsIdentity(dag) {
		return task.SourceFile
	}
	definition := []byte(task.Definition)
	if task.SourceFile != "" {
		ref, err := h.dagRef(ctx, dag.Name, task.SourceFile)
		if err == nil && (ref.Source == identity.DAGSourceInline || fileHolds(task.SourceFile, definition)) {
			return task.SourceFile
		}
	}
	// A record made while workload identity was off names no identity, and
	// its file was not checked.
	holds := func(known *ir.DAG, err error) bool {
		return err == nil && holdsIdentity(known) && known.SourceFile != "" && bytes.Equal(known.YamlData, definition)
	}
	// A run keeps its definition when it is retried after an edit.
	if earlier, err := h.latestAttempt(ctx, task, dag.Name); err == nil {
		if known, err := earlier.ReadDAG(ctx); holds(known, err) {
			return known.SourceFile
		}
	}
	if task.ParentDagRunId == "" {
		return ""
	}
	// A worker knows no file of a child DAG that it read from the coordinator,
	// and names that of the parent for one defined in the parent's file.
	root := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	if attempt, err := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, root); err == nil {
		if known, err := h.authorizedDAG(ctx, attempt, dag.Name, identityTokenDenied); holds(known, err) {
			return known.SourceFile
		}
	}
	if h.stores(ctx).DAGRepository != nil {
		if known, err := h.stores(ctx).DAGRepository.GetDetails(ctx, task.Target, persis.DAGLoadOptions{}); holds(known, err) {
			return known.SourceFile
		}
	}
	return ""
}

// holdsIdentity reports whether dag, or a DAG defined in its file, names an
// identity.
func holdsIdentity(dag *ir.DAG) bool {
	found := false
	eachLocalDAG(dag, func(current *ir.DAG) { found = found || current.NamesIdentity() })
	return found
}

// fileHolds reports whether file holds definition.
func fileHolds(file string, definition []byte) bool {
	if file == "" || len(definition) == 0 {
		return false
	}
	data, err := fileutil.ReadFile(file)
	return err == nil && bytes.Equal(data, definition)
}
