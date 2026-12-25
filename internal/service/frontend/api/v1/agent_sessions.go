// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/computerhost"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

const (
	managedAgentOwnerStaleThreshold = 30 * time.Second
	openCodeAgentProvider           = "opencode"
)

type agentSessionActionClass uint8

const (
	agentSessionActionBadRequest agentSessionActionClass = iota
	agentSessionActionNotFound
	agentSessionActionConflict
	// agentSessionActionAPIError carries its own HTTP status, such as a
	// failed authorization check.
	agentSessionActionAPIError
)

type agentSessionActionError struct {
	notFound bool
	conflict bool
	message  string
}

func (e *agentSessionActionError) Error() string { return e.message }

func classifyAgentSessionAction(err error) agentSessionActionClass {
	if _, ok := errors.AsType[*Error](err); ok {
		return agentSessionActionAPIError
	}
	var actionErr *agentSessionActionError
	if !errors.As(err, &actionErr) {
		return agentSessionActionBadRequest
	}
	if actionErr.notFound {
		return agentSessionActionNotFound
	}
	if actionErr.conflict {
		return agentSessionActionConflict
	}
	return agentSessionActionBadRequest
}

// RespondDAGRunStepAgentInteraction records an answer and resumes the managed session.
func (a *API) RespondDAGRunStepAgentInteraction(ctx context.Context, request api.RespondDAGRunStepAgentInteractionRequestObject) (api.RespondDAGRunStepAgentInteractionResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	response, err := a.respondAgentInteraction(ctx, ir.NewDAGRunRef(request.Name, request.DagRunId), "", request.StepName, request.InteractionId, request.Body)
	if err != nil {
		switch classifyAgentSessionAction(err) {
		case agentSessionActionAPIError:
			return nil, err
		case agentSessionActionNotFound:
			return &api.RespondDAGRunStepAgentInteraction404JSONResponse{Code: api.ErrorCodeNotFound, Message: err.Error()}, nil
		case agentSessionActionConflict:
			return &api.RespondDAGRunStepAgentInteraction409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		case agentSessionActionBadRequest:
			fallthrough
		default:
			return &api.RespondDAGRunStepAgentInteraction400JSONResponse{Code: api.ErrorCodeBadRequest, Message: err.Error()}, nil
		}
	}
	return (*api.RespondDAGRunStepAgentInteraction200JSONResponse)(&response), nil
}

// RespondSubDAGRunStepAgentInteraction records an answer for a sub DAG-run session.
func (a *API) RespondSubDAGRunStepAgentInteraction(ctx context.Context, request api.RespondSubDAGRunStepAgentInteractionRequestObject) (api.RespondSubDAGRunStepAgentInteractionResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	response, err := a.respondAgentInteraction(ctx, ir.NewDAGRunRef(request.Name, request.DagRunId), request.SubDAGRunId, request.StepName, request.InteractionId, request.Body)
	if err != nil {
		switch classifyAgentSessionAction(err) {
		case agentSessionActionAPIError:
			return nil, err
		case agentSessionActionNotFound:
			return &api.RespondSubDAGRunStepAgentInteraction404JSONResponse{Code: api.ErrorCodeNotFound, Message: err.Error()}, nil
		case agentSessionActionConflict:
			return &api.RespondSubDAGRunStepAgentInteraction409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		case agentSessionActionBadRequest:
			fallthrough
		default:
			return &api.RespondSubDAGRunStepAgentInteraction400JSONResponse{Code: api.ErrorCodeBadRequest, Message: err.Error()}, nil
		}
	}
	return (*api.RespondSubDAGRunStepAgentInteraction200JSONResponse)(&response), nil
}

// RestartDAGRunStepAgentSession discards a lost session and queues a clean run.
func (a *API) RestartDAGRunStepAgentSession(ctx context.Context, request api.RestartDAGRunStepAgentSessionRequestObject) (api.RestartDAGRunStepAgentSessionResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	response, err := a.restartAgentSession(ctx, ir.NewDAGRunRef(request.Name, request.DagRunId), "", request.StepName)
	if err != nil {
		switch classifyAgentSessionAction(err) {
		case agentSessionActionAPIError:
			return nil, err
		case agentSessionActionNotFound:
			return &api.RestartDAGRunStepAgentSession404JSONResponse{Code: api.ErrorCodeNotFound, Message: err.Error()}, nil
		case agentSessionActionConflict:
			return &api.RestartDAGRunStepAgentSession409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		case agentSessionActionBadRequest:
			fallthrough
		default:
			return &api.RestartDAGRunStepAgentSession400JSONResponse{Code: api.ErrorCodeBadRequest, Message: err.Error()}, nil
		}
	}
	return (*api.RestartDAGRunStepAgentSession200JSONResponse)(&response), nil
}

// RestartSubDAGRunStepAgentSession discards a lost sub DAG-run session and queues a clean run.
func (a *API) RestartSubDAGRunStepAgentSession(ctx context.Context, request api.RestartSubDAGRunStepAgentSessionRequestObject) (api.RestartSubDAGRunStepAgentSessionResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	response, err := a.restartAgentSession(ctx, ir.NewDAGRunRef(request.Name, request.DagRunId), request.SubDAGRunId, request.StepName)
	if err != nil {
		switch classifyAgentSessionAction(err) {
		case agentSessionActionAPIError:
			return nil, err
		case agentSessionActionNotFound:
			return &api.RestartSubDAGRunStepAgentSession404JSONResponse{Code: api.ErrorCodeNotFound, Message: err.Error()}, nil
		case agentSessionActionConflict:
			return &api.RestartSubDAGRunStepAgentSession409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		case agentSessionActionBadRequest:
			fallthrough
		default:
			return &api.RestartSubDAGRunStepAgentSession400JSONResponse{Code: api.ErrorCodeBadRequest, Message: err.Error()}, nil
		}
	}
	return (*api.RestartSubDAGRunStepAgentSession200JSONResponse)(&response), nil
}

// loadAgentStatus returns the run that an agent session action writes, the
// root run or the sub DAG-run, and its status once the run is ready for a
// manual step mutation.
func (a *API) loadAgentStatus(ctx context.Context, root ir.DAGRunRef, subDAGRunID string) (ir.DAGRunRef, *ir.DAGRunStatus, error) {
	var (
		mutationRef ir.DAGRunRef
		status      *ir.DAGRunStatus
		attempt     dagrun.Attempt
		err         error
	)
	if subDAGRunID == "" {
		mutationRef = root
		status, err = a.dagRunMgr.GetSavedStatus(ctx, root)
		if err == nil {
			attempt, err = a.dagRunRepository.FindAttempt(ctx, root)
		}
	} else {
		mutationRef, status, err = a.getReferencedDAGRunStatusWithRef(ctx, root, subDAGRunID, "")
		if err == nil {
			attempt, err = a.getReferencedAttempt(ctx, root, subDAGRunID, status.Name)
		}
	}
	if err != nil {
		return ir.DAGRunRef{}, nil, &agentSessionActionError{notFound: true, message: "DAG-run not found"}
	}
	workspaceName, err := workspaceNameForAttempt(ctx, attempt)
	if err != nil {
		return ir.DAGRunRef{}, nil, err
	}
	if err := a.requireExecuteForWorkspace(ctx, workspaceName); err != nil {
		return ir.DAGRunRef{}, nil, err
	}
	status, err = a.waitForManualStepMutationReady(ctx, attempt, status)
	if err != nil {
		return ir.DAGRunRef{}, nil, err
	}
	return mutationRef, status, nil
}

// requireAgentOwnerAvailable verifies that the host that owns the agent session
// of a waiting step of status can resume it. ref is the run that status is stored
// under: a sub DAG-run is stored under its root.
func (a *API) requireAgentOwnerAvailable(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, stepName string) error {
	node, err := agentSessionNode(status, stepName)
	if err != nil {
		return err
	}
	if node.Status != ir.NodeWaiting {
		return nil
	}
	session := node.AgentSession
	label := dagrun.AgentProviderLabel(session.Provider)
	workerID := session.OwnerWorkerID
	if localAgentSession(session) {
		switch session.Provider {
		case browserhost.AgentProvider:
			return a.requireLocalBrowserSession(ctx, ref, status, stepName)
		case computerhost.AgentProvider:
			return a.requireLocalComputerSession(ctx, ref, status, stepName)
		}
		message := "The server that owns this OpenCode session is unavailable; the interaction remains pending"
		if a.openCodeHost != nil {
			hostConfig, hostErr := a.openCodeHost.Ensure()
			if hostErr != nil {
				return &agentSessionActionError{conflict: true, message: "The managed OpenCode service is temporarily unavailable; the interaction remains pending"}
			}
			if err := a.requireRunHost(ctx, ref, status, session); err != nil {
				return err
			}
			available, probeErr := opencodehost.SessionAvailable(ctx, hostConfig, session.Directory, session.SessionID)
			if probeErr != nil {
				return &agentSessionActionError{conflict: true, message: "The managed OpenCode session could not be verified; the interaction remains pending"}
			}
			if available {
				return nil
			}
		}
		a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
		return &agentSessionActionError{conflict: true, message: message}
	}
	message := fmt.Sprintf("The worker that owns this %s session is unavailable; the interaction remains pending", label)
	if a.workerHeartbeatStore == nil {
		a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
		return &agentSessionActionError{conflict: true, message: message}
	}
	record, heartbeatErr := a.workerHeartbeatStore.Get(ctx, workerID)
	if heartbeatErr == nil && record != nil && time.Since(record.LastHeartbeatTime()) < managedAgentOwnerStaleThreshold {
		return nil
	}
	if heartbeatErr != nil && !errors.Is(heartbeatErr, dispatch.ErrWorkerHeartbeatNotFound) {
		return &agentSessionActionError{conflict: true, message: "The owning worker could not be verified; the interaction remains pending"}
	}
	a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
	return &agentSessionActionError{conflict: true, message: message}
}

// localAgentSession reports whether no worker owns session.
func localAgentSession(session *ir.AgentSession) bool {
	return session.OwnerWorkerID == "" || session.OwnerWorkerID == "local"
}

// requireRunHost verifies that the run that owns status, which is stored under ref,
// can reach the OpenCode server of this host. A running run keeps the connection to
// the server that it was started with, also when another one has replaced it. A run
// that waits gets a new connection as it resumes.
func (a *API) requireRunHost(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, session *ir.AgentSession) error {
	if a.openCodeHost == nil || session.Provider != openCodeAgentProvider || !localAgentSession(session) || !a.runningRunOwns(ctx, ref, status) {
		return nil
	}
	if host, err := a.openCodeHost.Ensure(); err == nil && host.InstanceID == session.HostInstanceID {
		return nil
	}
	return &agentSessionActionError{conflict: true, message: "The OpenCode server that this run was started with is gone. Try again when the running steps of the run have finished."}
}

// runningRunOwns reports whether a running run owns status, which is stored under
// ref: the DAG-run itself, or the root of a sub DAG-run. A root that cannot be read
// counts as running.
func (a *API) runningRunOwns(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus) bool {
	if status.Status == ir.Running || ref == status.DAGRun() {
		return status.Status == ir.Running
	}
	root, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	return err != nil || root.Status == ir.Running
}

// requireLocalBrowserSession verifies that the browser a waiting step left
// open on this host still answers.
func (a *API) requireLocalBrowserSession(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, stepName string) error {
	const message = "The browser waiting for this answer is no longer running; restart the session to run the step again"
	waiting, err := browserSessionWaiting(ctx, a.config.Paths.DataDir, status.DAGRunID, stepName, time.Now())
	if err != nil {
		return &agentSessionActionError{conflict: true, message: "The browser waiting for this answer could not be verified; the interaction remains pending"}
	}
	if waiting {
		return nil
	}
	a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
	return &agentSessionActionError{conflict: true, message: message}
}

// browserSessionWaiting reports whether a step's browser is still open and
// waiting to be resumed. An error means the browser's state is unknown.
func browserSessionWaiting(ctx context.Context, dataDir, dagRunID, stepName string, now time.Time) (bool, error) {
	store := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
	record, err := store.Load(browserhost.RecordID(dagRunID, "", stepName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if record.State != browserhost.StateDetached || !now.Before(record.Deadline) {
		return false, nil
	}
	err = browserhost.Probe(ctx, record.CDPURL)
	if errors.Is(err, browserhost.ErrUnreachable) {
		return false, nil
	}
	return err == nil, err
}

// requireLocalComputerSession verifies that a computer step paused on this
// host can still be resumed.
func (a *API) requireLocalComputerSession(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, stepName string) error {
	const message = "The computer step waiting for this answer can no longer be resumed; restart the session to run the step again"
	waiting, err := computerSessionWaiting(a.config.Paths.DataDir, status.DAGRunID, stepName, time.Now())
	if err != nil {
		return &agentSessionActionError{conflict: true, message: "The computer step waiting for this answer could not be verified; the interaction remains pending"}
	}
	if waiting {
		return nil
	}
	a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
	return &agentSessionActionError{conflict: true, message: message}
}

// computerSessionWaiting reports whether a paused computer step can still
// be resumed. An error means its state is unknown.
func computerSessionWaiting(dataDir, dagRunID, stepName string, now time.Time) (bool, error) {
	store := computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName))
	record, err := store.Load(dagRunID, stepName)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.Waiting(now), nil
}

// agentSessionProvider returns the provider of a step's agent session.
func agentSessionProvider(status *ir.DAGRunStatus, stepName string) string {
	node, err := agentSessionNode(status, stepName)
	if err != nil {
		return ""
	}
	return node.AgentSession.Provider
}

// agentProviderRestartable reports whether a provider's session can start
// over in a new generation.
func agentProviderRestartable(provider string) bool {
	return provider == openCodeAgentProvider || provider == browserhost.AgentProvider || provider == computerhost.AgentProvider
}

// markAgentSessionUnavailable marks the agent session of a step of status,
// which is stored under ref, unavailable because of message, unless a running run
// owns status. A session that no longer waits for input keeps its state, as after a
// second answer to a step that finished meanwhile.
func (a *API) markAgentSessionUnavailable(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, stepName, message string) {
	if a.runningRunOwns(ctx, ref, status) {
		return
	}
	if _, _, err := a.compareAndSwapManualStatus(ctx, ref, status, func(latest *ir.DAGRunStatus) error {
		node, err := agentSessionNode(latest, stepName)
		if err != nil {
			return err
		}
		return dagrun.MarkAgentUnavailable(node, message, time.Now())
	}); err != nil {
		logger.Debug(ctx, "Agent session not marked unavailable", tag.Step(stepName), tag.Error(err))
	}
}

func isAgentOwnerDispatchUnavailable(err error) bool {
	if _, waits := errors.AsType[*pathresume.WorkerWait](err); waits {
		return true
	}
	code := grpcstatus.Code(err)
	return code == codes.FailedPrecondition || code == codes.Unavailable
}

func (a *API) respondAgentInteraction(ctx context.Context, root ir.DAGRunRef, subDAGRunID, stepName, interactionID string, body *api.AgentInteractionResponseRequest) (api.AgentInteractionResponse, error) {
	if body == nil {
		return api.AgentInteractionResponse{}, errors.New("interaction response is required")
	}
	ref, status, err := a.loadAgentStatus(ctx, root, subDAGRunID)
	if err != nil {
		return api.AgentInteractionResponse{}, err
	}
	if err := a.requireAgentOwnerAvailable(ctx, ref, status, stepName); err != nil {
		return api.AgentInteractionResponse{}, err
	}
	target := chatstep.Target{Root: root, SubDAGRunID: subDAGRunID, Step: stepName}
	result, err := a.chatStepService(ctx).AnswerAgent(a.withEventContext(ctx), target, dagrun.AgentAnswer{
		InteractionID: interactionID, Decision: string(valueOf(body.Decision)), Answers: valueOf(body.Answers),
	}, chatActor(ctx))
	if isAgentOwnerDispatchUnavailable(err) {
		message := fmt.Sprintf("The worker that owns this %s session is unavailable", dagrun.AgentProviderLabel(agentSessionProvider(status, stepName)))
		a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
		return api.AgentInteractionResponse{}, &agentSessionActionError{conflict: true, message: message + "; the response remains pending"}
	}
	a.logAgentAudit(ctx, "dag_agent_interaction_respond", target, err, "interaction_id", interactionID)
	if err != nil {
		return api.AgentInteractionResponse{}, chatActionError(err)
	}
	return api.AgentInteractionResponse{
		DagRunId: responseDAGRunID(root.ID, subDAGRunID), StepName: stepName, InteractionId: interactionID,
		Resumed: result.Resumed, SubDAGRunId: optionalAgentSubRunID(subDAGRunID),
	}, nil
}

func (a *API) restartAgentSession(ctx context.Context, root ir.DAGRunRef, subDAGRunID, stepName string) (api.AgentSessionRestartResponse, error) {
	ref, status, err := a.loadAgentStatus(ctx, root, subDAGRunID)
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	node, err := agentSessionNode(status, stepName)
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	provider := node.AgentSession.Provider
	if !agentProviderRestartable(provider) {
		return api.AgentSessionRestartResponse{}, fmt.Errorf("%s sessions cannot be restarted", dagrun.AgentProviderLabel(provider))
	}
	if node.Status == ir.NodeWaiting {
		if err := a.requireRunHost(ctx, ref, status, node.AgentSession); err != nil {
			return api.AgentSessionRestartResponse{}, err
		}
	}
	generation := max(node.AgentSession.Generation, 1) + 1
	target := chatstep.Target{Root: root, SubDAGRunID: subDAGRunID, Step: stepName}
	result, err := a.chatStepService(ctx).RestartAgent(a.withEventContext(ctx), target, chatActor(ctx))
	if isAgentOwnerDispatchUnavailable(err) {
		return api.AgentSessionRestartResponse{}, &agentSessionActionError{conflict: true, message: fmt.Sprintf("No eligible worker is available to start a clean %s session", dagrun.AgentProviderLabel(provider))}
	}
	if err == nil {
		generation = result.Generation
	}
	a.logAgentAudit(ctx, "dag_agent_session_restart", target, err, "generation", generation)
	if err != nil {
		return api.AgentSessionRestartResponse{}, chatActionError(err)
	}
	return api.AgentSessionRestartResponse{
		DagRunId: responseDAGRunID(root.ID, subDAGRunID), StepName: stepName, Generation: generation,
		Resumed: result.Resumed, SubDAGRunId: optionalAgentSubRunID(subDAGRunID),
	}, nil
}

// logAgentAudit records action on target with the detail key, unless it failed with
// err. A running run that has not answered in time can still apply it.
func (a *API) logAgentAudit(ctx context.Context, action string, target chatstep.Target, err error, key string, value any) {
	if err != nil && !errors.Is(err, chatstep.ErrPending) {
		return
	}
	a.logAudit(ctx, audit.CategoryDAG, action, map[string]any{
		"dag_name": target.Root.Name, "dag_run_id": target.Root.ID, "sub_dag_run_id": target.SubDAGRunID,
		"step": target.Step, key: value,
	})
}

func agentSessionNode(status *ir.DAGRunStatus, stepName string) (*ir.Node, error) {
	if status == nil {
		return nil, &agentSessionActionError{notFound: true, message: "DAG-run status not found"}
	}
	index := findStepByName(status.Nodes, stepName)
	if index < 0 {
		return nil, &agentSessionActionError{notFound: true, message: fmt.Sprintf("step %s not found", stepName)}
	}
	node := status.Nodes[index]
	if node.AgentSession == nil {
		return nil, &agentSessionActionError{notFound: true, message: fmt.Sprintf("step %s has no managed-agent session", stepName)}
	}
	return node, nil
}

func optionalAgentSubRunID(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func responseDAGRunID(rootDAGRunID, subDAGRunID string) string {
	if subDAGRunID != "" {
		return subDAGRunID
	}
	return rootDAGRunID
}
