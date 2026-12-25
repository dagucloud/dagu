// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/computerhost"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

const (
	managedAgentOwnerStaleThreshold = 30 * time.Second
	maxAgentSessionAPIEvents        = 1000
	openCodeAgentProvider           = "opencode"
)

var errAgentSessionNotWaiting = errors.New("managed-agent session is not waiting for input")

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

// requireAgentRunStopped rejects agent actions on a run that is still
// executing; resuming it would start a second execution.
func requireAgentRunStopped(status *ir.DAGRunStatus) error {
	if status.Status == ir.Running {
		return &agentSessionActionError{conflict: true, message: "DAG-run is still running; try again after its running steps finish"}
	}
	return nil
}

// requireAgentOwnerAvailable verifies that the host that owns the agent session
// of a step of status can resume it. ref is the run that status is stored
// under: a sub DAG-run is stored under its root.
func (a *API) requireAgentOwnerAvailable(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, stepName string) error {
	node, err := agentSessionNode(status, stepName)
	if err != nil {
		return err
	}
	session := node.AgentSession
	label := agentProviderLabel(session.Provider)
	workerID := session.OwnerWorkerID
	if workerID == "" || workerID == "local" {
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
			available, probeErr := opencodehost.SessionAvailable(ctx, hostConfig, session.Directory, session.SessionID)
			if probeErr != nil {
				return &agentSessionActionError{conflict: true, message: "The managed OpenCode session could not be verified; the interaction remains pending"}
			}
			if available {
				return nil
			}
		}
		_ = a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
		return &agentSessionActionError{conflict: true, message: message}
	}
	message := fmt.Sprintf("The worker that owns this %s session is unavailable; the interaction remains pending", label)
	if a.workerHeartbeatStore == nil {
		_ = a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
		return &agentSessionActionError{conflict: true, message: message}
	}
	record, heartbeatErr := a.workerHeartbeatStore.Get(ctx, workerID)
	if heartbeatErr == nil && record != nil && time.Since(record.LastHeartbeatTime()) < managedAgentOwnerStaleThreshold {
		return nil
	}
	if heartbeatErr != nil && !errors.Is(heartbeatErr, dispatch.ErrWorkerHeartbeatNotFound) {
		return &agentSessionActionError{conflict: true, message: "The owning worker could not be verified; the interaction remains pending"}
	}
	_ = a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
	return &agentSessionActionError{conflict: true, message: message}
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
	_ = a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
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
	_ = a.markAgentSessionUnavailable(ctx, ref, status, stepName, message)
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

// agentProviderLabel names a managed-agent provider in messages.
func agentProviderLabel(provider string) string {
	switch provider {
	case openCodeAgentProvider:
		return "OpenCode"
	case "":
		return "managed-agent"
	default:
		return provider
	}
}

// agentProviderRestartable reports whether a provider's session can start
// over in a new generation.
func agentProviderRestartable(provider string) bool {
	return provider == openCodeAgentProvider || provider == browserhost.AgentProvider || provider == computerhost.AgentProvider
}

// markAgentSessionUnavailable marks the agent session of a step of status,
// which is stored under ref, unavailable because of message. A session that no
// longer waits for input keeps its state, as after a second answer to a step
// that finished meanwhile.
func (a *API) markAgentSessionUnavailable(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, stepName, message string) error {
	_, swapped, err := a.compareAndSwapManualStatus(ctx, ref, status, func(latest *ir.DAGRunStatus) error {
		node, nodeErr := agentSessionNode(latest, stepName)
		if nodeErr != nil {
			return nodeErr
		}
		if !agentSessionWaiting(node) {
			return errAgentSessionNotWaiting
		}
		node.AgentSession.State = ir.AgentSessionUnavailable
		node.AgentSession.LastError = message
		appendAgentAPIEvent(node.AgentSession, "lifecycle", "unavailable", message)
		return nil
	})
	if errors.Is(err, errAgentSessionNotWaiting) {
		return nil
	}
	if err != nil {
		return err
	}
	if !swapped {
		return errors.New("DAG-run state changed while marking the managed-agent owner unavailable")
	}
	return nil
}

func isAgentOwnerDispatchUnavailable(err error) bool {
	if _, waits := errors.AsType[*pathresume.WorkerWait](err); waits {
		return true
	}
	code := grpcstatus.Code(err)
	return code == codes.FailedPrecondition || code == codes.Unavailable
}

func (a *API) respondAgentInteraction(ctx context.Context, root ir.DAGRunRef, subDAGRunID, stepName, interactionID string, body *api.AgentInteractionResponseRequest) (api.AgentInteractionResponse, error) {
	mutationRef, status, err := a.loadAgentStatus(ctx, root, subDAGRunID)
	if err != nil {
		return api.AgentInteractionResponse{}, err
	}
	if err := requireAgentRunStopped(status); err != nil {
		return api.AgentInteractionResponse{}, err
	}
	if err := a.requireAgentOwnerAvailable(ctx, mutationRef, status, stepName); err != nil {
		return api.AgentInteractionResponse{}, err
	}
	original, err := cloneManualStatus(status)
	if err != nil {
		return api.AgentInteractionResponse{}, err
	}
	ctx, watch := a.watchManualResume(ctx, mutationRef, status, stepName, true)
	defer watch.Done(ctx)
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, status, func(latest *ir.DAGRunStatus) error {
		node, err := agentSessionNode(latest, stepName)
		if err != nil {
			return err
		}
		return applyAgentInteractionResponse(ctx, node, interactionID, body)
	})
	if err != nil {
		return api.AgentInteractionResponse{}, err
	}
	if !swapped {
		return api.AgentInteractionResponse{}, &agentSessionActionError{conflict: true, message: "DAG-run state changed before the interaction response could be stored"}
	}
	applied, err := cloneManualStatus(updated)
	if err != nil {
		return api.AgentInteractionResponse{}, err
	}
	resumed := !hasWaitingSteps(updated.Nodes) || (subDAGRunID == "" && humantask.UnblockedNodeReady(updated))
	if resumed {
		if subDAGRunID == "" {
			err = a.resumeWaitingDAGRun(ctx, root, updated)
		} else {
			err = a.resumeAgentSubDAGRun(ctx, root, mutationRef, applied, stepName)
		}
		if err != nil {
			if rollbackErr := a.rollbackPushBack(ctx, mutationRef, applied, original); rollbackErr != nil {
				watch.Keep()
			}
			if isAgentOwnerDispatchUnavailable(err) {
				label := agentProviderLabel(agentSessionProvider(applied, stepName))
				_ = a.markAgentSessionUnavailable(ctx, mutationRef, original, stepName, fmt.Sprintf("The worker that owns this %s session is unavailable", label))
				return api.AgentInteractionResponse{}, &agentSessionActionError{conflict: true, message: fmt.Sprintf("The worker that owns this %s session is unavailable; the response remains pending", label)}
			}
			return api.AgentInteractionResponse{}, fmt.Errorf("resume managed-agent session: %w", err)
		}
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_agent_interaction_respond", map[string]any{
		"dag_name": root.Name, "dag_run_id": root.ID, "sub_dag_run_id": subDAGRunID,
		"step": stepName, "interaction_id": interactionID,
	})
	return api.AgentInteractionResponse{
		DagRunId: responseDAGRunID(root.ID, subDAGRunID), StepName: stepName, InteractionId: interactionID,
		Resumed: resumed, SubDAGRunId: optionalAgentSubRunID(subDAGRunID),
	}, nil
}

func (a *API) restartAgentSession(ctx context.Context, root ir.DAGRunRef, subDAGRunID, stepName string) (api.AgentSessionRestartResponse, error) {
	mutationRef, status, err := a.loadAgentStatus(ctx, root, subDAGRunID)
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	if err := requireAgentRunStopped(status); err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	original, err := cloneManualStatus(status)
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	var watch *dagrun.WatchedResume
	if status.Status == ir.Waiting {
		// The scheduler resumes only a run that waits.
		ctx, watch = a.watchManualResume(ctx, mutationRef, status, stepName, false)
		defer watch.Done(ctx)
	}
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, status, func(latest *ir.DAGRunStatus) error {
		node, err := agentSessionNode(latest, stepName)
		if err != nil {
			return err
		}
		if err := applyAgentSessionRestart(node); err != nil {
			return err
		}
		dagrun.ReopenBlocked(latest, stepName)
		return nil
	})
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	if !swapped {
		return api.AgentSessionRestartResponse{}, &agentSessionActionError{conflict: true, message: "DAG-run state changed before the agent session could be restarted"}
	}
	applied, err := cloneManualStatus(updated)
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	node, err := agentSessionNode(updated, stepName)
	if err != nil {
		return api.AgentSessionRestartResponse{}, err
	}
	if subDAGRunID == "" {
		err = a.resumeWaitingDAGRun(ctx, root, updated)
	} else {
		err = a.resumeAgentSubDAGRun(ctx, root, mutationRef, applied, stepName)
	}
	if err != nil {
		if rollbackErr := a.rollbackPushBack(ctx, mutationRef, applied, original); rollbackErr != nil {
			watch.Keep()
		}
		if isAgentOwnerDispatchUnavailable(err) {
			return api.AgentSessionRestartResponse{}, &agentSessionActionError{conflict: true, message: fmt.Sprintf("No eligible worker is available to start a clean %s session", agentProviderLabel(node.AgentSession.Provider))}
		}
		return api.AgentSessionRestartResponse{}, fmt.Errorf("restart managed-agent session: %w", err)
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_agent_session_restart", map[string]any{
		"dag_name": root.Name, "dag_run_id": root.ID, "sub_dag_run_id": subDAGRunID,
		"step": stepName, "generation": node.AgentSession.Generation,
	})
	return api.AgentSessionRestartResponse{
		DagRunId: responseDAGRunID(root.ID, subDAGRunID), StepName: stepName, Generation: node.AgentSession.Generation,
		Resumed: true, SubDAGRunId: optionalAgentSubRunID(subDAGRunID),
	}, nil
}

// resumeAgentSubDAGRun resumes the sub-run of status as resumeSubDAGRun does.
// It waits for a root that is about to wait on the sub-run. A sub-run whose
// root has ended resumes alone, and one whose root still runs is refused: the
// root would never take its outcome.
func (a *API) resumeAgentSubDAGRun(ctx context.Context, rootRef, mutationRef ir.DAGRunRef, status *ir.DAGRunStatus, stepName string) error {
	if mutationRef == rootRef {
		root, err := a.dagRunMgr.GetSavedStatus(ctx, rootRef)
		if err == nil {
			root, err = pathresume.AwaitRoot(ctx, a.dagRunRepository, rootRef, root, status, manualStepSettleTimeout, manualStepSettlePollInterval)
		}
		if err != nil {
			return fmt.Errorf("read root DAG-run status: %w", err)
		}
		if root.Status.IsTerminal() {
			// The scheduler resumes no sub-run of such a root, so this one
			// is not left to it when no worker is up.
			return a.resumeSubDAGRunAlone(ctx, rootRef, status.DAGRunID)
		}
	}
	err := a.resumeSubDAGRun(ctx, rootRef, mutationRef, status.DAGRunID, stepName)
	if errors.Is(err, pathresume.ErrRootNotWaiting) {
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict,
			Message: "Another step of this run is still working. Try again when it finishes."}
	}
	return err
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

// agentSessionWaiting reports whether the agent session of node waits for
// input. A finished session whose step waits for its approval does not.
func agentSessionWaiting(node *ir.Node) bool {
	return node.Status == ir.NodeWaiting && node.AgentSession.State == ir.AgentSessionWaiting
}

func applyAgentInteractionResponse(ctx context.Context, node *ir.Node, interactionID string, body *api.AgentInteractionResponseRequest) error {
	if !agentSessionWaiting(node) {
		return errAgentSessionNotWaiting
	}
	for i := range node.AgentSession.Interactions {
		interaction := &node.AgentSession.Interactions[i]
		if interaction.ID != interactionID {
			continue
		}
		if interaction.Status != ir.AgentInteractionPending {
			return errors.New("managed-agent interaction has already been answered")
		}
		if err := validateAgentInteractionResponse(*interaction, body); err != nil {
			return err
		}
		if body.Decision != nil {
			interaction.Decision = string(*body.Decision)
		}
		if body.Answers != nil {
			interaction.Answers = cloneAgentAnswers(*body.Answers)
		}
		if interaction.Decision == "reject" {
			interaction.Status = ir.AgentInteractionRejected
		} else {
			interaction.Status = ir.AgentInteractionAnswered
		}
		interaction.RespondedAt = time.Now().UTC().Format(time.RFC3339Nano)
		interaction.RespondedBy, interaction.RespondedByID = manualActionSubject(ctx)
		node.Status = ir.NodeNotStarted
		node.Error = ""
		node.Unsettled = false
		node.FinishedAt = "-"
		appendAgentAPIEvent(node.AgentSession, "interaction.response", "answered", "Managed-agent interaction answered")
		return nil
	}
	return &agentSessionActionError{notFound: true, message: fmt.Sprintf("interaction %s not found", interactionID)}
}

func validateAgentInteractionResponse(interaction ir.AgentInteraction, body *api.AgentInteractionResponseRequest) error {
	if body == nil {
		return errors.New("interaction response is required")
	}
	switch interaction.Kind {
	case ir.AgentInteractionPermission:
		if body.Decision == nil {
			return errors.New("permission response requires a decision")
		}
		decision := string(*body.Decision)
		if decision == ir.AgentDecisionSkip && interaction.Permission == ir.AgentPermissionBrowserWrite {
			return nil
		}
		if decision != "once" && decision != "session" && decision != "reject" {
			return errors.New("permission decision must be once, session, or reject")
		}
		if decision == "session" && len(interaction.AllowForSessionPatterns) == 0 {
			return errors.New("OpenCode did not provide a session permission scope")
		}
	case ir.AgentInteractionQuestion:
		if body.Decision != nil {
			if string(*body.Decision) == "reject" {
				return nil
			}
			return errors.New("question responses accept answers or reject")
		}
		if body.Answers == nil || len(*body.Answers) != len(interaction.Questions) {
			return errors.New("question response must include one answer set per question")
		}
		for i, question := range interaction.Questions {
			answers := (*body.Answers)[i]
			if len(answers) == 0 {
				return fmt.Errorf("question %d requires an answer", i+1)
			}
			if !question.Multiple && len(answers) != 1 {
				return fmt.Errorf("question %d accepts one answer", i+1)
			}
			for _, answer := range answers {
				answer = strings.TrimSpace(answer)
				if answer == "" {
					return fmt.Errorf("question %d contains an empty answer", i+1)
				}
				if !question.Custom && !agentQuestionHasOption(question, answer) {
					return fmt.Errorf("question %d answer %q is not an offered option", i+1, answer)
				}
			}
		}
	default:
		return errors.New("unsupported managed-agent interaction")
	}
	return nil
}

func agentQuestionHasOption(question ir.AgentQuestion, answer string) bool {
	for _, option := range question.Options {
		if option.Label == answer {
			return true
		}
	}
	return false
}

func applyAgentSessionRestart(node *ir.Node) error {
	if node.Status != ir.NodeWaiting && !node.Status.IsDone() {
		return errors.New("managed-agent step is still running")
	}
	session := node.AgentSession
	if !agentProviderRestartable(session.Provider) {
		return fmt.Errorf("%s sessions cannot be restarted", agentProviderLabel(session.Provider))
	}
	session.StartNewGeneration()
	node.ChatMessages = nil
	node.Status = ir.NodeNotStarted
	node.Error = ""
	node.Unsettled = false
	node.FinishedAt = "-"
	appendAgentAPIEvent(session, "lifecycle", "restarting", fmt.Sprintf("Starting a clean %s session", agentProviderLabel(session.Provider)))
	return nil
}

func appendAgentAPIEvent(session *ir.AgentSession, eventType, status, content string) {
	sequence := int64(1)
	if len(session.Events) > 0 {
		sequence = session.Events[len(session.Events)-1].Sequence + 1
	}
	session.Events = append(session.Events, ir.AgentSessionEvent{
		Sequence: sequence, ID: fmt.Sprintf("dagu-%d-%d", session.Generation, sequence),
		Type: eventType, Status: status, Content: content, Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
	})
	if len(session.Events) > maxAgentSessionAPIEvents {
		session.Events = append([]ir.AgentSessionEvent(nil), session.Events[len(session.Events)-maxAgentSessionAPIEvents:]...)
	}
}

func cloneAgentAnswers(answers [][]string) [][]string {
	cloned := make([][]string, len(answers))
	for i := range answers {
		cloned[i] = make([]string, len(answers[i]))
		for j := range answers[i] {
			cloned[i][j] = strings.TrimSpace(answers[i][j])
		}
	}
	return cloned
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
