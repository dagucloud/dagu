// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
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
// worker. Each method sends req to owner, or to any coordinator when owner is
// empty. An error from the coordinator keeps its gRPC status.
type IdentityTokenClient interface {
	// AdmitIdentities fails when the run cannot get a token of an identity that
	// its DAG uses. It comes before the run's first secret and step.
	AdmitIdentities(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.AdmitIdentitiesRequest) error
	// MintIdentityToken returns a new token and the settings of its identity.
	MintIdentityToken(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error)
}

var _ IdentityTokenClient = (*clientImpl)(nil)

func (cli *clientImpl) AdmitIdentities(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.AdmitIdentitiesRequest) error {
	return cli.callOwnerOrAny(ctx, owner, "identity admission", func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		_, err := client.client.AdmitIdentities(ctx, req)
		return err
	})
}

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

// identityRunRequest is what both requests of a worker say about the run that
// they are for.
type identityRunRequest interface {
	GetWorkerId() string
	GetAttemptKey() string
	GetAttemptId() string
	GetClaimToken() string
	GetDagName() string
	GetDagRunId() string
	GetCalls() []*coordinatorv1.DAGCall
}

// identityRun is a run on a worker as the coordinator's records hold it.
type identityRun struct {
	identity.Run
	// signer signs the tokens of the run's namespace.
	signer *identity.Signer
	// lease is that of the attempt whose process has the run.
	lease *dispatch.DAGRunLease
	// status is the latest status of the run, which is not final. It is nil
	// for a child run in the process of the attempt until readChildStatus.
	status *ir.DAGRunStatus
}

// identitySigner returns the signer of the identity tokens of the runs that ctx
// addresses, or nil while workload identity is off.
func (h *Handler) identitySigner(ctx context.Context) *identity.Signer {
	configured := h.stores(ctx).IdentitySigner
	if configured == nil {
		return nil
	}
	signer := *configured
	signer.ReadDAG = func(ctx context.Context, run ir.DAGRunRef) (*ir.DAG, error) {
		dag, err := configured.ReadDAG(ctx, run)
		if err != nil {
			if !isNoRecord(err) {
				err = unread(err)
			}
			return nil, err
		}
		// recordOrigin checked the file of a DAG that uses an identity, and a
		// backfill pins the text of its file, which the record of its run does
		// not name as SourceFile. Any other DAG counts as inline unless its file
		// still holds it.
		if holdsIdentity(dag) || dag.SourceFile == "" || !inDAGDirectory(configured, dag.Name, dag.SubjectFile()) {
			return dag, nil
		}
		if holds, err := fileHolds(dag.SubjectFile(), dag.YamlData); err != nil || holds {
			return dag, err
		}
		dag = dag.Clone()
		dag.SourceFile, dag.IdentityFile = "", ""
		return dag, nil
	}
	return &signer
}

// AdmitIdentities checks each identity that the DAG of a run on the calling
// worker uses. A run that it admits has the server's keys sent to Dagu Cloud.
func (h *Handler) AdmitIdentities(ctx context.Context, req *coordinatorv1.AdmitIdentitiesRequest) (*coordinatorv1.AdmitIdentitiesResponse, error) {
	ctx, run, err := h.identityRun(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := run.signer.Admit(ctx, run.Run); err != nil {
		return nil, identityRPCError(err)
	}
	return &coordinatorv1.AdmitIdentitiesResponse{}, nil
}

// MintIdentityToken answers a new token of an identity that the DAG of a run
// on the calling worker has for a step or for its secrets.
func (h *Handler) MintIdentityToken(ctx context.Context, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	if req.GetConnection() == "" && req.GetProvider() == "" {
		return nil, status.Error(codes.InvalidArgument, "connection or provider is required")
	}
	ctx, run, err := h.identityRun(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := h.readChildStatus(ctx, run, req.GetDagName()); err != nil {
		return nil, err
	}
	wanted := identity.TokenRequest{
		Connection: req.GetConnection(), Provider: req.GetProvider(), Step: req.GetStepName(), StepRetry: int(req.GetStepRetry()),
	}
	if err := run.checkStep(wanted); err != nil {
		return nil, err
	}
	token, err := run.signer.Source(run.Run).Token(ctx, wanted)
	if err != nil {
		return nil, identityRPCError(err)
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

// identityRPCError is the answer to a request that the signer failed.
func identityRPCError(err error) error {
	if errors.Is(err, identity.ErrNotNamed) {
		return status.Errorf(codes.PermissionDenied, "%s: %v", identityTokenDenied, err)
	}
	if errors.Is(err, errRecordUnread) {
		return status.Error(codes.Unavailable, err.Error())
	}
	return connectionRPCError(err, codes.FailedPrecondition)
}

// identityRun returns the run that req acts for, with ctx addressing its
// namespace. The attempt whose lease the caller holds must have been
// dispatched to the caller and have no final status. The run is the one of
// that attempt, or the run of a child DAG that the attempt runs in its own
// process.
func (h *Handler) identityRun(ctx context.Context, req identityRunRequest) (context.Context, *identityRun, error) {
	if h.identitySigner(ctx) == nil {
		return ctx, nil, errIdentityOff
	}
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
	signer := h.identitySigner(ctx)
	if signer == nil {
		return ctx, nil, errIdentityOff
	}
	attempt, err := h.authorizedAttempt(ctx, lease, identityTokenDenied)
	if err != nil {
		return ctx, nil, err
	}
	runStatus, err := relayAttemptStatus(ctx, attempt, identityTokenDenied)
	if err != nil {
		return ctx, nil, err
	}
	dag, err := h.authorizedDAG(ctx, attempt, "", identityTokenDenied)
	if err != nil {
		return ctx, nil, err
	}
	if lease.CertificateID != "" {
		if err := h.checkStarter(ctx, lease.Starter, lease.Root, dag); err != nil {
			if errors.Is(err, errRecordUnread) {
				return ctx, nil, status.Error(codes.Unavailable, err.Error())
			}
			return ctx, nil, status.Errorf(codes.PermissionDenied, "%s: a worker started the DAG-run %s, and the coordinator's records do not show that a run it was given calls the DAG: %v",
				identityTokenDenied, lease.DAGRun.ID, err)
		}
	}
	run := &identityRun{
		Run:    identity.Run{DAG: dag, ID: lease.DAGRun.ID, AttemptID: lease.AttemptID, Root: lease.Root},
		signer: signer, lease: lease, status: runStatus,
	}
	if id := req.GetDagRunId(); id != "" && id != run.ID {
		err = h.asChildRun(ctx, run, req)
	} else if name := req.GetDagName(); name != "" && name != dag.Name {
		err = status.Errorf(codes.PermissionDenied, "%s: the DAG-run %s runs the DAG %q, not %q", identityTokenDenied, run.ID, dag.Name, name)
	}
	return ctx, run, err
}

// asChildRun makes run the DAG-run that req names, which the attempt runs in
// its own process: the calls of the request lead to its DAG from the attempt's.
// The run may have reported no status yet.
func (h *Handler) asChildRun(ctx context.Context, run *identityRun, req identityRunRequest) error {
	dag, err := h.followCalls(ctx, run.DAG, convert.ProtoToDAGCalls(req.GetCalls()))
	if errors.Is(err, errRecordUnread) {
		return status.Error(codes.Unavailable, err.Error())
	}
	if err != nil {
		return status.Errorf(codes.PermissionDenied, "%s: the DAG-run %s of the DAG %q: %v", identityTokenDenied, req.GetDagRunId(), req.GetDagName(), err)
	}
	root := run.Root
	if root.Zero() {
		root = run.lease.DAGRun
	}
	run.Run, run.status = identity.Run{DAG: dag, ID: req.GetDagRunId(), Root: root}, nil
	return nil
}

// readChildStatus reads the attempt and the status of a child run in the
// process of the attempt, which a token needs. The latest status of the run,
// which is not final, must name the DAG dagName, the worker, and the attempt
// that claimed it.
func (h *Handler) readChildStatus(ctx context.Context, run *identityRun, dagName string) error {
	if run.status != nil {
		return nil
	}
	child, err := h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, run.Root, run.ID)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return status.Errorf(codes.PermissionDenied, "%s: the coordinator holds no status of the DAG-run %s of the DAG %q",
			identityTokenDenied, run.ID, dagName)
	}
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	childStatus, err := relayAttemptStatus(ctx, child, identityTokenDenied)
	if err != nil {
		return err
	}
	if childStatus.Name != dagName || !run.lease.MatchesClaim(childStatus.EffectiveClaimKey(), childStatus.WorkerID) {
		return status.Errorf(codes.PermissionDenied, "%s: the attempt does not run the DAG-run %s of the DAG %q", identityTokenDenied, run.ID, dagName)
	}
	run.AttemptID, run.status = childStatus.AttemptID, childStatus
	return nil
}

// checkStep refuses a token for a step that has a final status or another retry
// count than wanted. The signer refuses a step that the DAG does not have.
func (r *identityRun) checkStep(wanted identity.TokenRequest) error {
	if _, ok := r.DAG.SecretStep(wanted.Step); !ok {
		return nil
	}
	if final, ended := stepFinalStatus(r.DAG, r.status, wanted.Step); ended {
		return status.Errorf(codes.PermissionDenied, "%s: the step %q has the final status %s", identityTokenDenied, wanted.Step, final)
	}
	retry := 0
	if node := statusNode(r.status, wanted.Step); node != nil {
		retry = node.RetryCount
	}
	if retry != wanted.StepRetry {
		return status.Errorf(codes.PermissionDenied, "%s: the step %q is at retry %d, not %d", identityTokenDenied, wanted.Step, retry, wanted.StepRetry)
	}
	return nil
}
