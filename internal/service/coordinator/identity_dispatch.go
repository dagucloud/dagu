// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"

	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Spec 116, "Tokens on Workers". A worker dispatches the child runs of its
// runs, and an identity token tells a cloud which DAG a run runs. So what a
// dispatch says about the DAG counts only as far as the coordinator's records
// show it.

// errUntracedIdentity refuses a dispatch that traceDispatch cannot trace.
var errUntracedIdentity = errors.New("a worker may not start this run, which uses an identity")

// recordOrigin sets the file and the identity workspace that the record of the
// run of task holds for dag, its definition. Those of a DAG that names an
// identity are what the coordinator's own record of the definition holds.
// Without one, only a root run, which the server starts, takes them from the
// task, and the file must hold the definition alone: any other text can be a
// part of a file that has another workspace. A child run then counts as inline
// and gets the workspace of the run that calls it.
func (h *Handler) recordOrigin(ctx context.Context, task *coordinatorv1.Task, dag *ir.DAG) {
	defined := dag.IdentityWorkspace
	dag.SourceFile, dag.IdentityWorkspace = task.SourceFile, nil
	signer := h.identitySigner(ctx)
	if signer == nil || !holdsIdentity(dag) {
		return
	}
	// A run gets no token when a label given at its start names another
	// workspace, so the record holds those too.
	for _, label := range ir.NewLabels(splitTaskLabels(task.Labels)) {
		if !slices.Contains(dag.Labels, label) {
			dag.Labels = append(dag.Labels, label)
		}
	}
	if known := h.recordedDAG(ctx, signer, task, dag.Name); known != nil {
		dag.SourceFile, dag.IdentityWorkspace = known.SourceFile, known.IdentityWorkspace
		return
	}
	dag.SourceFile = ""
	switch {
	case task.ParentDagRunId != "":
		if parent := h.parentAttempt(ctx, task); parent != nil {
			if caller, err := parent.ReadDAG(ctx); err == nil && caller != nil {
				dag.IdentityWorkspace = caller.IdentityWorkspace
			}
		}
	case task.SourceFile == "":
		dag.IdentityWorkspace = defined
	case fileHolds(task.SourceFile, []byte(task.Definition)):
		dag.SourceFile, dag.IdentityWorkspace = task.SourceFile, defined
	}
}

// parentAttempt returns the latest attempt of the run that task names as its
// parent, or nil without a record of it.
func (h *Handler) parentAttempt(ctx context.Context, task *coordinatorv1.Task) dagrun.Attempt {
	attempt, _, err := h.resolveLatestAttempt(ctx, task.ParentDagRunName, task.ParentDagRunId, taskRoot(task))
	if err != nil {
		return nil
	}
	return attempt
}

// recordedDAG returns the DAG called dagName that the coordinator recorded, or
// reads from the namespace's DAGs, with the definition of task: that of an
// earlier attempt of the run, or for a child run one that its root run or its
// parent run calls. It returns nil without one.
func (h *Handler) recordedDAG(ctx context.Context, signer *identity.Signer, task *coordinatorv1.Task, dagName string) *ir.DAG {
	holds := func(known *ir.DAG, err error) bool {
		// A record made while workload identity was off names no identity, and
		// its file was not checked.
		return err == nil && holdsIdentity(known) && bytes.Equal(known.YamlData, []byte(task.Definition))
	}
	// A run keeps its definition when it is retried after an edit.
	if earlier, err := h.latestAttempt(ctx, task, dagName); err == nil {
		if known, err := earlier.ReadDAG(ctx); holds(known, err) {
			return known
		}
	}
	if task.ParentDagRunId == "" {
		return nil
	}
	callers := []dagrun.Attempt{h.parentAttempt(ctx, task)}
	if root, err := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, taskRoot(task)); err == nil {
		callers = append(callers, root)
	}
	for _, caller := range callers {
		if caller == nil {
			continue
		}
		if known, err := h.authorizedDAG(ctx, caller, dagName, identityTokenDenied); holds(known, err) {
			return known
		}
	}
	if h.stores(ctx).DAGRepository == nil {
		return nil
	}
	ids := []string{task.Target}
	// A worker can write files outside of the DAG directories, such as logs.
	if inDAGDirectory(signer, dagName, task.SourceFile) && fileHolds(task.SourceFile, []byte(task.Definition)) {
		ids = append(ids, task.SourceFile)
	}
	for _, id := range ids {
		if known, err := h.stores(ctx).DAGRepository.GetDetails(ctx, id, persis.DAGLoadOptions{}); holds(known, err) {
			return known
		}
	}
	return nil
}

func taskRoot(task *coordinatorv1.Task) ir.DAGRunRef {
	return ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
}

// traceDispatch returns DAGRunLease.Traced of the run that task starts, whose
// attempt is prepared. It refuses a run of a DAG that names an identity when
// the caller has a worker certificate and the records do not show that a run of
// that worker calls the DAG. Whoever holds the peer token acts as the server.
func (h *Handler) traceDispatch(ctx context.Context, task *coordinatorv1.Task, prepared *preparedDispatchAttempt) (bool, error) {
	if h.identitySigner(ctx) == nil {
		return false, nil
	}
	if h.callerCertificate(ctx) == nil {
		return true, nil
	}
	if prepared == nil {
		return false, nil
	}
	dag, err := prepared.attempt.ReadDAG(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to read the DAG of the prepared attempt: %w", err)
	}
	untraced := h.checkCaller(ctx, task, dag)
	if untraced != nil && holdsIdentity(dag) {
		return false, fmt.Errorf("%w: %w", errUntracedIdentity, untraced)
	}
	return untraced == nil, nil
}

// checkCaller reports why the records do not show that a run of the calling
// worker calls dag, which the attempt of task recorded.
func (h *Handler) checkCaller(ctx context.Context, task *coordinatorv1.Task, dag *ir.DAG) error {
	if task.ParentDagRunId == "" {
		return errors.New("a worker starts only child runs")
	}
	leases, err := h.parentLeases(ctx, task)
	if err != nil {
		return err
	}
	untraced := fmt.Errorf("the worker was given no run of the root run %s", task.RootDagRunId)
	for _, lease := range leases {
		if lease.CertificateID != h.callerCertificateID(ctx) || !lease.Traced || lease.Namespace != scopeOf(ctx) ||
			lease.Root != taskRoot(task) || !lease.IsFresh(h.clock().UTC(), h.staleLeaseThreshold) {
			continue
		}
		if untraced = h.checkCalls(ctx, &lease, dag); untraced == nil {
			return nil
		}
	}
	return untraced
}

// parentLeases returns the leases that can be of the attempt whose process
// dispatches task. The status of the parent run names the lease. A child run
// that has just started in the process may have none yet, so any lease can be
// the one.
func (h *Handler) parentLeases(ctx context.Context, task *coordinatorv1.Task) ([]dispatch.DAGRunLease, error) {
	_, parent, err := h.resolveLatestAttempt(ctx, task.ParentDagRunName, task.ParentDagRunId, taskRoot(task))
	if err != nil || h.dagRunLeaseStore == nil {
		return h.listLeases(ctx)
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, parent.EffectiveClaimKey())
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []dispatch.DAGRunLease{*lease}, nil
}

// checkCalls reports how dag differs from what the DAG of the attempt of lease
// calls by the same name.
func (h *Handler) checkCalls(ctx context.Context, lease *dispatch.DAGRunLease, dag *ir.DAG) error {
	attempt, err := h.authorizedAttempt(ctx, lease, "a newer attempt replaced the worker's")
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	parent, err := h.authorizedDAG(ctx, attempt, "", "")
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	known := h.calledDAG(ctx, parent, dag.Name)
	if known == nil {
		return undeclaredChild(parent.Name, dag.Name)
	}
	if !bytes.Equal(known.YamlData, dag.YamlData) {
		return errors.New("its definition is not the one that the coordinator holds")
	}
	if !sameBaseConfig(dag, parent) && !sameBaseConfig(dag, known) {
		return errors.New("its base config is not the one that the coordinator holds")
	}
	return nil
}

// calledDAG returns the DAG called name that a step of parent runs by a name
// that it spells out, or that a DAG so called runs in the same way. A step with
// nodes runs its own DAG. It returns nil without such a step, also for a DAG
// that only stands in the file of parent.
func (h *Handler) calledDAG(ctx context.Context, parent *ir.DAG, name string) *ir.DAG {
	type call struct{ file, name string }
	visited := make(map[call]struct{})
	// file is the DAG whose file holds dag.
	var find func(file, dag *ir.DAG) *ir.DAG
	find = func(file, dag *ir.DAG) (found *ir.DAG) {
		eachOwnStep(dag, func(step *ir.Step) {
			if found != nil {
				return
			}
			if step.SubDAG == nil {
				if step.Nodes != nil && dag.Name == name {
					found = dag
				}
				return
			}
			next := call{file: file.Name, name: step.SubDAG.Name}
			if _, ok := visited[next]; ok {
				return
			}
			visited[next] = struct{}{}
			child, local := file.LocalDAG(next.name)
			childFile := file
			if !local {
				if h.stores(ctx).DAGRepository == nil {
					return
				}
				var err error
				if child, err = h.stores(ctx).DAGRepository.GetDetails(ctx, next.name, persis.DAGLoadOptions{}); err != nil {
					return
				}
				childFile = child
			}
			if child.Name == name {
				found = child
				return
			}
			found = find(childFile, child)
		})
		return found
	}
	return find(parent, parent)
}

// undeclaredChild says what a call of a child DAG needs for the coordinator to
// see it in the definition of parent.
func undeclaredChild(parent, child string) error {
	return fmt.Errorf("the DAG %q does not spell out the name %q of the child DAG, as when an expression gives it: write the name in the step, or run the parent on the server's host",
		parent, child)
}

// sameBaseConfig reports whether a and b recorded base configs with the same
// values.
func sameBaseConfig(a, b *ir.DAG) bool {
	if bytes.Equal(a.BaseConfigData, b.BaseConfigData) {
		return true
	}
	left, leftErr := spec.BaseConfigValues(a.BaseConfigData)
	right, rightErr := spec.BaseConfigValues(b.BaseConfigData)
	return leftErr == nil && rightErr == nil && reflect.DeepEqual(left, right)
}

// inDAGDirectory reports whether a token of signer names the DAG called name
// by its file, and not as an inline spec.
func inDAGDirectory(signer *identity.Signer, name, file string) bool {
	return identity.DAGFile{Path: file, Name: name, DAGsDir: signer.DAGsDir, LibraryDir: signer.LibraryDir}.Ref().Source != identity.DAGSourceInline
}

// holdsIdentity reports whether dag, or a DAG defined in its file, names an
// identity.
func holdsIdentity(dag *ir.DAG) bool {
	found := false
	eachLocalDAG(dag, func(current *ir.DAG) { found = found || current.NamesIdentity() })
	return found
}

// fileHolds reports whether file is a regular file that holds definition alone.
func fileHolds(file string, definition []byte) bool {
	if file == "" || len(definition) == 0 {
		return false
	}
	// A dispatch can name any path, such as that of a device.
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(definition)) {
		return false
	}
	data, err := fileutil.ReadFile(file)
	return err == nil && bytes.Equal(data, definition)
}
