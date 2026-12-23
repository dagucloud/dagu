// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Spec 116, "Tokens on Workers". A worker dispatches the child runs of its
// runs, and an identity token tells a cloud which DAG a run runs. So what a
// dispatch says about the DAG counts only as far as the coordinator's records
// show it.

// maxCalls bounds the calls that one request makes the coordinator follow.
const maxCalls = 100

var (
	// errUntracedIdentity refuses a dispatch whose calls the records do not show.
	errUntracedIdentity = errors.New("a worker may not start this run, which uses an identity")
	// errChangedDefinition refuses a run of another definition than the records
	// have for its call.
	errChangedDefinition = errors.New("its definition is not the one that the coordinator holds; if its file changed, start the root run again")
	errNoCalls           = errors.New("the worker did not say which calls lead to it: a worker starts only child runs, and one of an earlier version must be upgraded")
	errTooManyCalls      = fmt.Errorf("more than %d calls lead to it", maxCalls)
	// errRecordUnread is a failed read of a record or a DAG file, which shows
	// nothing about a run. The caller can try again.
	errRecordUnread = errors.New("the coordinator could not read a record or a DAG file")
	// errCalledFileInvalid refuses a run until its DAG file is fixed.
	errCalledFileInvalid = errors.New("the file of a called DAG cannot be loaded")
)

// recordOrigin sets the files and the identity workspace that the record of the
// run of task holds for dag, its definition. latest is the latest attempt of a
// root run, or nil without one. Those of a DAG that uses an identity are what
// the coordinator's own records hold: that of an earlier attempt of the run, or
// for a child run that of its call. Only a root run without a record, which the
// server starts, takes them from the task, and the file must hold the
// definition alone: any other text can be a part of a file that has another
// workspace. It fails when the records do not show the call of a child run.
func (h *Handler) recordOrigin(ctx context.Context, task *coordinatorv1.Task, dag *ir.DAG, latest dagrun.Attempt) error {
	defined := dag.IdentityWorkspace
	dag.SourceFile, dag.IdentityFile, dag.IdentityWorkspace = task.SourceFile, "", nil
	if task.SourceFile != "" {
		dag.IdentityFile = task.IdentityFile
	}
	if h.identitySigner(ctx) == nil {
		return nil
	}
	child := task.ParentDagRunId != ""
	if !holdsIdentity(dag) {
		// A retry of a run whose task names no file, such as that of a
		// backfill, stays the same root to the child runs that have one.
		if task.SourceFile == "" && !child {
			earlier, err := recordedDAG(ctx, latest, task)
			if err != nil {
				return err
			}
			if earlier != nil {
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
	if child {
		var err error
		if latest, err = h.latestAttempt(ctx, task, dag.Name); err != nil && !isNoRecord(err) {
			return unread(err)
		}
	}
	// A run keeps its definition when it is retried after an edit. A record
	// made while workload identity was off has no identity, and its file was
	// not checked.
	known, err := recordedDAG(ctx, latest, task)
	if err != nil {
		return err
	}
	if known != nil && !holdsIdentity(known) {
		known = nil
	}
	if known == nil && child {
		if known, err = h.calledByTask(ctx, task); err != nil {
			return untraced(err)
		}
	}
	if known != nil {
		dag.SourceFile, dag.IdentityFile, dag.IdentityWorkspace = known.SourceFile, known.IdentityFile, known.IdentityWorkspace
		return nil
	}
	holds, err := fileHolds(dag.SourceFile, []byte(task.Definition))
	if holds && dag.IdentityFile != "" {
		holds, err = fileHolds(dag.IdentityFile, []byte(task.Definition))
	}
	switch {
	case err != nil:
		return err
	case holds || task.SourceFile == "":
		dag.IdentityWorkspace = defined
	default:
		dag.SourceFile, dag.IdentityFile = "", ""
	}
	return nil
}

// recordedDAG returns the DAG that latest recorded, or nil when it recorded none
// or one with another definition than task.
func recordedDAG(ctx context.Context, latest dagrun.Attempt, task *coordinatorv1.Task) (*ir.DAG, error) {
	if latest == nil {
		return nil, nil
	}
	dag, err := latest.ReadDAG(ctx)
	if err != nil && !isNoRecord(err) {
		return nil, unread(err)
	}
	if err != nil || dag == nil || !bytes.Equal(dag.YamlData, []byte(task.Definition)) {
		return nil, nil
	}
	return dag, nil
}

// isNoRecord reports whether err, that of a read of a run, says that the
// coordinator has no such record.
func isNoRecord(err error) bool {
	return errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, os.ErrNotExist)
}

func unread(err error) error {
	return fmt.Errorf("%w: %w", errRecordUnread, err)
}

// notFollowed reports whether err says that a call could not be followed, and
// not where it leads.
func notFollowed(err error) bool {
	return errors.Is(err, errRecordUnread) || errors.Is(err, errCalledFileInvalid)
}

// untraced refuses a dispatch for err, unless a call could not be followed.
func untraced(err error) error {
	if notFollowed(err) {
		return err
	}
	return fmt.Errorf("%w: %w", errUntracedIdentity, err)
}

// calledByTask returns the DAG that the call of task, a child run, finds. For a
// caller on a worker, the records must show every call that leads to the run.
// A caller on the server's host may compute the name. A DAG that its call does
// not find, such as that of an action, then counts as inline and has the
// workspace of the caller.
func (h *Handler) calledByTask(ctx context.Context, task *coordinatorv1.Task) (*ir.DAG, error) {
	path, root := taskCallPath(task), taskRoot(task)
	if len(path.Calls) == 0 {
		return nil, errNoCalls
	}
	last := path.Calls[len(path.Calls)-1]
	fits := func(known *ir.DAG) bool {
		// The file of a record made while workload identity was off was not
		// checked, and its DAGs have no identity.
		return holdsIdentity(known) && runsDefinition(known, last, []byte(task.Definition))
	}
	if h.callerCertificate(ctx) == nil {
		caller, callerStatus, err := h.recordedRun(ctx, task.ParentDagRunId, root)
		if err != nil && !isNoRecord(err) {
			return nil, unread(err)
		}
		// A worker may not have reported the run yet, which then names none.
		if err == nil && callerStatus.WorkerID != "" && !dispatch.IsRemoteWorkerID(callerStatus.WorkerID) {
			known, err := h.resolveCall(ctx, caller, last)
			if notFollowed(err) {
				return nil, err
			}
			if err == nil && fits(known) {
				return known, nil
			}
			return &ir.DAG{IdentityWorkspace: caller.IdentityWorkspace}, nil
		}
	}
	held, _, err := h.recordedRun(ctx, path.From, root)
	if err != nil {
		return nil, callerError(err, path.From, root)
	}
	known, err := h.followCalls(ctx, held, path.Calls)
	if err != nil {
		return nil, err
	}
	if !fits(known) {
		return nil, errChangedDefinition
	}
	return known, nil
}

// recordedRun returns the DAG and the status that the latest attempt of a run
// below root recorded. The DAG of a run in the process of a worker holds no
// definition.
func (h *Handler) recordedRun(ctx context.Context, runID string, root ir.DAGRunRef) (*ir.DAG, *ir.DAGRunStatus, error) {
	attempt, runStatus, err := h.resolveLatestAttempt(ctx, root.Name, runID, root)
	if err != nil {
		return nil, nil, err
	}
	dag, err := attempt.ReadDAG(ctx)
	if err == nil && (dag == nil || runStatus == nil) {
		err = dagrun.ErrNoStatusData
	}
	return dag, runStatus, err
}

func taskRoot(task *coordinatorv1.Task) ir.DAGRunRef {
	return ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
}

// taskCallPath returns how the run of task came about. What the run does counts
// for its last call.
func taskCallPath(task *coordinatorv1.Task) ir.CallPath {
	path := ir.CallPath{From: task.CalledFrom, Calls: convert.ProtoToDAGCalls(task.Calls)}
	if last := len(path.Calls) - 1; last >= 0 {
		path.Calls[last].NodeStep = task.NodeStep
	}
	return path
}

// startDispatch returns DAGRunLease.Starter of the run that task starts, whose
// attempt is prepared. It refuses a run of a DAG that uses an identity when
// the caller has a worker certificate and the records do not show that a run of
// that worker calls the DAG. For any other DAG it only notes the caller, which
// reads nothing. Whoever holds the peer token acts as the server.
func (h *Handler) startDispatch(ctx context.Context, task *coordinatorv1.Task, prepared *preparedDispatchAttempt) (*dispatch.RunStarter, error) {
	if h.identitySigner(ctx) == nil {
		return nil, nil
	}
	if h.callerCertificate(ctx) == nil {
		return &dispatch.RunStarter{}, nil
	}
	starter := &dispatch.RunStarter{CertificateID: h.callerCertificateID(ctx), CallPath: taskCallPath(task)}
	if prepared == nil || !prepared.holdsIdentity {
		return starter, nil
	}
	dag, err := prepared.attempt.ReadDAG(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read the DAG of the prepared attempt: %w", err)
	}
	if err := h.checkStarter(ctx, starter, taskRoot(task), dag); err != nil {
		return nil, untraced(err)
	}
	return &dispatch.RunStarter{}, nil
}

// checkStarter reports why the records do not show that a run which the worker
// of starter holds, below root, calls dag, the DAG of the run that starter
// started. The same must hold for that run, up to one that the server started.
func (h *Handler) checkStarter(ctx context.Context, starter *dispatch.RunStarter, root ir.DAGRunRef, dag *ir.DAG) error {
	checked := make(map[string]struct{})
	for followed := 0; ; {
		if starter == nil {
			return errors.New("the records do not show who started it")
		}
		if starter.CertificateID == "" {
			return nil
		}
		calls := starter.CallPath.Calls
		if len(calls) == 0 {
			return errNoCalls
		}
		if followed += len(calls); followed > maxCalls {
			return errTooManyCalls
		}
		lease, caller, err := h.heldCaller(ctx, starter, root)
		if err != nil {
			return err
		}
		if _, ok := checked[lease.AttemptKey]; ok {
			return unknownCaller(starter.CallPath.From, root)
		}
		checked[lease.AttemptKey] = struct{}{}
		known, err := h.followCalls(ctx, caller, calls)
		if err != nil {
			return err
		}
		if !runsDefinition(known, calls[len(calls)-1], dag.YamlData) {
			return errChangedDefinition
		}
		if !givesName(calls, known, dag.Name) {
			return fmt.Errorf("its call does not give it the name %q", dag.Name)
		}
		if holdsIdentity(dag) && known.SubjectFile() != dag.SubjectFile() {
			return errors.New("an earlier attempt of the run ran a DAG of another file")
		}
		if !sameBaseConfig(dag, caller) && !sameBaseConfig(dag, known) {
			return errors.New("its base config is not the one that the coordinator holds")
		}
		starter, dag = lease.Starter, caller
	}
}

// heldCaller returns the live lease and the DAG of the run below root that the
// path of starter begins at. The worker of starter must hold it.
func (h *Handler) heldCaller(ctx context.Context, starter *dispatch.RunStarter, root ir.DAGRunRef) (*dispatch.DAGRunLease, *ir.DAG, error) {
	from := starter.CallPath.From
	unknown := unknownCaller(from, root)
	attempt, runStatus, err := h.resolveLatestAttempt(ctx, root.Name, from, root)
	if err != nil {
		return nil, nil, callerError(err, from, root)
	}
	if h.dagRunLeaseStore == nil {
		return nil, nil, unknown
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, runStatus.EffectiveClaimKey())
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return nil, nil, unknown
	}
	if err != nil {
		return nil, nil, unread(err)
	}
	// The status of a run in the process of another names the lease of that one.
	if lease.CertificateID != starter.CertificateID || lease.Namespace != scopeOf(ctx) || lease.Root != root ||
		lease.DAGRun.ID != from || lease.AttemptID != attempt.ID() || !lease.IsFresh(h.clock().UTC(), h.staleLeaseThreshold) {
		return nil, nil, unknown
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil, nil, callerError(err, from, root)
	}
	return lease, dag, nil
}

// followCalls returns the DAG that calls lead to from dag, the recorded DAG of a
// run on a worker. Each call must be spelled out in the DAG that the one before
// it found, and finds a DAG from there alone.
func (h *Handler) followCalls(ctx context.Context, dag *ir.DAG, calls []ir.DAGCall) (*ir.DAG, error) {
	if len(calls) == 0 {
		return nil, errNoCalls
	}
	if len(calls) > maxCalls {
		return nil, errTooManyCalls
	}
	for _, call := range calls {
		if call.NodeStep == "" && !spellsOut(dag, call.Name) {
			return nil, undeclaredChild(dag.Name, call.Name)
		}
		found, err := h.resolveCall(ctx, dag, call)
		if err != nil {
			return nil, err
		}
		if call.NodeStep == "" && ir.NewDAGCall(call.Name, found) != call {
			return nil, errChangedDefinition
		}
		dag = found
	}
	return dag, nil
}

// unknownCaller refuses calls that begin at a run which the worker does not hold.
func unknownCaller(runID string, root ir.DAGRunRef) error {
	return fmt.Errorf("the worker was given no DAG-run %s of the root run %s", runID, root.ID)
}

// callerError is the refusal of unknownCaller when err says that the coordinator
// has no record of the run.
func callerError(err error, runID string, root ir.DAGRunRef) error {
	if isNoRecord(err) {
		return unknownCaller(runID, root)
	}
	return unread(err)
}

// spellsOut reports whether a step of dag runs the DAG called name by that name.
// The run of a dag.enqueue step is not a child run, and the coordinator starts
// it from its own record.
func spellsOut(dag *ir.DAG, name string) bool {
	found := false
	eachOwnStep(dag, func(step *ir.Step) {
		found = found || name != "" && step.SubDAG != nil && step.SubDAG.Name == name &&
			step.ExecutorConfig.Type != ir.ExecutorTypeDAGEnqueue
	})
	return found
}

// resolveCall returns the DAG that call finds from a run of dag: a DAG of the
// same file first, then one of the namespace's DAGs. A step with nodes finds
// its own DAG.
func (h *Handler) resolveCall(ctx context.Context, dag *ir.DAG, call ir.DAGCall) (*ir.DAG, error) {
	if call.NodeStep != "" {
		return dag.NodeStepChild(call.NodeStep)
	}
	if local, ok := dag.LocalDAG(call.Name); ok {
		// It can call the other DAGs of the file.
		local.LocalDAGs = maps.Clone(dag.LocalDAGs)
		delete(local.LocalDAGs, call.Name)
		return local, nil
	}
	if dags := h.stores(ctx).DAGRepository; dags != nil && call.Name != "" {
		found, err := dags.GetDetails(ctx, call.Name, persis.DAGLoadOptions{})
		if err == nil {
			return found, nil
		}
		if !errors.Is(err, persis.ErrDAGNotFound) {
			if ctx.Err() == nil && !spec.IsSourceUnavailable(err) {
				return nil, fmt.Errorf("%w: %w", errCalledFileInvalid, err)
			}
			return nil, unread(err)
		}
	}
	return nil, fmt.Errorf("the coordinator finds no DAG %q", call.Name)
}

// runsDefinition reports whether definition is that of dag, which call found.
// The caller of a step with nodes may run from a copy that holds the other DAGs
// of its file after its own, and the child run of that step uses none of them.
func runsDefinition(dag *ir.DAG, call ir.DAGCall, definition []byte) bool {
	rest, ok := bytes.CutPrefix(definition, dag.YamlData)
	return ok && len(dag.YamlData) > 0 && (len(rest) == 0 || call.NodeStep != "" && bytes.HasPrefix(rest, []byte("---\n")))
}

// givesName reports whether the run that calls lead to, of the DAG known, can
// have name: that in its call, or that of known, which a worker with DAG files
// of its own uses. The child run of a step with nodes has the name of its caller.
func givesName(calls []ir.DAGCall, known *ir.DAG, name string) bool {
	if last := len(calls) - 1; calls[last].NodeStep != "" {
		calls = calls[:last]
	}
	return name == known.Name || len(calls) > 0 && name == calls[len(calls)-1].Name
}

// undeclaredChild says what a call of a child DAG needs for the coordinator to
// see it in the definition of parent.
func undeclaredChild(parent, child string) error {
	if child == "" {
		return fmt.Errorf("the DAG %q runs the child DAG by no name, as an action does", parent)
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

// holdsIdentity reports whether dag, or a DAG defined in its file, uses an
// identity.
func holdsIdentity(dag *ir.DAG) bool {
	found := false
	eachLocalDAG(dag, func(current *ir.DAG) { found = found || current.UsesIdentity() })
	return found
}

// fileHolds reports whether file is a regular file that holds definition alone.
// It fails for a file that exists and cannot be read.
func fileHolds(file string, definition []byte) (bool, error) {
	if file == "" || len(definition) == 0 {
		return false, nil
	}
	info, err := fileutil.Stat(file)
	// A dispatch can name any path, such as that of a device.
	if err == nil && (!info.Mode().IsRegular() || info.Size() != int64(len(definition))) {
		return false, nil
	}
	var data []byte
	if err == nil {
		data, err = fileutil.ReadFile(file)
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, unread(err)
	}
	return bytes.Equal(data, definition), nil
}
