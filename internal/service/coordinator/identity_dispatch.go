// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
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

var (
	// errUntracedIdentity refuses a dispatch that traceDispatch cannot trace.
	errUntracedIdentity = errors.New("a worker may not start this run, which uses an identity")
	// errAmbiguousCall refuses a call that does not tell which DAG file it is
	// for, since the file decides the subject.
	errAmbiguousCall = errors.New("more than one DAG file fits the call")
)

// dagCall is how a step called a child DAG, as a worker tells it.
type dagCall struct {
	// name is the name that the step gives for the DAG. It is empty for a step
	// with nodes, whose child runs run the step's own DAG.
	name string
	// definition is the SHA-256 of the DAG's definition.
	definition [sha256.Size]byte
}

// callOfTask returns the call that task runs. A worker of an earlier version
// gives no name, and the DAG's own name is then the best that is known.
func callOfTask(task *coordinatorv1.Task) dagCall {
	call := dagCall{definition: sha256.Sum256([]byte(task.Definition))}
	if task.NodeStep == "" {
		call.name = cmp.Or(task.CallName, task.Target)
	}
	return call
}

// recordOrigin sets the files and the identity workspace that the record of the
// run of task holds for dag, its definition. Those of a DAG that names an
// identity are what the coordinator's own record of the definition holds.
// Without one, only a root run, which the server starts, takes them from the
// task, and the file must hold the definition alone: any other text can be a
// part of a file that has another workspace. A child run then counts as inline
// and gets the workspace of the run that calls it. It fails when the call fits
// more than one file.
func (h *Handler) recordOrigin(ctx context.Context, task *coordinatorv1.Task, dag *ir.DAG) error {
	defined := dag.IdentityWorkspace
	dag.SourceFile, dag.IdentityWorkspace = task.SourceFile, nil
	signer := h.identitySigner(ctx)
	if signer == nil {
		return nil
	}
	if !holdsIdentity(dag) {
		// A retry of a run whose task names no file, such as that of a
		// backfill, stays the same root to the child runs that have one.
		if task.SourceFile == "" && task.ParentDagRunId == "" {
			if earlier := h.earlierDAG(ctx, task, dag.Name); earlier != nil {
				dag.IdentityFile = earlier.IdentityFile
			}
		}
		return nil
	}
	// A run gets no token when a label given at its start names another
	// workspace, so the record holds those too.
	for _, label := range ir.NewLabels(splitTaskLabels(task.Labels)) {
		if !slices.Contains(dag.Labels, label) {
			dag.Labels = append(dag.Labels, label)
		}
	}
	known, err := h.recordedDAG(ctx, signer, task, dag.Name)
	if err != nil {
		return err
	}
	if known != nil {
		dag.SourceFile, dag.IdentityFile, dag.IdentityWorkspace = known.SourceFile, known.IdentityFile, known.IdentityWorkspace
		return nil
	}
	dag.SourceFile = ""
	switch {
	case task.ParentDagRunId != "":
		if caller := h.recordedParent(ctx, task); caller != nil {
			dag.IdentityWorkspace = caller.IdentityWorkspace
		}
	case task.SourceFile == "":
		dag.IdentityWorkspace = defined
	case fileHolds(task.SourceFile, []byte(task.Definition)):
		dag.SourceFile, dag.IdentityWorkspace = task.SourceFile, defined
	}
	return nil
}

// recordedParent returns the DAG that the latest attempt of the parent run of
// task recorded, or nil without a record of it. The record of a run in the
// process of a worker holds no definition.
func (h *Handler) recordedParent(ctx context.Context, task *coordinatorv1.Task) *ir.DAG {
	attempt, _, err := h.resolveLatestAttempt(ctx, task.ParentDagRunName, task.ParentDagRunId, taskRoot(task))
	if err != nil {
		return nil
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil
	}
	return dag
}

// earlierDAG returns the DAG called dagName that an earlier attempt of the run
// of task recorded, or nil when it had another definition.
func (h *Handler) earlierDAG(ctx context.Context, task *coordinatorv1.Task, dagName string) *ir.DAG {
	attempt, err := h.latestAttempt(ctx, task, dagName)
	if err != nil {
		return nil
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil || dag == nil || !bytes.Equal(dag.YamlData, []byte(task.Definition)) {
		return nil
	}
	return dag
}

// recordedDAG returns the DAG of the run of task as the coordinator recorded
// it, or reads it from the namespace's DAGs: that of an earlier attempt of the
// run, or for a child run the one that its call finds. It returns nil when none
// has the definition of task, and fails when several files do.
func (h *Handler) recordedDAG(ctx context.Context, signer *identity.Signer, task *coordinatorv1.Task, dagName string) (*ir.DAG, error) {
	holds := func(known *ir.DAG) bool {
		// A record made while workload identity was off names no identity, and
		// its file was not checked.
		return known != nil && holdsIdentity(known) && bytes.Equal(known.YamlData, []byte(task.Definition))
	}
	// A run keeps its definition when it is retried after an edit.
	if known := h.earlierDAG(ctx, task, dagName); holds(known) {
		return known, nil
	}
	if task.ParentDagRunId == "" {
		return nil, nil
	}

	call := callOfTask(task)
	var fits []*ir.DAG
	add := func(known *ir.DAG) {
		if holds(known) && !slices.ContainsFunc(fits, func(other *ir.DAG) bool { return sameFile(known, other) }) {
			fits = append(fits, known)
		}
	}
	if parent := h.recordedParent(ctx, task); parent != nil && len(parent.YamlData) > 0 {
		// The record names the caller, so the call finds what it found there.
		known := parent
		if call.name != "" {
			known, _ = h.resolveCall(ctx, parent, call.name)
		}
		if holds(known) {
			return known, nil
		}
	} else if root, err := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, taskRoot(task)); err == nil {
		if caller, err := root.ReadDAG(ctx); err == nil && caller != nil {
			known, err := h.calledDAG(ctx, caller, call)
			if errors.Is(err, errAmbiguousCall) {
				return nil, err
			}
			if err == nil && holds(known) {
				return known, nil
			}
			// An expression can give the name.
			if call.name != "" {
				known, _ = h.resolveCall(ctx, caller, call.name)
				add(known)
			}
		}
	}
	// A worker can write files outside of the DAG directories, such as logs.
	if inDAGDirectory(signer, dagName, task.SourceFile) && fileHolds(task.SourceFile, []byte(task.Definition)) {
		add(h.repositoryDAG(ctx, task.SourceFile))
	}
	switch len(fits) {
	case 0:
		return nil, nil
	case 1:
		return fits[0], nil
	default:
		return nil, ambiguousCall(call.name, fits)
	}
}

func taskRoot(task *coordinatorv1.Task) ir.DAGRunRef {
	return ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
}

// traceDispatch returns DAGRunLease.Trace of the run that task starts, whose
// attempt is prepared. It refuses a run of a DAG that names an identity when
// the caller has a worker certificate and the records do not show that a run of
// that worker calls the DAG. For any other DAG it only notes the caller, which
// reads nothing. Whoever holds the peer token acts as the server.
func (h *Handler) traceDispatch(ctx context.Context, task *coordinatorv1.Task, prepared *preparedDispatchAttempt) (dispatch.RunTrace, error) {
	if h.identitySigner(ctx) == nil {
		return dispatch.RunTrace{}, nil
	}
	if h.callerCertificate(ctx) == nil {
		return dispatch.RunTrace{Traced: true}, nil
	}
	if prepared == nil {
		return dispatch.RunTrace{}, nil
	}
	note := dispatch.RunTrace{
		CertificateID: h.callerCertificateID(ctx),
		Parent:        ir.DAGRunRef{Name: task.ParentDagRunName, ID: task.ParentDagRunId},
		CallName:      callOfTask(task).name,
		NodeStep:      task.NodeStep,
	}
	if !prepared.holdsIdentity {
		return note, nil
	}
	dag, err := prepared.attempt.ReadDAG(ctx)
	if err != nil {
		return dispatch.RunTrace{}, fmt.Errorf("failed to read the DAG of the prepared attempt: %w", err)
	}
	if err := h.checkCaller(ctx, note, taskRoot(task), dag, nil); err != nil {
		return dispatch.RunTrace{}, fmt.Errorf("%w: %w", errUntracedIdentity, err)
	}
	return dispatch.RunTrace{Traced: true}, nil
}

// checkTrace reports why the records do not show why the run of lease exists.
// checked holds the attempt keys of the leases that led to this one.
func (h *Handler) checkTrace(ctx context.Context, lease *dispatch.DAGRunLease, checked []string) error {
	if lease.Trace.Traced {
		return nil
	}
	if lease.Trace.CertificateID == "" || slices.Contains(checked, lease.AttemptKey) {
		return fmt.Errorf("the records do not show who started the DAG-run %s", lease.DAGRun.ID)
	}
	attempt, err := h.authorizedAttempt(ctx, lease, "a newer attempt replaced the worker's")
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	dag, err := h.authorizedDAG(ctx, attempt, "", "")
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	return h.checkCaller(ctx, lease.Trace, lease.Root, dag, append(checked, lease.AttemptKey))
}

// checkCaller reports why the records do not show that a run which the worker
// of note holds, below root, calls dag as note says.
func (h *Handler) checkCaller(ctx context.Context, note dispatch.RunTrace, root ir.DAGRunRef, dag *ir.DAG, checked []string) error {
	if note.Parent.ID == "" {
		return errors.New("a worker starts only child runs")
	}
	leases, err := h.parentLeases(ctx, note.Parent, root)
	if err != nil {
		return err
	}
	call := dagCall{definition: sha256.Sum256(dag.YamlData)}
	if note.NodeStep == "" {
		call.name = note.CallName
	}
	untraced := fmt.Errorf("the worker was given no run of the root run %s", root.ID)
	for _, lease := range leases {
		if lease.CertificateID != note.CertificateID || lease.Namespace != scopeOf(ctx) ||
			lease.Root != root || !lease.IsFresh(h.clock().UTC(), h.staleLeaseThreshold) {
			continue
		}
		if untraced = h.checkTrace(ctx, &lease, checked); untraced != nil {
			continue
		}
		if untraced = h.checkCalls(ctx, &lease, call, dag); untraced == nil {
			return nil
		}
	}
	return untraced
}

// parentLeases returns the leases that can be of the attempt whose process
// started a child run of parent. The status of the parent run names the lease.
// A child run that has just started in the process may have none yet, so any
// lease can be the one.
func (h *Handler) parentLeases(ctx context.Context, parent, root ir.DAGRunRef) ([]dispatch.DAGRunLease, error) {
	_, parentStatus, err := h.resolveLatestAttempt(ctx, parent.Name, parent.ID, root)
	if err != nil || h.dagRunLeaseStore == nil {
		return h.listLeases(ctx)
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, parentStatus.EffectiveClaimKey())
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []dispatch.DAGRunLease{*lease}, nil
}

// checkCalls reports how dag, which a run recorded, differs from what call
// finds from the DAG of the attempt of lease.
func (h *Handler) checkCalls(ctx context.Context, lease *dispatch.DAGRunLease, call dagCall, dag *ir.DAG) error {
	attempt, err := h.authorizedAttempt(ctx, lease, "a newer attempt replaced the worker's")
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	parent, err := h.authorizedDAG(ctx, attempt, "", "")
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	known, err := h.calledDAG(ctx, parent, call)
	if err != nil {
		return err
	}
	if holdsIdentity(dag) && !sameFile(known, dag) {
		return ambiguousCall(call.name, []*ir.DAG{known, dag})
	}
	if !sameBaseConfig(dag, parent) && !sameBaseConfig(dag, known) {
		return errors.New("its base config is not the one that the coordinator holds")
	}
	return nil
}

// calledDAG returns the DAG that call finds: one that a step of parent runs by
// a name that it spells out, or that a DAG so called runs in the same way. A
// step with nodes runs its own DAG. The run of a dag.enqueue step is not a
// child run, and the coordinator starts it from its own record. It fails
// without such a step, also for a DAG that only stands in the file of parent,
// and when the DAGs of several files fit.
func (h *Handler) calledDAG(ctx context.Context, parent *ir.DAG, call dagCall) (*ir.DAG, error) {
	type visit struct{ path, text, name string }
	visited := make(map[visit]struct{})
	var fits []*ir.DAG
	spelled := false
	consider := func(dag *ir.DAG) {
		spelled = true
		if sha256.Sum256(dag.YamlData) == call.definition &&
			!slices.ContainsFunc(fits, func(other *ir.DAG) bool { return sameFile(dag, other) }) {
			fits = append(fits, dag)
		}
	}
	// file is the DAG whose file holds dag.
	var walk func(file, dag *ir.DAG)
	walk = func(file, dag *ir.DAG) {
		eachOwnStep(dag, func(step *ir.Step) {
			switch {
			case step.SubDAG == nil:
				if step.Nodes != nil && call.name == "" {
					consider(dag)
				}
				return
			case step.ExecutorConfig.Type == ir.ExecutorTypeDAGEnqueue:
				return
			}
			next := visit{path: identityFile(file), text: string(file.YamlData), name: step.SubDAG.Name}
			if _, ok := visited[next]; ok {
				return
			}
			visited[next] = struct{}{}
			child, childFile := h.resolveCall(ctx, file, next.name)
			if child == nil {
				return
			}
			if next.name == call.name {
				consider(child)
			}
			walk(childFile, child)
		})
	}
	walk(parent, parent)
	switch {
	case !spelled:
		return nil, undeclaredChild(parent.Name, call.name)
	case len(fits) == 0:
		return nil, errChangedDefinition
	case len(fits) > 1:
		return nil, ambiguousCall(call.name, fits)
	}
	return fits[0], nil
}

// errChangedDefinition refuses a run of another definition than the records
// have for its call.
var errChangedDefinition = errors.New("its definition is not the one that the coordinator holds; if its file changed, start the root run again")

// resolveCall returns the DAG that a step in the file of the DAG file finds by
// name, and the DAG whose file holds that one. Both are nil without one.
func (h *Handler) resolveCall(ctx context.Context, file *ir.DAG, name string) (dag, dagFile *ir.DAG) {
	if local, ok := file.LocalDAG(name); ok {
		return local, file
	}
	found := h.repositoryDAG(ctx, name)
	return found, found
}

// repositoryDAG returns the DAG that id finds among the namespace's DAGs, or
// nil without one.
func (h *Handler) repositoryDAG(ctx context.Context, id string) *ir.DAG {
	if h.stores(ctx).DAGRepository == nil {
		return nil
	}
	dag, err := h.stores(ctx).DAGRepository.GetDetails(ctx, id, persis.DAGLoadOptions{})
	if err != nil {
		return nil
	}
	return dag
}

// identityFile returns the file that names dag in a subject.
func identityFile(dag *ir.DAG) string {
	return cmp.Or(dag.IdentityFile, dag.SourceFile)
}

// sameFile reports whether a and b are the same DAG of the same file.
func sameFile(a, b *ir.DAG) bool {
	return identityFile(a) == identityFile(b) && a.Name == b.Name
}

// ambiguousCall says which files the call of name fits.
func ambiguousCall(name string, fits []*ir.DAG) error {
	files := make([]string, 0, len(fits))
	for _, dag := range fits {
		files = append(files, cmp.Or(identityFile(dag), "an inline spec"))
	}
	return fmt.Errorf("%w of %q: %s; call each by a name of its own", errAmbiguousCall, name, strings.Join(files, ", "))
}

// undeclaredChild says what a call of a child DAG needs for the coordinator to
// see it in the definition of parent.
func undeclaredChild(parent, child string) error {
	if child == "" {
		return fmt.Errorf("the DAG %q has no step that runs the child DAG by a name or on nodes", parent)
	}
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
