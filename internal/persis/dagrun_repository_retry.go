// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

type dagRunRetryCandidateLister interface {
	ListRetryCandidates(ctx context.Context, from TimeInUTC) ([]*ir.DAGRunStatus, error)
}

// ListRetryCandidates returns failed latest attempts eligible for retry scanning.
func (r *DAGRunRepository) ListRetryCandidates(ctx context.Context, from TimeInUTC) ([]*ir.DAGRunStatus, error) {
	if lister, ok := r.store.(dagRunRetryCandidateLister); ok {
		return lister.ListRetryCandidates(ctx, from)
	}
	return r.ListStatuses(ctx, DAGRunListOptions{
		From:      from,
		Statuses:  []ir.Status{ir.Failed},
		Unbounded: true,
	})
}

type dagRunRetryStatusReader interface {
	LatestRetryStatus(ctx context.Context, ref ir.DAGRunRef, attemptID string, from TimeInUTC) (*ir.DAGRunStatus, error)
}

// LatestRetryStatus returns the status that decides whether the top-level run
// ref gets an automatic retry: that of its latest attempt holding one. It
// returns nil when a dequeue hid an attempt newer than that one, which
// leaves the run no automatic retry. It returns dagrun.ErrDAGRunIDNotFound
// when the run is gone or was created before from, and dagrun.ErrNoStatusData
// when no attempt holds a status yet, or when attemptID, unless empty, names
// an attempt that the run does not list or lists as newer than that one. A
// store that keeps no hidden attempts returns the status of the run's latest
// attempt, wherever the run's age and whatever attemptID.
func (r *DAGRunRepository) LatestRetryStatus(ctx context.Context, ref ir.DAGRunRef, attemptID string, from TimeInUTC) (*ir.DAGRunStatus, error) {
	if reader, ok := r.store.(dagRunRetryStatusReader); ok {
		return reader.LatestRetryStatus(ctx, ref, attemptID, from)
	}
	attempt, err := r.store.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return readRetryStatus(ctx, attempt)
}

// ResolveRetryPath resolves the ancestry of a persisted child DAG run.
func (r *DAGRunRepository) ResolveRetryPath(
	ctx context.Context,
	root ir.DAGRunRef,
	targetRunID string,
	stepName string,
) (dagrun.RetryPath, *ir.DAGRunStatus, error) {
	return r.resolveStepPath(ctx, root, targetRunID, stepName, false)
}

// ResolveResumePath resolves the ancestry of a persisted child DAG run that the
// runs above it wait on, so that they take its result. Unlike a retry, it can go
// through a step that repeats, to the latest child DAG runs of that step.
func (r *DAGRunRepository) ResolveResumePath(
	ctx context.Context,
	root ir.DAGRunRef,
	targetRunID string,
	stepName string,
) (dagrun.RetryPath, *ir.DAGRunStatus, error) {
	return r.resolveStepPath(ctx, root, targetRunID, stepName, true)
}

func (r *DAGRunRepository) resolveStepPath(
	ctx context.Context, root ir.DAGRunRef, targetRunID, stepName string, resume bool,
) (dagrun.RetryPath, *ir.DAGRunStatus, error) {
	if r == nil {
		return dagrun.RetryPath{}, nil, errors.New("retry path: DAG-run repository is not configured")
	}
	if root.Zero() || targetRunID == "" || stepName == "" {
		return dagrun.RetryPath{}, nil, fmt.Errorf(
			"%w: root run, child run, and step are required",
			dagrun.ErrInvalidRetryPath,
		)
	}

	rootAttempt, err := r.FindAttempt(ctx, root)
	if err != nil {
		return dagrun.RetryPath{}, nil, fmt.Errorf("find root DAG run: %w", err)
	}
	rootStatus, err := readRetryStatus(ctx, rootAttempt)
	if err != nil {
		return dagrun.RetryPath{}, nil, fmt.Errorf("read root DAG run: %w", err)
	}

	path, runs, err := r.resolvePath(ctx, root, rootStatus, targetRunID, resume)
	if err != nil {
		return dagrun.RetryPath{}, nil, err
	}
	targetStatus := runs[len(runs)-1].Status
	targetNode, err := targetStatus.NodeByName(stepName)
	if err != nil {
		return dagrun.RetryPath{}, nil, fmt.Errorf("%w: %s in DAG run %s", dagrun.ErrRetryStepNotFound, stepName, targetRunID)
	}
	path.Step = targetNode.Step.Name
	return path, targetStatus, nil
}

// RetryPathRun is a resolved child attempt and the status read from it.
type RetryPathRun struct {
	Attempt dagrun.Attempt
	Status  *ir.DAGRunStatus
}

// ResolveRetryPathFromStatus resolves the child path beneath the supplied
// root snapshot. It returns the same child attempts used to verify ancestry,
// in path order, so callers can read their definitions without a second lookup.
// The caller validates and sets the leaf step.
func (r *DAGRunRepository) ResolveRetryPathFromStatus(
	ctx context.Context, root ir.DAGRunRef, rootStatus *ir.DAGRunStatus, targetRunID string,
) (dagrun.RetryPath, []RetryPathRun, error) {
	return r.resolvePath(ctx, root, rootStatus, targetRunID, false)
}

func (r *DAGRunRepository) resolvePath(
	ctx context.Context, root ir.DAGRunRef, rootStatus *ir.DAGRunStatus, targetRunID string, resume bool,
) (dagrun.RetryPath, []RetryPathRun, error) {
	if r == nil || root.Zero() || rootStatus == nil || rootStatus.DAGRunID != root.ID || targetRunID == "" {
		return dagrun.RetryPath{}, nil, fmt.Errorf("%w: root status and child run are required", dagrun.ErrInvalidRetryPath)
	}

	targetAttempt, err := r.FindSubAttempt(ctx, root, targetRunID)
	if err != nil {
		return dagrun.RetryPath{}, nil, fmt.Errorf("find child DAG run %s: %w", targetRunID, err)
	}
	targetStatus, err := readRetryStatus(ctx, targetAttempt)
	if err != nil {
		return dagrun.RetryPath{}, nil, fmt.Errorf("read child DAG run %s: %w", targetRunID, err)
	}

	var reversed []dagrun.RetryHop
	runs := []RetryPathRun{{Attempt: targetAttempt, Status: targetStatus}}
	current := targetStatus
	seen := make(map[string]struct{})
	// refused is why the path cannot pass a step. A replaced run above that step
	// matters more, so the walk goes on to the root.
	var refused error
	for current.DAGRunID != root.ID {
		if _, ok := seen[current.DAGRunID]; ok {
			return dagrun.RetryPath{}, nil, fmt.Errorf(
				"%w: cycle at DAG run %s",
				dagrun.ErrInvalidRetryPath,
				current.DAGRunID,
			)
		}
		seen[current.DAGRunID] = struct{}{}

		parentRef := current.Parent
		if parentRef.ID == "" {
			return dagrun.RetryPath{}, nil, fmt.Errorf(
				"%w: DAG run %s has no parent",
				dagrun.ErrInvalidRetryPath,
				current.DAGRunID,
			)
		}

		var parentStatus *ir.DAGRunStatus
		if parentRef.ID == root.ID {
			parentStatus = rootStatus
		} else {
			parentAttempt, findErr := r.FindSubAttempt(ctx, root, parentRef.ID)
			if findErr != nil {
				return dagrun.RetryPath{}, nil, fmt.Errorf(
					"%w: find parent DAG run %s: %w",
					dagrun.ErrInvalidRetryPath,
					parentRef.ID,
					findErr,
				)
			}
			parentStatus, err = readRetryStatus(ctx, parentAttempt)
			if err != nil {
				return dagrun.RetryPath{}, nil, fmt.Errorf(
					"%w: read parent DAG run %s: %w",
					dagrun.ErrInvalidRetryPath,
					parentRef.ID,
					err,
				)
			}
			runs = append(runs, RetryPathRun{Attempt: parentAttempt, Status: parentStatus})
		}

		node := retryParentNode(parentStatus, current.DAGRunID)
		switch {
		case node == nil && isReplaced(parentStatus, current.DAGRunID):
			return dagrun.RetryPath{}, nil, fmt.Errorf("%w: %s in DAG run %s", dagrun.ErrReplacedRun, current.DAGRunID, parentRef.ID)
		case refused != nil:
		case node == nil:
			refused = fmt.Errorf(
				"%w: parent DAG run %s does not reference child %s",
				dagrun.ErrInvalidRetryPath,
				parentRef.ID,
				current.DAGRunID,
			)
		case node.Step.SubDAG == nil:
			refused = fmt.Errorf(
				"%w: step %s in DAG run %s is not a sub-DAG",
				dagrun.ErrInvalidRetryPath,
				node.Step.Name,
				parentRef.ID,
			)
		default:
			repeats := node.Step.RepeatPolicy.RepeatMode != ""
			latest := slices.ContainsFunc(node.SubRuns, func(run ir.SubDAGRun) bool { return run.DAGRunID == current.DAGRunID })
			// A step that repeats, or that an agent chose again, waits on its latest
			// child runs, so a resume can go through it to one of those.
			resumable := resume && latest
			if (repeats || len(node.SubRunsRepeated) > 0) && !resumable {
				refused = fmt.Errorf(
					"%w: step %s in DAG run %s repeats",
					dagrun.ErrRepeatingStepTarget,
					node.Step.Name,
					parentRef.ID,
				)
			}
			reversed = append(reversed, dagrun.RetryHop{
				Step:  node.Step.Name,
				RunID: current.DAGRunID,
			})
		}
		current = parentStatus
	}
	if refused != nil {
		return dagrun.RetryPath{}, nil, refused
	}

	if len(reversed) == 0 {
		return dagrun.RetryPath{}, nil, fmt.Errorf(
			"%w: target %s is not a child DAG run",
			dagrun.ErrInvalidRetryPath,
			targetRunID,
		)
	}
	slices.Reverse(reversed)
	slices.Reverse(runs)
	return dagrun.RetryPath{Hops: reversed}, runs, nil
}

func readRetryStatus(ctx context.Context, attempt dagrun.Attempt) (*ir.DAGRunStatus, error) {
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status == nil {
		return nil, dagrun.ErrNoStatusData
	}
	return status, nil
}

// isReplaced reports whether a push-back or a retry of an earlier step replaced
// the child run childRunID of status.
func isReplaced(status *ir.DAGRunStatus, childRunID string) bool {
	return slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool {
		return node != nil && node.ReplacedSubRuns != nil &&
			slices.ContainsFunc(node.ReplacedSubRuns.SubRuns, func(run ir.SubDAGRun) bool { return run.DAGRunID == childRunID })
	})
}

func retryParentNode(status *ir.DAGRunStatus, childRunID string) *ir.Node {
	for _, node := range status.Nodes {
		if node == nil {
			continue
		}
		for _, run := range node.SubRuns {
			if run.DAGRunID == childRunID {
				return node
			}
		}
		for _, run := range node.SubRunsRepeated {
			if run.DAGRunID == childRunID {
				return node
			}
		}
	}
	return nil
}
