// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/a2ainbound"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// A2ABackend returns the access of A2A agents to runs, queues, and
// permissions. It applies the checks of the REST routes it stands in for.
func (a *API) A2ABackend() a2ainbound.Backend {
	return a2aBackend{api: a, admitting: &a2aAdmissions{held: map[string]*a2aHold{}}}
}

type a2aBackend struct {
	api       *API
	admitting *a2aAdmissions
}

// a2aAdmissions serializes the admissions of one message in this process, so
// a replay answers only after the first request committed or rolled back its
// run. Requests of other processes rely on the bounded wait of admittedStatus.
type a2aAdmissions struct {
	mu   sync.Mutex
	held map[string]*a2aHold
}

type a2aHold struct {
	slot    chan struct{}
	waiters int
}

// acquire waits for the admission of the same message in this process to end,
// for at most a2aAdmissionWait and while ctx lives.
func (m *a2aAdmissions) acquire(ctx context.Context, key string) (func(), error) {
	m.mu.Lock()
	hold := m.held[key]
	if hold == nil {
		hold = &a2aHold{slot: make(chan struct{}, 1)}
		m.held[key] = hold
	}
	hold.waiters++
	m.mu.Unlock()
	leave := func() {
		m.mu.Lock()
		if hold.waiters--; hold.waiters == 0 {
			delete(m.held, key)
		}
		m.mu.Unlock()
	}
	timeout := time.NewTimer(a2aAdmissionWait)
	defer timeout.Stop()
	select {
	case hold.slot <- struct{}{}:
		return func() {
			<-hold.slot
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	case <-timeout.C:
		leave()
		return nil, errors.New("timed out waiting for the admission of the same message")
	}
}

// scoped gives ctx the caller's access to the default project while projects
// are on, as the REST routes do, so project grants decide the checks below
// and audit entries name the project. A caller with no access to that project
// gets no scope and is refused.
func (b a2aBackend) scoped(ctx context.Context) (context.Context, bool) {
	a := b.api
	if a.projectRequests == nil {
		return ctx, true
	}
	if _, ok := projectScopeFrom(ctx); ok {
		return ctx, true
	}
	access, err := a.projectAccessFor(ctx, project.DefaultName)
	if err != nil {
		return ctx, false
	}
	return withAuditProject(withProjectScope(ctx, access), access.Project), true
}

// a2aAdmissionWait bounds how long a replay waits for the request that is
// still admitting the same message.
const a2aAdmissionWait = 5 * time.Second

func triggerSubject(s a2ainbound.Subject) *ir.TriggerSubject {
	return &ir.TriggerSubject{Type: s.Type, ID: s.ID}
}

func (b a2aBackend) MayRun(ctx context.Context, entry a2apub.Entry) bool {
	ctx, ok := b.scoped(ctx)
	if !ok || b.api.isAllowed(config.PermissionRunDAGs) != nil {
		return false
	}
	// A library DAG cannot be queued, so its agent is not offered.
	if b.api.checkProjectDAGRun(ctx, entry.DAG, entry.Target) != nil {
		return false
	}
	return b.api.requireExecuteForWorkspace(ctx, dagWorkspaceName(entry.Target)) == nil
}

func (b a2aBackend) Admit(ctx context.Context, entry a2apub.Entry, adm a2ainbound.Admission) error {
	a := b.api
	ctx, scoped := b.scoped(ctx)
	if !scoped || !b.MayRun(ctx, entry) {
		return a2ainbound.ErrAgentNotFound
	}
	release, err := b.admitting.acquire(ctx, entry.Target.Name+"/"+adm.RunID)
	if err != nil {
		return err
	}
	defer release()
	// The registry loaded the target for this request, as a REST enqueue does.
	dag := entry.Target
	if err := a.checkProjectDAGRun(ctx, entry.DAG, dag); err != nil {
		return err
	}
	ref := ir.NewDAGRunRef(dag.Name, adm.RunID)
	_, err = a.dagRunRepository.FindAttempt(ctx, ref)
	switch {
	case err == nil, errors.Is(err, dagrun.ErrNoStatusData):
		return b.replay(ctx, dag, ref, adm)
	case !errors.Is(err, dagrun.ErrDAGRunIDNotFound):
		return err
	}
	if entry.Retired {
		return a2ainbound.ErrRetired
	}
	if reason, closed := a.admission.Closed(); closed {
		return fmt.Errorf("%w: %s", a2ainbound.ErrBusy, reason)
	}
	if err := a.checkServiceRun(ctx, dag, adm.RunID); err != nil {
		return fmt.Errorf("%w: the DAG of the agent is a service that already runs", a2ainbound.ErrBusy)
	}
	if !a.config.Queues.Enabled {
		return fmt.Errorf("%w: queues are disabled in configuration", a2ainbound.ErrBusy)
	}
	err = b.enqueue(ctx, entry, dag, adm)
	if errors.Is(err, dagrun.ErrDAGRunAlreadyExists) {
		return b.replay(ctx, dag, ref, adm)
	}
	return err
}

// enqueue queues the run as an ordinary enqueue does, with the attributes of
// an A2A run.
func (b a2aBackend) enqueue(ctx context.Context, entry a2apub.Entry, dag *ir.DAG, adm a2ainbound.Admission) error {
	a := b.api
	if err := launchParamsError(adm.Params); err != nil {
		return invalidParams(ctx, err)
	}
	profileName, err := a.runProfileForDAG(ctx, definitionName(entry.DAG), dagWorkspaceName(dag), nil)
	if err != nil {
		return err
	}
	slot, err := a.resolveRequestedSlot(dag, profileName, nil)
	if err != nil {
		return invalidParams(ctx, err)
	}
	if err := a.checkDates(dag, profileName, slot); err != nil {
		return invalidParams(ctx, err)
	}
	err = a.enqueuePreparedDAGRunIn(ctx, a.defaultRunQueue(), dag, adm.Params, adm.RunID,
		ir.TriggerTypeA2A, profileName, false, nil, nil, slot,
		func(req *intake.QueueRequest) {
			req.TriggerSubject = triggerSubject(adm.Subject)
			req.RetryDisabled = true
			req.A2AContextID = adm.ContextID
		})
	return invalidParams(ctx, err)
}

// invalidParams marks a request error that the client can fix. The reason can
// hold output of the DAG's parameter evaluators, so the client gets none of
// it; the card's input schema says what is accepted.
func invalidParams(ctx context.Context, err error) error {
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusBadRequest {
		logger.Warn(ctx, "A2A message refused", tag.Error(err))
		return fmt.Errorf("%w: the parameters do not match the input schema of the agent", a2ainbound.ErrInvalidParams)
	}
	return err
}

// definitionName is the settings name of a DAG reference of a publishing
// file: the reference without a leading ./ and without a YAML extension.
func definitionName(ref string) string {
	name := strings.TrimPrefix(path.Clean(ref), "./")
	return strings.TrimSuffix(strings.TrimSuffix(name, ".yaml"), ".yml")
}

// replay answers a message whose run exists: the same params are the same
// message, other params reuse the messageId.
func (b a2aBackend) replay(ctx context.Context, dag *ir.DAG, ref ir.DAGRunRef, adm a2ainbound.Admission) error {
	a := b.api
	status, err := b.admittedStatus(ctx, ref)
	if err != nil {
		return err
	}
	if status.TriggerSubject == nil || *status.TriggerSubject != *triggerSubject(adm.Subject) {
		return fmt.Errorf("run %s exists without the subject of the message", ref.ID)
	}
	resolved, err := spec.ResolveRuntimeParams(ctx, dag, adm.Params, spec.ResolveRuntimeParamsOptions{
		BaseConfig: a.config.Paths.BaseConfig,
		DAGsDir:    a.config.Paths.DAGsDir,
	})
	if err != nil {
		return fmt.Errorf("%w: the parameters of the message no longer resolve", a2ainbound.ErrInvalidParams)
	}
	if !slices.Equal(withoutDeferred(resolved.Params, resolved.DeferredParams), withoutDeferred(status.ParamsList, resolved.DeferredParams)) {
		return a2ainbound.ErrParamsConflict
	}
	return nil
}

// withoutDeferred drops the params whose value the run computes as it starts,
// such as ${context.run.id} or dates, which a later resolution cannot repeat.
func withoutDeferred(params, deferred []string) []string {
	if len(deferred) == 0 {
		return params
	}
	return slices.DeleteFunc(slices.Clone(params), func(param string) bool {
		name, _, _ := strings.Cut(param, "=")
		return slices.Contains(deferred, name)
	})
}

func (b a2aBackend) storedStatus(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	attempt, err := b.api.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatus(ctx)
}

// admittedStatus reads the status of a run another request is still admitting:
// its attempt exists a moment before its queued status does.
func (b a2aBackend) admittedStatus(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	timeout := time.NewTimer(a2aAdmissionWait)
	defer timeout.Stop()
	for {
		// The stored status is read as it is: nothing is repaired before the
		// caller is known to own the run.
		status, err := b.storedStatus(ctx, ref)
		if !errors.Is(err, dagrun.ErrNoStatusData) {
			return status, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (b a2aBackend) Run(ctx context.Context, entry a2apub.Entry, runID string, access a2ainbound.Access) (*a2ainbound.Run, error) {
	a := b.api
	ctx, scoped := b.scoped(ctx)
	subject, ok := a2ainbound.SubjectFrom(ctx)
	if !scoped || !ok || ir.ValidateDAGRunID(runID) != nil {
		return nil, a2ainbound.ErrTaskNotFound
	}
	ref := ir.NewDAGRunRef(entry.Target.Name, runID)
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, a2ainbound.ErrTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	// The stored status decides ownership and access; only an authorized read
	// of an active run may repair a stale status.
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status.TriggerSubject == nil || *status.TriggerSubject != *triggerSubject(subject) {
		return nil, a2ainbound.ErrTaskNotFound
	}
	if access == a2ainbound.AccessExecute {
		err = errors.Join(a.isAllowed(config.PermissionRunDAGs), a.requireDAGRunStatusExecute(ctx, status))
	} else {
		err = a.requireDAGRunStatusVisible(ctx, status)
	}
	if err != nil {
		return nil, a2ainbound.ErrTaskNotFound
	}
	if status.Status == ir.Running {
		if status, err = a.dagRunMgr.GetSavedStatus(ctx, ref); err != nil {
			return nil, err
		}
	}
	run := &a2ainbound.Run{Status: status}
	if !status.Status.IsSuccess() {
		return run, nil
	}
	if run.DAG, err = attempt.ReadDAG(ctx); err != nil {
		return nil, fmt.Errorf("read DAG of run %s: %w", runID, err)
	}
	return run, nil
}

func (b a2aBackend) Cancel(ctx context.Context, entry a2apub.Entry, runID string) error {
	a := b.api
	ctx, scoped := b.scoped(ctx)
	if !scoped {
		return a2ainbound.ErrTaskNotFound
	}
	run, err := b.Run(ctx, entry, runID, a2ainbound.AccessExecute)
	if err != nil {
		return err
	}
	if run.Status.Status.IsTerminal() {
		return a2ainbound.ErrNotCancelable
	}
	name := entry.Target.Name
	stop := func(status ir.Status) error {
		if status == ir.NotStarted || status == ir.Queued {
			_, err := a.DequeueDAGRun(ctx, api.DequeueDAGRunRequestObject{Name: name, DagRunId: runID})
			return err
		}
		_, err := a.TerminateDAGRun(ctx, api.TerminateDAGRunRequestObject{Name: name, DagRunId: runID})
		return err
	}
	err = stop(run.Status.Status)
	if err == nil {
		// A run that ended on its own while the stop was on its way is not a
		// canceled one.
		if after, readErr := b.Run(ctx, entry, runID, a2ainbound.AccessExecute); readErr == nil &&
			after.Status.Status.IsTerminal() && after.Status.Status != ir.Aborted {
			return a2ainbound.ErrNotCancelable
		}
		return nil
	}
	// The run can have ended, started, or resumed while the cancel was on its
	// way; a run in another active state is cancelled as that state asks.
	if again, readErr := b.Run(ctx, entry, runID, a2ainbound.AccessExecute); readErr == nil {
		if again.Status.Status.IsTerminal() {
			return a2ainbound.ErrNotCancelable
		}
		if again.Status.Status != run.Status.Status {
			if err = stop(again.Status.Status); err == nil {
				return nil
			}
		}
	}
	return cancelError(err)
}

// cancelError maps what the REST dequeue and stop answer to the errors of
// CancelTask: a missing or forbidden run is not found, a run in another state
// is not cancelable, and anything else is an internal failure.
func cancelError(err error) error {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.HTTPStatus {
	case http.StatusNotFound, http.StatusForbidden:
		return a2ainbound.ErrTaskNotFound
	case http.StatusConflict:
		return a2ainbound.ErrNotCancelable
	case http.StatusBadRequest:
		if apiErr.Code == api.ErrorCodeNotRunning || strings.HasPrefix(apiErr.Message, "DAGRun status is not queued") {
			return a2ainbound.ErrNotCancelable
		}
	}
	return err
}

func (b a2aBackend) Audit(ctx context.Context, action string, entry a2apub.Entry, runID string) {
	ctx, _ = b.scoped(ctx)
	details := map[string]any{
		"agent":      entry.ID,
		"dag_name":   entry.Target.Name,
		"dag_run_id": runID,
	}
	if subject, ok := a2ainbound.SubjectFrom(ctx); ok {
		details["subject_type"] = subject.Type
		details["subject_id"] = subject.ID
	}
	b.api.logAudit(ctx, audit.CategoryDAG, action, details)
}
