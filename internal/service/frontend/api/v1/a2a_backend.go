// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/a2ainbound"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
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
	lock    sync.Mutex
	waiters int
}

func (m *a2aAdmissions) acquire(key string) func() {
	m.mu.Lock()
	hold := m.held[key]
	if hold == nil {
		hold = &a2aHold{}
		m.held[key] = hold
	}
	hold.waiters++
	m.mu.Unlock()
	hold.lock.Lock()
	return func() {
		hold.lock.Unlock()
		m.mu.Lock()
		if hold.waiters--; hold.waiters == 0 {
			delete(m.held, key)
		}
		m.mu.Unlock()
	}
}

// scoped gives ctx the caller's access to the default project while projects
// are on, as the REST routes do, so project grants decide the checks below.
func (b a2aBackend) scoped(ctx context.Context) context.Context {
	a := b.api
	if a.projectRequests == nil {
		return ctx
	}
	if _, ok := projectScopeFrom(ctx); ok {
		return ctx
	}
	access, err := a.projectAccessFor(ctx, project.DefaultName)
	if err != nil {
		return ctx
	}
	return withProjectScope(ctx, access)
}

// a2aAdmissionWait bounds how long a replay waits for the request that is
// still admitting the same message.
const a2aAdmissionWait = 5 * time.Second

func triggerSubject(s a2ainbound.Subject) *ir.TriggerSubject {
	return &ir.TriggerSubject{Type: s.Type, ID: s.ID}
}

func (b a2aBackend) MayRun(ctx context.Context, entry a2apub.Entry) bool {
	ctx = b.scoped(ctx)
	if b.api.isAllowed(config.PermissionRunDAGs) != nil {
		return false
	}
	return b.api.requireExecuteForWorkspace(ctx, dagWorkspaceName(entry.Target)) == nil
}

func (b a2aBackend) Admit(ctx context.Context, entry a2apub.Entry, adm a2ainbound.Admission) error {
	a := b.api
	ctx = b.scoped(ctx)
	if !b.MayRun(ctx, entry) {
		return a2ainbound.ErrAgentNotFound
	}
	defer b.admitting.acquire(entry.Target.Name + "/" + adm.RunID)()
	// The registry loaded the target for this request, as a REST enqueue does.
	dag := entry.Target
	if err := a.checkProjectDAGRun(ctx, entry.DAG, dag); err != nil {
		return err
	}
	ref := ir.NewDAGRunRef(dag.Name, adm.RunID)
	_, err := a.dagRunRepository.FindAttempt(ctx, ref)
	switch {
	case err == nil, errors.Is(err, dagrun.ErrNoStatusData):
		return b.replay(ctx, dag, ref, adm)
	case !errors.Is(err, dagrun.ErrDAGRunIDNotFound):
		return err
	}
	if entry.Retired {
		return a2ainbound.ErrRetired
	}
	if err := a.requireAdmission(); err != nil {
		return err
	}
	if err := a.checkServiceRun(ctx, dag, adm.RunID); err != nil {
		return fmt.Errorf("%w: %s", a2ainbound.ErrBusy, "the DAG of the agent is a service that already runs")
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
		return invalidParams(err)
	}
	profileName, err := a.runProfileForDAG(ctx, entry.DAG, dagWorkspaceName(dag), nil)
	if err != nil {
		return err
	}
	slot, err := a.resolveRequestedSlot(dag, profileName, nil)
	if err != nil {
		return invalidParams(err)
	}
	if err := a.checkDates(dag, profileName, slot); err != nil {
		return invalidParams(err)
	}
	err = a.enqueuePreparedDAGRunIn(ctx, a.defaultRunQueue(), dag, adm.Params, adm.RunID,
		ir.TriggerTypeA2A, profileName, false, nil, nil, slot,
		func(req *intake.QueueRequest) {
			req.TriggerSubject = triggerSubject(adm.Subject)
			req.RetryDisabled = true
			req.A2AContextID = adm.ContextID
		})
	return invalidParams(err)
}

// invalidParams marks a request error that the client can fix.
func invalidParams(err error) error {
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusBadRequest {
		return fmt.Errorf("%w: %s", a2ainbound.ErrInvalidParams, apiErr.Message)
	}
	return err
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
		return fmt.Errorf("%w: %s", a2ainbound.ErrInvalidParams, err.Error())
	}
	if !slices.Equal(resolved.Params, status.ParamsList) {
		return a2ainbound.ErrParamsConflict
	}
	return nil
}

// admittedStatus reads the status of a run another request is still admitting:
// its attempt exists a moment before its queued status does.
func (b a2aBackend) admittedStatus(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	timeout := time.NewTimer(a2aAdmissionWait)
	defer timeout.Stop()
	for {
		status, err := b.api.dagRunMgr.GetSavedStatus(ctx, ref)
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
	ctx = b.scoped(ctx)
	subject, ok := a2ainbound.SubjectFrom(ctx)
	if !ok || ir.ValidateDAGRunID(runID) != nil {
		return nil, a2ainbound.ErrTaskNotFound
	}
	ref := ir.NewDAGRunRef(entry.Target.Name, runID)
	status, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, a2ainbound.ErrTaskNotFound
	}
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
	run := &a2ainbound.Run{Status: status}
	if !status.Status.IsSuccess() {
		return run, nil
	}
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	if run.DAG, err = attempt.ReadDAG(ctx); err != nil {
		return nil, fmt.Errorf("read DAG of run %s: %w", runID, err)
	}
	return run, nil
}

func (b a2aBackend) Cancel(ctx context.Context, entry a2apub.Entry, runID string) error {
	a := b.api
	ctx = b.scoped(ctx)
	run, err := b.Run(ctx, entry, runID, a2ainbound.AccessExecute)
	if err != nil {
		return err
	}
	if run.Status.Status.IsTerminal() {
		return a2ainbound.ErrNotCancelable
	}
	name := entry.Target.Name
	if run.Status.Status == ir.NotStarted || run.Status.Status == ir.Queued {
		_, err = a.DequeueDAGRun(ctx, api.DequeueDAGRunRequestObject{Name: name, DagRunId: runID})
	} else {
		_, err = a.TerminateDAGRun(ctx, api.TerminateDAGRunRequestObject{Name: name, DagRunId: runID})
	}
	if err == nil {
		return nil
	}
	// The run can have ended, or a queued run can have started, while the
	// cancel was on its way.
	if again, readErr := b.Run(ctx, entry, runID, a2ainbound.AccessExecute); readErr == nil {
		if again.Status.Status.IsTerminal() {
			return a2ainbound.ErrNotCancelable
		}
		if again.Status.Status != ir.NotStarted && again.Status.Status != ir.Queued &&
			(run.Status.Status == ir.NotStarted || run.Status.Status == ir.Queued) {
			_, err = a.TerminateDAGRun(ctx, api.TerminateDAGRunRequestObject{Name: name, DagRunId: runID})
			if err == nil {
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
