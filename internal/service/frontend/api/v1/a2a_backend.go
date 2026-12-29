// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/a2ainbound"
	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/service/namespaceaccess"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// a2aBackend gives the A2A agents of one namespace access to its runs,
// queues, and permissions. It applies the checks of the REST routes it
// stands in for.
type a2aBackend struct {
	api *API
	// access is the caller's access to the API's namespace.
	access    namespaceaccess.Access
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

// scoped gives ctx the caller's access to the backend's namespace, as the
// REST routes do, so the role there decides the checks below and audit
// entries name the namespace.
func (b a2aBackend) scoped(ctx context.Context) context.Context {
	return withAuditNamespace(withNamespaceScope(ctx, b.access), b.access.Namespace)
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

func (b a2aBackend) Admit(ctx context.Context, entry a2apub.Entry, adm a2ainbound.Admission) (string, error) {
	a := b.api
	ctx = b.scoped(ctx)
	if !b.MayRun(ctx, entry) {
		return "", a2ainbound.ErrAgentNotFound
	}
	// Run IDs are scoped to a DAG of one namespace. The key holds no day, and
	// the clock is read under it, so a copy that arrives later finds the run
	// of an earlier one across midnight too.
	key, _ := json.Marshal([]string{b.access.Namespace.ID, entry.Target.Name, adm.Subject.Type, adm.Subject.ID, adm.MessageID})
	release, err := b.admitting.acquire(ctx, string(key))
	if err != nil {
		return "", err
	}
	defer release()
	now := time.Now().UTC()
	runID := a2ainbound.RunID(adm.Subject, adm.MessageID, now)
	// The registry loaded the target for this request, as a REST enqueue does.
	dag := entry.Target
	for _, id := range []string{a2ainbound.RunID(adm.Subject, adm.MessageID, now.AddDate(0, 0, -1)), runID} {
		ref := ir.NewDAGRunRef(dag.Name, id)
		_, err = a.dagRunRepository.FindAttempt(ctx, ref)
		switch {
		case err == nil, errors.Is(err, dagrun.ErrNoStatusData):
			return b.replay(ctx, dag, ref, adm)
		case !errors.Is(err, dagrun.ErrDAGRunIDNotFound):
			return "", err
		}
	}
	if entry.Retired {
		return "", a2ainbound.ErrRetired
	}
	if reason, closed := a.admission.Closed(); closed {
		return "", fmt.Errorf("%w: %s", a2ainbound.ErrBusy, reason)
	}
	if dag.Disabled {
		return "", fmt.Errorf("%w: the DAG of the agent is disabled", a2ainbound.ErrBusy)
	}
	if err := a.checkNewRun(ctx, dag, runID); err != nil {
		return "", fmt.Errorf("%w: the DAG of the agent is a service that already runs", a2ainbound.ErrBusy)
	}
	if !a.config.Queues.Enabled {
		return "", fmt.Errorf("%w: queues are disabled in configuration", a2ainbound.ErrBusy)
	}
	err = b.enqueue(ctx, entry, dag, runID, adm)
	if errors.Is(err, dagrun.ErrDAGRunAlreadyExists) {
		return b.replay(ctx, dag, ir.NewDAGRunRef(dag.Name, runID), adm)
	}
	if err != nil {
		return "", err
	}
	return runID, nil
}

// enqueue queues the run as an ordinary enqueue does, with the attributes of
// an A2A run.
func (b a2aBackend) enqueue(ctx context.Context, entry a2apub.Entry, dag *ir.DAG, runID string, adm a2ainbound.Admission) error {
	a := b.api
	if err := launchParamsError(adm.Params); err != nil {
		return invalidParams(ctx, err)
	}
	profileName, err := a.runProfileForDAG(ctx, definitionName(entry.DAG), nil)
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
	contextID := cmp.Or(adm.ContextID, runID)
	contextKey := a2ainbound.ContextKey(adm.Subject, b.access.Namespace.ID, entry.ID, contextID)
	err = a.enqueuePreparedDAGRunIn(ctx, a.defaultRunQueue(), dag, adm.Params, runID,
		ir.TriggerTypeA2A, profileName, false, nil, nil, slot,
		func(req *intake.QueueRequest) {
			req.TriggerSubject = triggerSubject(adm.Subject)
			req.RetryDisabled = true
			// Stored even when the message has none, so every attempt of the
			// run reads the contextId GetTask reports, a resume included.
			req.A2AContextID = contextID
			req.A2AContextKey = contextKey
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
func (b a2aBackend) replay(ctx context.Context, dag *ir.DAG, ref ir.DAGRunRef, adm a2ainbound.Admission) (string, error) {
	a := b.api
	status, err := b.admittedStatus(ctx, ref)
	if err != nil {
		return "", err
	}
	if status.TriggerSubject == nil || *status.TriggerSubject != *triggerSubject(adm.Subject) {
		return "", fmt.Errorf("run %s exists without the subject of the message", ref.ID)
	}
	resolved, err := spec.ResolveRuntimeParams(ctx, dag, adm.Params, spec.ResolveRuntimeParamsOptions{
		BaseConfig: a.config.Paths.BaseConfig,
		DAGsDir:    a.config.Paths.DAGsDir,
	})
	if err != nil {
		return "", fmt.Errorf("%w: the parameters of the message no longer resolve", a2ainbound.ErrInvalidParams)
	}
	if !slices.Equal(withoutDeferred(resolved.Params, resolved.DeferredParams), withoutDeferred(status.ParamsList, resolved.DeferredParams)) {
		return "", a2ainbound.ErrParamsConflict
	}
	return ref.ID, nil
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
	ctx = b.scoped(ctx)
	subject, ok := a2ainbound.SubjectFrom(ctx)
	if !ok || ir.ValidateDAGRunID(runID) != nil {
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
	ctx = b.scoped(ctx)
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
	if err = stop(run.Status.Status); err == nil {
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
	ctx = b.scoped(ctx)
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
