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

var errNoIdentitySigner = status.Error(codes.Unavailable, "identity signer is not configured")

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
		if err == nil && !req.GetCheckOnly() && resp.GetToken() == "" {
			return fmt.Errorf("coordinator %s returned an empty identity token response", member.ID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// noCredential refuses a worker without a credential, and says how to give it
// one. A coordinator without a peer CA serves its own certificates and no
// invites.
func (h *Handler) noCredential() error {
	remedy := "Run 'dagu worker invite' on the coordinator's host, and set worker.invite on the worker"
	if h.peerCA == nil {
		remedy = "Set peer.client_ca_file on the coordinator, and peer.cert_file and peer.key_file on the worker"
	}
	return status.Errorf(codes.PermissionDenied,
		"%s: this worker sent no credential that the coordinator accepts. %s. Or set peer.token on the worker to the coordinator's peer.token, by default the content of coordinator/peer-token in its data directory",
		identityTokenDenied, remedy)
}

// identityRun is a run on a worker as the coordinator's records hold it.
type identityRun struct {
	identity.Run
	// status is the latest status of the run, which is not final. It is nil
	// for a check of a child run.
	status *ir.DAGRunStatus
}

// identitySigner returns the signer of the identity tokens of the runs that ctx
// addresses.
func (h *Handler) identitySigner(ctx context.Context) (*identity.Signer, error) {
	configured := h.stores(ctx).IdentitySigner
	if configured == nil {
		return nil, errNoIdentitySigner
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
	return &signer, nil
}

// MintIdentityToken answers a new token of an identity that the DAG of a run
// on the calling worker has for a step or for its secrets.
func (h *Handler) MintIdentityToken(ctx context.Context, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	if req.GetConnection() == "" && req.GetProvider() == "" {
		return nil, status.Error(codes.InvalidArgument, "connection or provider is required")
	}
	// A claim token is no credential: with coordinator.require_token off,
	// whoever reaches the port can claim a run.
	if !callerAuthenticated(ctx) {
		return nil, h.noCredential()
	}
	ctx, run, err := h.identityRun(ctx, req)
	if err != nil {
		return nil, err
	}
	signer, err := h.identitySigner(ctx)
	if err != nil {
		return nil, err
	}
	wanted := identity.TokenRequest{
		Connection: req.GetConnection(), Provider: req.GetProvider(), Step: req.GetStepName(), StepRetry: int(req.GetStepRetry()),
	}
	if req.GetCheckOnly() {
		target, err := signer.Check(ctx, run.Run, wanted)
		if err != nil {
			return nil, identityRPCError(err)
		}
		if admission, ok := signer.Source(run.Run).(identity.Admission); ok && isFirstCheck(run.DAG, wanted) {
			// Admit sends the server's keys to Dagu Cloud. What it refuses is the
			// answer to the check of that identity.
			_ = admission.Admit(ctx, run.AttemptID)
		}
		return &coordinatorv1.MintIdentityTokenResponse{Target: convert.IdentityTargetToProto(target)}, nil
	}
	if err := run.checkStep(wanted); err != nil {
		return nil, err
	}
	token, err := signer.Source(run.Run).Token(ctx, wanted)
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

// isFirstCheck reports whether wanted is the first identity that a worker checks
// before a run of dag. The run is admitted with that check alone, so that it
// waits for Dagu Cloud once.
func isFirstCheck(dag *ir.DAG, wanted identity.TokenRequest) bool {
	used := dag.UsedIdentities()
	if len(used) == 0 || wanted.Step != used[0].Step || wanted.Connection != used[0].Identity.Connection {
		return false
	}
	target := used[0].Identity.Target
	return target == nil || wanted.Provider == string(target.Provider)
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
		status: runStatus,
	}
	if id := req.GetDagRunId(); id != "" && id != run.ID {
		err = h.asChildRun(ctx, run, lease, req)
	} else if name := req.GetDagName(); name != "" && name != dag.Name {
		err = status.Errorf(codes.PermissionDenied, "%s: the DAG-run %s runs the DAG %q, not %q", identityTokenDenied, run.ID, dag.Name, name)
	}
	return ctx, run, err
}

// asChildRun makes run the DAG-run that req names, which the attempt of lease
// runs in its own process. The records must show it: the calls of the request
// lead to the DAG from the attempt's, and the latest status of the run, which is not final,
// names the DAG, the worker, and the attempt that claimed it. A check comes
// before the run reports a status of its own, so it needs none.
func (h *Handler) asChildRun(ctx context.Context, run *identityRun, lease *dispatch.DAGRunLease, req *coordinatorv1.MintIdentityTokenRequest) error {
	dagName, runID := req.GetDagName(), req.GetDagRunId()
	dag, err := h.followCalls(ctx, run.DAG, convert.ProtoToDAGCalls(req.GetCalls()))
	if errors.Is(err, errRecordUnread) {
		return status.Error(codes.Unavailable, err.Error())
	}
	if err != nil {
		return status.Errorf(codes.PermissionDenied, "%s: the DAG-run %s of the DAG %q: %v", identityTokenDenied, runID, dagName, err)
	}
	root := run.Root
	if root.Zero() {
		root = lease.DAGRun
	}
	run.Run = identity.Run{DAG: dag, ID: runID, Root: root}
	run.status = nil
	if req.GetCheckOnly() {
		return nil
	}
	child, err := h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, root, runID)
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

// checkIdentity reports why no run of dag could get a token of the identity
// connection called name, which dag declares.
func (h *Handler) checkIdentity(ctx context.Context, dag *ir.DAG, name string) error {
	signer, err := h.identitySigner(ctx)
	if err != nil {
		return err
	}
	wanted := identity.TokenRequest{Connection: name}
	for _, use := range dag.UsedIdentities() {
		if use.Identity.Connection == name {
			wanted.Step = use.Step
			break
		}
	}
	if _, err := signer.Check(ctx, identity.Run{DAG: dag}, wanted); err != nil {
		return connectionRPCError(err, codes.InvalidArgument)
	}
	return nil
}
