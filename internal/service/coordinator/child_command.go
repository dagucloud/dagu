// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/rerun"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const childRunDenied = "change of the child run denied"

// ChildRunClient changes the child runs that wait below a DAG run on a worker, and
// checks whether a step of an ended one can be retried. An error from the coordinator
// keeps its gRPC status.
type ChildRunClient interface {
	// ChangeChildRun sends req to owner, or to any coordinator when owner is empty.
	ChangeChildRun(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ChangeChildRunRequest) (*coordinatorv1.ChangeChildRunResponse, error)
}

var _ ChildRunClient = (*clientImpl)(nil)

func (cli *clientImpl) ChangeChildRun(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ChangeChildRunRequest) (resp *coordinatorv1.ChangeChildRunResponse, err error) {
	err = cli.callOwnerOrAny(ctx, owner, "child run", func(ctx context.Context, _ serviceregistry.HostInfo, client *client) (err error) {
		resp, err = client.client.ChangeChildRun(ctx, req)
		return err
	})
	return resp, err
}

// ChangeChildRun does for a DAG run on a worker what the run does itself on the
// server's host. The caller proves that it runs the DAG run now. Everything else,
// the command included, comes from the records of the coordinator. Only a retry is the
// caller's, since it changes nothing here.
func (h *Handler) ChangeChildRun(ctx context.Context, req *coordinatorv1.ChangeChildRunRequest) (*coordinatorv1.ChangeChildRunResponse, error) {
	caller := req.GetCaller()
	lease, err := h.dispatchLease(ctx, relayIdentity{
		workerID: caller.GetWorkerId(), attemptKey: caller.GetAttemptKey(), attemptID: caller.GetAttemptId(), claimToken: caller.GetClaimToken(),
	}, childRunDenied)
	if err != nil {
		return nil, err
	}
	if ctx, err = h.inNamespace(ctx, lease.Namespace); err != nil {
		return nil, err
	}
	root := leaseRoot(lease)
	attempt, _, err := h.resolveLatestAttempt(ctx, root.Name, req.GetDagRunId(), root)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, status.Error(codes.PermissionDenied, childRunDenied)
	}
	if err != nil {
		return nil, status.Error(codes.Unavailable, "failed to read the DAG run: "+err.Error())
	}
	// Under the lock, the DAG run cannot park or end, after which its sender or a retry
	// changes the child run.
	unlock, locked := persis.LockRun(ctx, attempt)
	defer unlock()
	run, err := attempt.ReadStatusUncached(ctx)
	if err != nil || !locked {
		return nil, status.Error(codes.Unavailable, "the status of the DAG run cannot be read now")
	}
	if run.Status != ir.Running || !lease.MatchesClaim(run.EffectiveClaimKey(), run.WorkerID) {
		return nil, status.Error(codes.PermissionDenied, childRunDenied)
	}

	var cmd dagrun.Command
	if req.GetRetry() != nil {
		if cmd, err = convert.ProtoToCommand(req.GetRetry()); err != nil || !cmd.Reruns() || !cmd.Target.InChild() {
			return nil, status.Error(codes.InvalidArgument, "the retry names no step of a child run")
		}
	} else {
		open, _, readErr := loggedCommands(ctx, attempt, run.Answers)
		i := slices.IndexFunc(open, func(cmd dagrun.Command) bool { return cmd.ID == req.GetCommandId() })
		if i < 0 && readErr != nil {
			return nil, status.Error(codes.Unavailable, "the commands of the DAG run cannot be read now")
		}
		if i < 0 {
			// Its sender has withdrawn it.
			return &coordinatorv1.ChangeChildRunResponse{Refusal: dagrun.RefusedStale}, nil
		}
		if cmd = open[i]; !cmd.Target.InChild() || !cmd.ChangesWaiting() {
			return &coordinatorv1.ChangeChildRunResponse{Refusal: dagrun.RefusedUnsupported}, nil
		}
	}
	if err := h.checkChildPath(ctx, root, run, cmd.Target.Path); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}

	repo := h.stores(ctx).DAGRunRepository
	read := func(runID string) (*ir.DAGRunStatus, error) { return readChildRun(ctx, repo, root, runID) }
	resp := &coordinatorv1.ChangeChildRunResponse{}
	resp.Refusal, resp.Blocker, err = rerun.ChildRefusal(ctx, cmd, read)
	if err == nil && resp.Refusal == "" && !req.GetCheckOnly() && !cmd.Reruns() {
		childKey := h.runKey(ctx, cmd.Target.Path[len(cmd.Target.Path)-1].RunID)
		held := h.runLocks.lock(childKey)
		defer h.runLocks.unlock(childKey, held)
		resp.GoesOn, resp.Refusal, err = rerun.ChangeChild(ctx, cmd, read, func(child *ir.DAGRunStatus, mutate func(*ir.DAGRunStatus) error) (bool, error) {
			_, swapped, err := repo.CompareAndSwapLatestAttemptStatus(
				ctx, child.DAGRun(), child.AttemptID, child.Status, mutate, persis.DAGRunCompareAndSwapOptions{RootDAGRun: root})
			return swapped, err
		})
	}
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return resp, nil
}

// watchChangedChildren lets a scheduler continue the child runs that commands changed
// and that run, which waits now, has not taken again, since the worker got no response
// from ChangeChildRun.
func (h *Handler) watchChangedChildren(ctx context.Context, run *ir.DAGRunStatus, commands []dagrun.Command) {
	root := cmp.Or(run.Root, run.DAGRun())
	repo := h.stores(ctx).DAGRunRepository
	for _, cmd := range commands {
		if !cmd.Target.InChild() || !cmd.ChangesWaiting() {
			continue
		}
		child, err := readChildRun(ctx, repo, root, cmd.Target.Path[len(cmd.Target.Path)-1].RunID)
		if err != nil {
			logger.Warn(ctx, "Failed to read a changed child run of a DAG run that waits", tag.RunID(run.DAGRunID), tag.Error(err))
			continue
		}
		// The next attempt of a child run starts without its answers.
		if child.Status != ir.Waiting && dagrun.Answered(child.Answers, cmd) {
			dagrun.WatchResume(ctx, repo.ResumeWatches(), child, dagrun.ResumeWatch{
				Root: root, Step: cmd.Target.Step, WhenReady: child.Status == ir.Rejected,
			})
		}
	}
}

func readChildRun(ctx context.Context, repo *persis.DAGRunRepository, root ir.DAGRunRef, runID string) (*ir.DAGRunStatus, error) {
	attempt, err := repo.FindSubAttempt(ctx, root, runID)
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatusUncached(ctx)
}

// checkChildPath returns an error unless path leads from run, a DAG run below root,
// to one of its child runs, as the stored statuses tell.
func (h *Handler) checkChildPath(ctx context.Context, root ir.DAGRunRef, run *ir.DAGRunStatus, path []dagrun.RetryHop) error {
	rootStatus := run
	if run.DAGRunID != root.ID {
		var err error
		if _, rootStatus, err = h.resolveLatestAttempt(ctx, root.Name, root.ID, root); err != nil {
			return fmt.Errorf("read the root DAG run: %w", err)
		}
	}
	resolved, _, err := h.stores(ctx).DAGRunRepository.ResolveRetryPathFromStatus(ctx, root, rootStatus, path[len(path)-1].RunID)
	if err != nil {
		return err
	}
	// The run that the last hop before path leads to has the first call of path.
	above := len(resolved.Hops) - len(path)
	from := root.ID
	if above > 0 {
		from = resolved.Hops[above-1].RunID
	}
	if above < 0 || from != run.DAGRunID || !slices.Equal(resolved.Hops[above:], path) {
		return fmt.Errorf("%w: the command names another path to the child run", dagrun.ErrInvalidRetryPath)
	}
	return nil
}
