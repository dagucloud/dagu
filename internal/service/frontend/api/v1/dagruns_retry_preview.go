// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// StepRetryImpact describes the step selection for one run on a retry path.
type StepRetryImpact struct {
	DAGName            string   `json:"dagName"`
	DAGRunID           string   `json:"dagRunId"`
	AttemptID          string   `json:"attemptId"`
	RerunSteps         []string `json:"rerunSteps"`
	PreservedSteps     []string `json:"preservedSteps"`
	PendingSteps       []string `json:"pendingSteps"`
	ReusedSubDAGRunIDs []string `json:"reusedSubDAGRunIds"`
}

// PreviewStepRetry returns the step retry selection without admitting a run.
func (a *API) PreviewStepRetry(ctx context.Context, request api.RetryDAGRunRequestObject) ([]StepRetryImpact, error) {
	result, err := a.retryDAGRunRequest(ctx, request, retryDAGRunOptions{preview: true})
	return result.preview, err
}

// RetryWaitTarget identifies the admitted retry. A queued retry carries its
// queue generation across both in-place and new-attempt execution.
type RetryWaitTarget struct {
	DAGRunID string
	ir.RetryExecution
}

// RetryDAGRunForWait submits the same retry as RetryDAGRun and returns the
// attempt information a caller needs to wait without accepting an old result.
func (a *API) RetryDAGRunForWait(ctx context.Context, request api.RetryDAGRunRequestObject) (RetryWaitTarget, error) {
	result, err := a.retryDAGRunRequest(ctx, request, retryDAGRunOptions{wait: true})
	return result.wait, err
}

// checkServiceRetryPreview uses the saved definition and observes service
// status without performing the regular service check's stale-run repair.
func (a *API) checkServiceRetryPreview(ctx context.Context, dag *ir.DAG, runID string) error {
	if a.dagRepository != nil {
		if current, err := a.dagRepository.GetSavedDetails(ctx, dag.Name, retryPreviewLoadOptions); err == nil {
			dag = current
		}
	}
	if err := a.dagRunMgr.CheckServiceRunReadOnly(ctx, dag, runID); err != nil {
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	}
	return nil
}

var retryPreviewLoadOptions = persis.DAGLoadOptions{WithoutSchemaFetch: true}

type stepRetryRun struct {
	dag    *ir.DAG
	status *ir.DAGRunStatus
	node   *ir.Node
	step   *ir.Step
}

func (a *API) resolveStepRetry(
	ctx context.Context, root ir.DAGRunRef, dag *ir.DAG, status *ir.DAGRunStatus, step, childRunID string, preview bool,
) (dagrun.RetryPath, []stepRetryRun, error) {
	if step == "" {
		return dagrun.RetryPath{}, nil, nil
	}
	var path dagrun.RetryPath
	var children []persis.RetryPathRun
	if childRunID != "" {
		var err error
		path, children, err = a.dagRunRepository.ResolveRetryPathFromStatus(ctx, root, status, childRunID)
		if err != nil {
			return dagrun.RetryPath{}, nil, retryPathRequestError(err)
		}
		path.Step = step
	}
	runs := make([]stepRetryRun, 0, len(children)+1)
	for i := 0; i <= len(children); i++ {
		name := step
		if i < len(path.Hops) {
			name = path.Hops[i].Step
		}
		nodeIndex := slices.IndexFunc(status.Nodes, func(node *ir.Node) bool {
			return node != nil && node.Step.Name == name
		})
		var definition *ir.Step
		if dag != nil {
			if index := slices.IndexFunc(dag.Steps, func(s ir.Step) bool { return s.Name == name }); index >= 0 {
				definition = &dag.Steps[index]
			}
		}
		if nodeIndex < 0 || (dag != nil && definition == nil) {
			err := fmt.Errorf("%w: %s in DAG run %s", dagrun.ErrRetryStepNotFound, name, status.DAGRunID)
			return dagrun.RetryPath{}, nil, retryPathRequestError(err)
		}
		runs = append(runs, stepRetryRun{dag: dag, status: status, node: status.Nodes[nodeIndex], step: definition})
		if i < len(children) {
			child := children[i]
			status = child.Status
			// Execution resolves the child from its parent invocation. Only
			// preview needs the saved definition to verify the plan.
			if !preview {
				dag = nil
				continue
			}
			var err error
			dag, err = child.Attempt.ReadDAG(ctx)
			if errors.Is(err, os.ErrNotExist) {
				return dagrun.RetryPath{}, nil, &Error{
					HTTPStatus: http.StatusConflict,
					Code:       api.ErrorCodeConflict,
					Message:    fmt.Sprintf("cannot verify the missing saved DAG definition for child run %s", child.Status.DAGRunID),
				}
			}
			if err != nil {
				return dagrun.RetryPath{}, nil, fmt.Errorf("read DAG for child run %s: %w", child.Status.DAGRunID, err)
			}
		}
	}
	return path, runs, nil
}

func (a *API) previewStepRetry(
	ctx context.Context, runs []stepRetryRun, path dagrun.RetryPath, includeDownstream, distributed bool,
) ([]StepRetryImpact, error) {
	// The runner infers build dependencies from paths resolved at execution.
	if includeDownstream && runs[len(runs)-1].dag.Type == ir.TypeBuild {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "cannot preview includeDownstream for a build DAG with runtime dependencies",
		}
	}
	impacts := make([]StepRetryImpact, 0, len(runs))
	for i, run := range runs {
		nested := i < len(path.Hops)
		plan, err := stepRetryPlan(run.dag, run.status, run.node.Step.Name, includeDownstream && !nested)
		if err != nil {
			return nil, err
		}
		impact := stepRetryImpact(run.dag, run.status, plan)
		if nested {
			child := runs[i+1]
			name, reused, err := plan.PreviewRetryInvocation(
				config.WithConfig(ctx, a.config), run.dag, run.status, run.node, path.Hops[i].RunID, distributed,
			)
			if err != nil {
				return nil, &Error{
					HTTPStatus: http.StatusConflict,
					Code:       api.ErrorCodeConflict,
					Message:    fmt.Sprintf("cannot verify the child invocation for step %s in DAG run %s", run.step.Name, run.status.DAGRunID),
				}
			}
			if err := a.verifyRetryChildDefinition(ctx, run.dag, name, child.dag, runs[0].dag.Location, distributed); err != nil {
				return nil, err
			}
			impact.ReusedSubDAGRunIDs = reused
			// Even a local root can dispatch a child that resolves the next hop.
			distributed = distributed || child.status.BoundWorker != "" || dispatch.IsRemoteWorkerID(child.status.WorkerID) ||
				!child.dag.ForceLocal && (len(run.step.WorkerSelector) > 0 || len(child.dag.WorkerSelector) > 0 ||
					a.defaultExecMode == config.ExecutionModeDistributed ||
					child.dag.SourceFile == "" && executor.HasDAGFileDependencies(child.dag))
		}
		impacts = append(impacts, impact)
	}
	return impacts, nil
}

// verifyRetryChildDefinition checks the same inline-first selection used by
// the child executor. External definitions on another worker cannot be
// verified by this server.
func (a *API) verifyRetryChildDefinition(ctx context.Context, parent *ir.DAG, name string, saved *ir.DAG, rootLocation string, distributed bool) error {
	conflict := func(reason string) error {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    fmt.Sprintf("cannot preview retry of child DAG %s: %s", saved.Name, reason),
		}
	}
	if name == "" || name != saved.Name || len(saved.YamlData) == 0 {
		return conflict("the saved child definition cannot be verified")
	}

	current := parent.LocalDAGs[name]
	if current == nil {
		if distributed {
			return conflict("the worker resolves this external child definition")
		}
		if a.dagRepository == nil || !filepath.IsAbs(rootLocation) || inLibraryScope(ctx) {
			return conflict("the local child lookup cannot be verified")
		}
		if a.config.DAGDiscovery.Recursive {
			return conflict("the recursive child lookup cannot be verified without rebuilding the DAG catalog")
		}
		var err error
		current, err = a.dagRepository.GetSavedDetails(ctx, name, retryPreviewLoadOptions)
		if err != nil {
			return conflict("the current child definition could not be resolved")
		}
		if !filepath.IsAbs(current.SourceFile) || current.SourceFile != saved.SourceFile || !bytes.Equal(current.YamlData, saved.YamlData) {
			return conflict("the current child definition differs from the saved attempt")
		}
		// The retry command also searches beside the root definition.
		// A different file there can shadow a definition served by the API.
		for _, ext := range []string{".yaml", ".yml"} {
			candidate := filepath.Join(filepath.Dir(rootLocation), fileutil.TrimYAMLFileExtension(name)+ext)
			if candidate == filepath.Clean(current.SourceFile) {
				continue
			}
			if _, err := fileutil.Stat(candidate); !errors.Is(err, os.ErrNotExist) {
				return conflict("the root directory has another possible child definition")
			}
		}
	} else if !bytes.Equal(current.YamlData, saved.YamlData) {
		// A child started from an inline definition can carry its siblings
		// after the primary YAML document in the saved attempt.
		primary := bytes.TrimRight(current.YamlData, "\r\n")
		tail, found := bytes.CutPrefix(saved.YamlData, primary)
		if len(primary) == 0 || !found || !bytes.HasPrefix(tail, []byte("\n---\n")) {
			return conflict("the inline child definition differs from the saved attempt")
		}
	}
	currentBase := current.BaseConfigData
	if len(currentBase) == 0 {
		currentBase = parent.BaseConfigData
	}
	currentValues, currentErr := spec.BaseConfigValues(currentBase)
	savedValues, savedErr := spec.BaseConfigValues(saved.BaseConfigData)
	if currentErr != nil || savedErr != nil || len(currentValues)+len(savedValues) > 0 && !reflect.DeepEqual(currentValues, savedValues) {
		return conflict("the child base configuration differs from the saved attempt")
	}
	return nil
}

func stepRetryPlan(dag *ir.DAG, status *ir.DAGRunStatus, step string, includeDownstream bool) (*runtime.Plan, error) {
	nodes, err := transform.RetryNodes(dag, status.Nodes)
	if err != nil {
		return nil, fmt.Errorf("restore retry nodes: %w", err)
	}
	plan, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, step, runtime.StepRetryPlanOptions{IncludeDownstream: includeDownstream})
	if errors.Is(err, runtime.ErrMissingNode) {
		return nil, retryPathRequestError(fmt.Errorf("%w: %s in DAG run %s", dagrun.ErrRetryStepNotFound, step, status.DAGRunID))
	}
	if err != nil {
		return nil, fmt.Errorf("plan step retry: %w", err)
	}
	return plan, nil
}

func stepRetryImpact(dag *ir.DAG, status *ir.DAGRunStatus, plan *runtime.Plan) StepRetryImpact {
	impact := StepRetryImpact{
		DAGName: dag.Name, DAGRunID: status.DAGRunID, AttemptID: status.AttemptID,
		RerunSteps: []string{}, PreservedSteps: []string{}, PendingSteps: []string{}, ReusedSubDAGRunIDs: []string{},
	}
	for _, node := range plan.Nodes() {
		switch {
		case plan.IsRetrySelected(node):
			impact.RerunSteps = append(impact.RerunSteps, node.Name())
		case node.State().Status == ir.NodeNotStarted:
			impact.PendingSteps = append(impact.PendingSteps, node.Name())
		default:
			impact.PreservedSteps = append(impact.PreservedSteps, node.Name())
		}
	}
	return impact
}
