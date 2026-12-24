// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/yamlutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	runtimeenvtransport "github.com/dagucloud/dagu/v2/internal/runtimeenv/transport"
	"github.com/dagucloud/dagu/v2/internal/spec"
	spectypes "github.com/dagucloud/dagu/v2/internal/spec/types"
	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/parser"
)

var filenameUnsafeChars = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

const dagRunReadTimeout = 10 * time.Second
const statusClientClosedRequest = 499
const maxLogReadLines = 10000
const artifactTextPreviewMaxBytes int64 = 2 * 1024 * 1024
const artifactImagePreviewMaxBytes int64 = 5 * 1024 * 1024

var errArtifactUnavailable = errors.New("artifact directory not found")

const (
	manualStepSettleTimeout      = 5 * time.Second
	manualStepSettlePollInterval = 50 * time.Millisecond
)

type dagRunReadRequestInfo struct {
	endpoint    string
	dagName     string
	dagRunID    string
	subDAGRunID string
}

func sanitizeFilename(s string) string {
	return filenameUnsafeChars.ReplaceAllString(s, "_")
}

func (info dagRunReadRequestInfo) attrs(duration time.Duration) []slog.Attr {
	attrs := []slog.Attr{
		tag.Endpoint(info.endpoint),
		tag.Duration(duration),
	}
	if info.dagName != "" {
		attrs = append(attrs, tag.DAG(info.dagName))
	}
	if info.dagRunID != "" {
		attrs = append(attrs, tag.RunID(info.dagRunID))
	}
	if info.subDAGRunID != "" {
		attrs = append(attrs, tag.SubRunID(info.subDAGRunID))
	}
	return attrs
}

func withDAGRunReadTimeout[T any](
	ctx context.Context,
	info dagRunReadRequestInfo,
	read func(context.Context) (T, error),
) (T, error) {
	readCtx, cancel := context.WithTimeout(ctx, dagRunReadTimeout)
	defer cancel()

	startedAt := time.Now()
	result, err := read(readCtx)
	if readErr := readCtx.Err(); readErr != nil {
		duration := time.Since(startedAt)
		switch {
		case errors.Is(readErr, context.DeadlineExceeded):
			logger.Warn(ctx, "DAG run read timed out", info.attrs(duration)...)
			var zero T
			return zero, context.DeadlineExceeded
		case errors.Is(readErr, context.Canceled):
			logger.Warn(ctx, "DAG run read canceled", info.attrs(duration)...)
			var zero T
			return zero, context.Canceled
		}
	}
	if err == nil {
		return result, nil
	}

	duration := time.Since(startedAt)
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(readCtx.Err(), context.DeadlineExceeded):
		logger.Warn(ctx, "DAG run read timed out", info.attrs(duration)...)
		var zero T
		return zero, context.DeadlineExceeded
	case errors.Is(err, context.Canceled), errors.Is(readCtx.Err(), context.Canceled):
		logger.Warn(ctx, "DAG run read canceled", info.attrs(duration)...)
		var zero T
		return zero, context.Canceled
	default:
		return result, err
	}
}

func dagRunReadTimeoutResponse(message string) api.Error {
	return api.Error{
		Code:    api.ErrorCodeTimeout,
		Message: message,
	}
}

func dagRunReadCanceledResponse(message string) api.Error {
	return api.Error{
		Code:    api.ErrorCodeInternalError,
		Message: message,
	}
}

// buildLogReadOptions enforces log limits regardless of schema validation.
func (a *API) buildLogReadOptions(head, tail, offset, limit *int) (fileutil.LogReadOptions, error) {
	for _, param := range []struct {
		name  string
		value *int
	}{
		{"head", head},
		{"tail", tail},
		{"limit", limit},
	} {
		if param.value != nil && (*param.value < 1 || *param.value > maxLogReadLines) {
			return fileutil.LogReadOptions{}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    fmt.Sprintf("%s must be between 1 and %d", param.name, maxLogReadLines),
			}
		}
	}
	return fileutil.LogReadOptions{
		Head:     valueOf(head),
		Tail:     valueOf(tail),
		Offset:   valueOf(offset),
		Limit:    valueOf(limit),
		Encoding: a.logEncodingCharset,
	}, nil
}

// ExecuteDAGRunFromSpec implements api.StrictServerInterface.
func (a *API) ExecuteDAGRunFromSpec(ctx context.Context, request api.ExecuteDAGRunFromSpecRequestObject) (api.ExecuteDAGRunFromSpecResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}

	if request.Body == nil || request.Body.Spec == "" {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "spec is required",
		}
	}

	selection, err := selectedStepsFromBody(request.Body.Steps, request.Body.OutputsFromRunId, request.Body.OutputsFromRuns, request.Body.Outputs, request.Body.OutputsSources, request.Body.Ephemeral, request.Body.ReuseFrom, request.Body.AllowChangedSteps)
	if err != nil {
		return nil, err
	}

	labels, err := extractLabelsParam(request.Body.Labels, request.Body.Tags)
	if err != nil {
		return nil, err
	}
	if err := a.requireDAGWriteForWorkspace(ctx, submittedSpecRuntimeWorkspaceName(request.Body.Spec, labels)); err != nil {
		return nil, err
	}

	// Determine dagRunId upfront (used for unique temp dir path)
	var dagRunId, params string
	var singleton bool
	if request.Body.DagRunId != nil {
		dagRunId = *request.Body.DagRunId
	}
	if err := validateDAGRunID(dagRunId); err != nil {
		return nil, err
	}
	if dagRunId == "" {
		var genErr error
		dagRunId, genErr = ir.NewDAGRunID()
		if genErr != nil {
			return nil, fmt.Errorf("error generating dag-run ID: %w", genErr)
		}
	}
	if request.Body.Params != nil {
		params = *request.Body.Params
	}
	if request.Body.Singleton != nil {
		singleton = *request.Body.Singleton
	}

	dag, cleanup, err := a.loadInlineDAG(ctx, request.Body.Spec, request.Body.Name, dagRunId)
	if err != nil {
		return nil, err
	}
	cleanupOnReturn := true
	defer func() {
		if cleanupOnReturn {
			cleanup()
		}
	}()

	if err := a.requireDAGWriteForWorkspace(ctx, runtimeWorkspaceName(dag, labels)); err != nil {
		return nil, err
	}
	workerSelector, err := applyWorkerSelectorOverride(dag, request.Body.WorkerSelector)
	if err != nil {
		return nil, err
	}
	targetNodes, err := a.checkTargetNodes(ctx, dag, valueOf(request.Body.TargetNodes))
	if err != nil {
		return nil, err
	}

	if err := a.ensureDAGRunIDUnique(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	if err := a.checkNewRunFromSpec(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	profileName, err := a.draftRunProfile(ctx, request.Body.Profile, request.Body.DraftOf)
	if err != nil {
		return nil, err
	}

	var started *launcher.StartResult
	if len(targetNodes) > 0 && (len(selection.steps) > 0 || selection.reuseFrom != "") {
		return nil, targetNodesWithSelectedSteps()
	}
	var consented []intake.CarriedStep
	if len(selection.steps) > 0 || selection.reuseFrom != "" {
		if consented, err = a.startSelectedSteps(ctx, dag, selectedStepsStart{
			selection:      selection,
			params:         params,
			dagRunID:       dagRunId,
			labels:         labels,
			profileName:    profileName,
			noReuse:        valueOf(request.Body.NoReuse),
			singleton:      singleton,
			inline:         true,
			workerSelector: workerSelector,
		}); err != nil {
			return nil, err
		}
	} else {
		started, err = a.startDAGRun(ctx, dag, manualStart{
			params:         params,
			dagRunID:       dagRunId,
			nameOverride:   valueOf(request.Body.Name),
			labels:         labels,
			profileName:    profileName,
			noReuse:        valueOf(request.Body.NoReuse),
			singleton:      singleton,
			workerSelector: workerSelector,
			targetNodes:    targetNodes,
		})
	}
	if started != nil {
		cleanupOnReturn = false
		go func() {
			for range started.Done {
			}
			cleanup()
		}()
	}
	if err != nil {
		// A refusal the start already classified (bad params, a conflict)
		// keeps its status; only unclassified failures answer 500.
		if _, ok := errors.AsType[*Error](err); ok {
			return nil, err
		}
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("failed to start dag-run: %s", err.Error()),
		}
	}

	detailsMap := map[string]any{
		"dag_name":   dag.Name,
		"dag_run_id": dagRunId,
		"inline":     true,
	}
	if params != "" {
		detailsMap["params"] = params
	}
	if len(workerSelector) > 0 {
		detailsMap["worker_selector"] = workerSelector
	}
	if len(targetNodes) > 0 {
		detailsMap["target_nodes"] = targetNodes
	}
	addSelectedStepsAudit(detailsMap, selection, consented)
	a.logAudit(ctx, audit.CategoryDAG, "dag_execute", detailsMap)

	return api.ExecuteDAGRunFromSpec200JSONResponse{
		DagRunId: dagRunId,
	}, nil
}

// draftRunProfile returns the runtime profile of a run of a submitted spec:
// the profile that the request names, else the default profile of the DAG
// file that the spec is a draft of, else none. Naming the file needs write
// permission for its workspace, as saving the spec there would.
func (a *API) draftRunProfile(ctx context.Context, profile *api.RuntimeProfileOverride, draftOf *string) (string, error) {
	fileName := strings.TrimSpace(valueOf(draftOf))
	if fileName == "" {
		profileName, _, err := a.explicitRunProfile(ctx, profile)
		return profileName, err
	}
	draft, err := a.dagRepository.GetMetadata(ctx, fileName)
	if err != nil {
		return "", &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", fileName),
		}
	}
	workspaceName := dagWorkspaceName(draft)
	if err := a.requireDAGWriteForWorkspace(ctx, workspaceName); err != nil {
		return "", err
	}
	return a.runProfileForDAG(ctx, fileName, workspaceName, profile)
}

// EnqueueDAGRunFromSpec implements api.StrictServerInterface.
func (a *API) EnqueueDAGRunFromSpec(ctx context.Context, request api.EnqueueDAGRunFromSpecRequestObject) (api.EnqueueDAGRunFromSpecResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}

	if request.Body == nil || request.Body.Spec == "" {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "spec is required",
		}
	}

	labels, err := extractLabelsParam(request.Body.Labels, request.Body.Tags)
	if err != nil {
		return nil, err
	}
	if err := a.requireDAGWriteForWorkspace(ctx, submittedSpecRuntimeWorkspaceName(request.Body.Spec, labels)); err != nil {
		return nil, err
	}

	var dagRunId, params string
	var singleton bool
	if request.Body.DagRunId != nil {
		dagRunId = *request.Body.DagRunId
	}
	if err := validateDAGRunID(dagRunId); err != nil {
		return nil, err
	}
	if dagRunId == "" {
		var genErr error
		dagRunId, genErr = ir.NewDAGRunID()
		if genErr != nil {
			return nil, fmt.Errorf("error generating dag-run ID: %w", genErr)
		}
	}
	if request.Body.Params != nil {
		params = *request.Body.Params
	}
	if request.Body.Singleton != nil {
		singleton = *request.Body.Singleton
	}
	dag, cleanup, err := a.loadInlineDAG(ctx, request.Body.Spec, request.Body.Name, dagRunId)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	if err := a.requireDAGWriteForWorkspace(ctx, runtimeWorkspaceName(dag, labels)); err != nil {
		return nil, err
	}

	workerSelector, err := applyWorkerSelectorOverride(dag, request.Body.WorkerSelector)
	if err != nil {
		return nil, err
	}
	targetNodes, err := a.checkTargetNodes(ctx, dag, valueOf(request.Body.TargetNodes))
	if err != nil {
		return nil, err
	}

	if err := a.ensureDAGRunIDUnique(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	if err := a.checkNewRunFromSpec(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	profileName, _, err := a.explicitRunProfile(ctx, request.Body.Profile)
	if err != nil {
		return nil, err
	}

	if err := persistInlineEnqueueLabels(dag, labels); err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("failed to prepare queued dag-run spec: %s", err.Error()),
		}
	}

	if err := a.enqueueDAGRun(ctx, dag, enqueueRequest{
		params:         params,
		dagRunID:       dagRunId,
		nameOverride:   valueOf(request.Body.Name),
		queueOverride:  valueOf(request.Body.Queue),
		singleton:      singleton,
		triggerType:    ir.TriggerTypeManual,
		profileName:    profileName,
		noReuse:        valueOf(request.Body.NoReuse),
		workerSelector: workerSelector,
		targetNodes:    targetNodes,
	}); err != nil {
		return nil, fmt.Errorf("error enqueuing dag-run: %w", err)
	}

	detailsMap := map[string]any{
		"dag_name":   dag.Name,
		"dag_run_id": dagRunId,
		"inline":     true,
	}
	if params != "" {
		detailsMap["params"] = params
	}
	if len(workerSelector) > 0 {
		detailsMap["worker_selector"] = workerSelector
	}
	if len(targetNodes) > 0 {
		detailsMap["target_nodes"] = targetNodes
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_enqueue", detailsMap)

	return api.EnqueueDAGRunFromSpec200JSONResponse{
		DagRunId: dagRunId,
	}, nil
}

// persistInlineEnqueueLabels patches the inline temp spec file so queued DAG runs
// persist the effective label set without relying on the generic CLI sync path.
func persistInlineEnqueueLabels(dag *ir.DAG, labels string) error {
	if labels == "" || len(dag.YamlData) == 0 {
		return nil
	}

	patched, err := applyInlineEnqueueLabels(dag.YamlData, labels)
	if err != nil {
		return err
	}

	dag.YamlData = patched
	if dag.Location == "" {
		return nil
	}

	if err := fileutil.WriteFileAtomic(dag.Location, patched, 0o600); err != nil {
		return fmt.Errorf("write patched inline spec: %w", err)
	}

	return nil
}

func applyInlineEnqueueLabels(data []byte, labels string) ([]byte, error) {
	if len(data) == 0 || labels == "" {
		return data, nil
	}

	// Normalize once so every reader below sees the same documents.
	data = yamlutil.ClearEmptyDocumentSeparators(yamlutil.TrimByteOrderMark(data))

	existingLabels, err := extractInlineEnqueueLabelStrings(data)
	if err != nil {
		return nil, err
	}

	var firstDoc yaml.MapSlice
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&firstDoc); err != nil {
		return nil, fmt.Errorf("decode first document: %w", err)
	}

	merged := append(existingLabels, strings.Split(labels, ",")...)
	deleteInlineEnqueueMapValue(&firstDoc, "tags")
	setInlineEnqueueMapValue(&firstDoc, "labels", ir.NewLabels(merged).Strings())

	patched, err := yaml.Marshal(firstDoc)
	if err != nil {
		return nil, fmt.Errorf("marshal patched document: %w", err)
	}

	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		return nil, fmt.Errorf("parse yaml documents: %w", err)
	}
	if len(file.Docs) <= 1 {
		return patched, nil
	}

	var buf bytes.Buffer
	buf.Grow(len(data))
	buf.Write(patched)
	for _, doc := range file.Docs[1:] {
		buf.WriteString("---\n")
		buf.WriteString(doc.String())
		buf.WriteString("\n")
	}

	return buf.Bytes(), nil
}

func extractInlineEnqueueLabelStrings(data []byte) ([]string, error) {
	var parsed struct {
		Labels         spectypes.LabelsValue `yaml:"labels"`
		DeprecatedTags spectypes.LabelsValue `yaml:"tags"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode existing labels: %w", err)
	}
	if !parsed.Labels.IsZero() {
		return parsed.Labels.Values(), nil
	}
	return parsed.DeprecatedTags.Values(), nil
}

func submittedSpecRuntimeWorkspaceName(specContent string, labels string) string {
	if workspaceName := workspaceNameFromLabelString(labels); workspaceName != "" {
		return workspaceName
	}
	return workspaceNameFromSubmittedSpec(specContent)
}

func workspaceNameFromSubmittedSpec(specContent string) string {
	var parsed struct {
		Labels         spectypes.LabelsValue `yaml:"labels"`
		DeprecatedTags spectypes.LabelsValue `yaml:"tags"`
	}
	data := yamlutil.TrimByteOrderMark([]byte(specContent))
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&parsed); err != nil {
		return ""
	}
	if workspaceName := workspaceNameFromLabelsValue(parsed.Labels); workspaceName != "" {
		return workspaceName
	}
	return workspaceNameFromLabelsValue(parsed.DeprecatedTags)
}

func workspaceNameFromLabelsValue(labels spectypes.LabelsValue) string {
	if labels.IsZero() {
		return ""
	}
	return workspaceNameFromLabelString(strings.Join(labels.Values(), ","))
}

func getInlineEnqueueMapValue(ms yaml.MapSlice, key string) (any, bool) {
	for _, item := range ms {
		if itemKey, ok := item.Key.(string); ok && itemKey == key {
			return item.Value, true
		}
	}
	return nil, false
}

func setInlineEnqueueMapValue(ms *yaml.MapSlice, key string, value any) {
	for i := range *ms {
		if itemKey, ok := (*ms)[i].Key.(string); ok && itemKey == key {
			(*ms)[i].Value = value
			return
		}
	}

	*ms = append(*ms, yaml.MapItem{Key: key, Value: value})
}

func deleteInlineEnqueueMapValue(ms *yaml.MapSlice, key string) {
	for i := range *ms {
		if itemKey, ok := (*ms)[i].Key.(string); ok && itemKey == key {
			*ms = append((*ms)[:i], (*ms)[i+1:]...)
			return
		}
	}
}

// dagsDirLoadOptions lets a definition that has no file find the skills of
// the DAGs directory.
func (a *API) dagsDirLoadOptions() []spec.LoadOption {
	if a.config == nil || a.config.Paths.DAGsDir == "" {
		return nil
	}
	return []spec.LoadOption{spec.WithDAGsDir(a.config.Paths.DAGsDir)}
}

func (a *API) loadInlineDAG(ctx context.Context, specContent string, name *string, dagRunID string, extraLoadOpts ...spec.LoadOption) (*ir.DAG, func(), error) {
	nameHint := "inline"
	if name != nil && *name != "" {
		if err := ir.ValidateDAGName(*name); err != nil {
			return nil, func() {}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		nameHint = *name
	} else {
		validateOpts := append([]spec.LoadOption{spec.WithoutEval()}, a.dagsDirLoadOptions()...)
		validateOpts = append(validateOpts, extraLoadOpts...)
		dag, err := spec.LoadYAML(
			ctx, []byte(specContent),
			validateOpts...,
		)
		if err != nil {
			return nil, func() {}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		if err := dag.Validate(); err != nil {
			return nil, func() {}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
	}

	tmpDir := filepath.Join(os.TempDir(), nameHint, dagRunID)
	if err := os.MkdirAll(tmpDir, 0o750); err != nil {
		return nil, func() {}, fmt.Errorf("failed to create temp directory: %w", err)
	}
	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}

	tfPath := filepath.Join(tmpDir, fmt.Sprintf("%s.yaml", nameHint))
	if err := os.WriteFile(tfPath, []byte(specContent), 0o600); err != nil {
		cleanup()
		return nil, func() {}, fmt.Errorf("failed to write spec to temp file: %w", err)
	}

	// Each caller resolves the DAG again with the run's params, which this
	// load lacks, so the queue and worker selector wait for them.
	loadOpts := append([]spec.LoadOption{spec.DeferAllParamEvals()}, a.dagsDirLoadOptions()...)
	loadOpts = append(loadOpts, extraLoadOpts...)
	if name != nil && *name != "" {
		loadOpts = append(loadOpts, spec.WithName(*name))
	}
	dag, err := spec.Load(ctx, tfPath, loadOpts...)
	if err != nil {
		cleanup()
		return nil, func() {}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	if !dag.WorkingDirExplicit {
		dag.WorkingDir = ""
	}
	dag.SourceFile = ""

	return dag, cleanup, nil
}

func (a *API) restoreDAGRunSnapshot(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (*ir.DAG, string, error) {
	dag, err := a.refreshBaseSMTP(ctx, dag, status)
	if err != nil {
		return nil, "", err
	}
	runtimeParams := append([]string(nil), status.ParamsList...)
	dag.Params = runtimeParams
	resolvedEnv, err := runtimeenv.Resolve(ctx, dag)
	dag.Env = resolvedEnv.Env
	dag.RuntimeResolved = resolvedEnv.Complete
	for _, warning := range resolvedEnv.Warnings {
		logger.Warn(ctx, warning)
	}
	if err != nil {
		return nil, "", err
	}

	quotedParams := spec.QuoteRuntimeParams(runtimeParams, dag.ParamDefs)
	restored, err := spec.RebuildFromYAML(ctx, dag, quotedParams)
	if err != nil {
		return nil, "", err
	}
	if status.ParallelItem != "" {
		restored.Env = append(restored.Env,
			ir.ParallelItemVariable+"="+status.ParallelItem,
			runenv.EnvKeyParallelItem+"="+status.ParallelItem,
		)
	}

	preservedParams := strings.Join(quotedParams, " ")
	return restored, preservedParams, nil
}

func (a *API) ListDAGRuns(ctx context.Context, request api.ListDAGRunsRequestObject) (api.ListDAGRunsResponseObject, error) {
	labelsParam, err := queryLabelsParam(request.Params.Labels, request.Params.Tags)
	if err != nil {
		return nil, err
	}
	opts, err := buildDAGRunListOptions(dagRunListFilterInput{
		statuses: request.Params.Status,
		fromDate: request.Params.FromDate,
		toDate:   request.Params.ToDate,
		name:     request.Params.Name,
		dagRunID: request.Params.DagRunId,
		labels:   labelsParam,
		limit:    request.Params.Limit,
		cursor:   request.Params.Cursor,

		backfillID:            request.Params.BackfillId,
		backfill:              string(valueOf(request.Params.Backfill)),
		excludeServiceDAGRuns: request.Params.ExcludeServiceDAGRuns != nil && *request.Params.ExcludeServiceDAGRuns,
	})
	if err != nil {
		return nil, err
	}
	workspaceFilter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	opts.query.WorkspaceFilter = workspaceFilter
	if err := a.scopeToBackfill(ctx, &opts.query); err != nil {
		return nil, err
	}
	var dagName, dagRunID string
	if request.Params.Name != nil {
		dagName = *request.Params.Name
	}
	if request.Params.DagRunId != nil {
		dagRunID = *request.Params.DagRunId
	}

	page, err := a.readDAGRunsPage(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs",
		dagName:  dagName,
		dagRunID: dagRunID,
	}, opts)
	if err != nil {
		if apiErr := dagRunListBadRequest(err); apiErr != nil {
			return nil, apiErr
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return api.ListDAGRunsdefaultJSONResponse{
				StatusCode: http.StatusGatewayTimeout,
				Body:       dagRunReadTimeoutResponse("dag-run list request timed out"),
			}, nil
		}
		return nil, fmt.Errorf("error listing dag-runs: %w", err)
	}

	return api.ListDAGRuns200JSONResponse(toDAGRunsPageResponse(page)), nil
}

func (a *API) ListDAGRunsByName(ctx context.Context, request api.ListDAGRunsByNameRequestObject) (api.ListDAGRunsByNameResponseObject, error) {
	opts, err := buildDAGRunListOptions(dagRunListFilterInput{
		statuses:  request.Params.Status,
		fromDate:  request.Params.FromDate,
		toDate:    request.Params.ToDate,
		dagRunID:  request.Params.DagRunId,
		limit:     request.Params.Limit,
		cursor:    request.Params.Cursor,
		exactName: &request.Name,
	})
	if err != nil {
		return nil, err
	}
	workspaceFilter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	opts.query.WorkspaceFilter = workspaceFilter
	var dagRunID string
	if request.Params.DagRunId != nil {
		dagRunID = *request.Params.DagRunId
	}

	page, err := a.readDAGRunsPage(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs/{name}",
		dagName:  request.Name,
		dagRunID: dagRunID,
	}, opts)
	if err != nil {
		if apiErr := dagRunListBadRequest(err); apiErr != nil {
			return nil, apiErr
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return api.ListDAGRunsByNamedefaultJSONResponse{
				StatusCode: http.StatusGatewayTimeout,
				Body:       dagRunReadTimeoutResponse("dag-run list request timed out"),
			}, nil
		}
		return nil, fmt.Errorf("error listing dag-runs: %w", err)
	}

	return api.ListDAGRunsByName200JSONResponse(toDAGRunsPageResponse(page)), nil
}

// excludeServiceDAGRunsParam names the query parameter that leaves out the
// runs of the service DAGs.
const excludeServiceDAGRunsParam = "excludeServiceDAGRuns"

type dagRunListOptions struct {
	query persis.DAGRunListOptions
	// excludeServiceDAGRuns leaves out the runs of the service DAGs, which a
	// read resolves into query.ExcludeDAGNames.
	excludeServiceDAGRuns bool
}

type dagRunListFilterInput struct {
	statuses  *api.StatusList
	fromDate  *int64
	toDate    *int64
	name      *string
	exactName *string
	dagRunID  *string
	labels    *string
	limit     *int
	cursor    *string
	// backfillID keeps only the runs of a backfill.
	backfillID *string
	// backfill leaves out backfill runs ("exclude") or keeps only them
	// ("only").
	backfill string
	// excludeServiceDAGRuns drops the runs of the service DAGs.
	excludeServiceDAGRuns bool
}

func buildDAGRunListOptions(input dagRunListFilterInput) (dagRunListOptions, error) {
	const (
		defaultLimit = 100
		maxLimit     = 500
	)

	opts := dagRunListOptions{}
	limit := defaultLimit

	if statuses := toCoreStatuses(input.statuses); len(statuses) > 0 {
		opts.query.Statuses = statuses
	}
	if input.fromDate != nil {
		opts.query.From = persis.NewUTC(time.Unix(*input.fromDate, 0))
	}
	if input.toDate != nil {
		opts.query.To = persis.NewUTC(time.Unix(*input.toDate, 0))
	}
	if input.exactName != nil && *input.exactName != "" {
		opts.query.ExactName = *input.exactName
	} else if input.name != nil && *input.name != "" {
		opts.query.Name = *input.name
	}
	if input.dagRunID != nil && *input.dagRunID != "" {
		opts.query.DAGRunID = *input.dagRunID
	}
	labels, err := parseCommaSeparatedLabels(input.labels)
	if err != nil {
		return dagRunListOptions{}, err
	}
	if len(labels) > 0 {
		opts.query.Labels = labels
	}
	opts.query.BackfillID = valueOf(input.backfillID)
	switch api.ListDAGRunsParamsBackfill(input.backfill) {
	case "":
	case api.ListDAGRunsParamsBackfillExclude:
		opts.query.ExcludeBackfill = true
	case api.ListDAGRunsParamsBackfillOnly:
		opts.query.OnlyBackfill = true
	default:
		return dagRunListOptions{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("invalid backfill %q: use exclude or only", input.backfill),
		}
	}
	if input.limit != nil {
		limit = clampInt(*input.limit, 1, maxLimit)
	}
	if input.cursor != nil && *input.cursor != "" {
		opts.query.Cursor = *input.cursor
	}
	opts.excludeServiceDAGRuns = input.excludeServiceDAGRuns
	opts.query.Limit = limit
	return opts, nil
}

func (a *API) readDAGRunsPage(
	ctx context.Context,
	info dagRunReadRequestInfo,
	opts dagRunListOptions,
) (persis.DAGRunStatusPage, error) {
	page, err := withDAGRunReadTimeout(ctx, info, func(readCtx context.Context) (persis.DAGRunStatusPage, error) {
		query := opts.query
		// The names can take a DAG listing to resolve, so the timeout covers it.
		query.ExcludeDAGNames = a.excludedDAGNames(readCtx, opts.excludeServiceDAGRuns)
		page, listErr := a.dagRunRepository.ListStatusesPage(readCtx, query)
		if listErr != nil {
			return persis.DAGRunStatusPage{}, fmt.Errorf("error listing dag-runs: %w", listErr)
		}
		return page, nil
	})
	if err != nil {
		return persis.DAGRunStatusPage{}, err
	}
	return page, nil
}

func dagRunListBadRequest(err error) *Error {
	if !errors.Is(err, persis.ErrInvalidDAGRunQueryCursor) {
		return nil
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    err.Error(),
	}
}

// parseCommaSeparatedLabels splits a labels query parameter into its filter
// terms. An invalid term is a bad request.
func parseCommaSeparatedLabels(labelsParam *string) ([]string, error) {
	if labelsParam == nil || *labelsParam == "" {
		return nil, nil
	}

	parts := strings.Split(*labelsParam, ",")
	seen := make(map[string]struct{}, len(parts))
	labels := make([]string, 0, len(parts))
	for _, label := range parts {
		normalized := strings.ToLower(strings.TrimSpace(label))
		if normalized != "" {
			if _, exists := seen[normalized]; !exists {
				seen[normalized] = struct{}{}
				labels = append(labels, normalized)
			}
		}
	}
	if _, err := ir.ParseLabelFilters(labels); err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	return labels, nil
}

func queryLabelsParam(labelsParam, deprecatedTagsParam *string) (*string, error) {
	hasLabels := labelsParam != nil && *labelsParam != ""
	hasTags := deprecatedTagsParam != nil && *deprecatedTagsParam != ""
	if hasLabels && hasTags {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "labels and deprecated tags cannot both be set",
		}
	}
	if hasLabels {
		return labelsParam, nil
	}
	if hasTags {
		return deprecatedTagsParam, nil
	}
	return nil, nil
}

func (a *API) GetDAGRunLog(ctx context.Context, request api.GetDAGRunLogRequestObject) (api.GetDAGRunLogResponseObject, error) {
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.GetDAGRunLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(dagStatus)); err != nil {
		return nil, err
	}

	options, err := a.buildLogReadOptions(request.Params.Head, request.Params.Tail, request.Params.Offset, request.Params.Limit)
	if err != nil {
		return nil, err
	}
	content, lineCount, totalLines, hasMore, isEstimate, err := fileutil.ReadLogContent(dagStatus.Log, options)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return api.GetDAGRunLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", dagStatus.Log, err)
	}

	return api.GetDAGRunLog200JSONResponse{
		Content:    content,
		LineCount:  ptrOf(lineCount),
		TotalLines: ptrOf(totalLines),
		HasMore:    ptrOf(hasMore),
		IsEstimate: ptrOf(isEstimate),
	}, nil
}

func (a *API) DownloadDAGRunLog(ctx context.Context, request api.DownloadDAGRunLogRequestObject) (api.DownloadDAGRunLogResponseObject, error) {
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.DownloadDAGRunLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(dagStatus)); err != nil {
		return nil, err
	}

	reader, err := a.dagRunRepository.OpenLog(ctx, dagStatus.Log)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return api.DownloadDAGRunLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", dagStatus.Log, err)
	}

	return &logFileResponse{
		ctx:      ctx,
		reader:   reader,
		filename: fmt.Sprintf("%s-%s-scheduler.log", sanitizeFilename(request.Name), sanitizeFilename(request.DagRunId)),
	}, nil
}

func (a *API) GetDAGRunArtifacts(ctx context.Context, request api.GetDAGRunArtifactsRequestObject) (api.GetDAGRunArtifactsResponseObject, error) {
	status, err := a.getDAGRunArtifactStatus(ctx, request.Name, request.DagRunId)
	if err != nil {
		if isArtifactStatusNotFound(err) {
			return api.GetDAGRunArtifacts404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("get dag-run artifact status: %w", err)
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(status)); err != nil {
		return nil, err
	}

	items, err := listArtifactTree(status.ArchiveDir, artifactListRecursive(request.Params.Recursive))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errArtifactUnavailable) {
			return api.GetDAGRunArtifacts404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("list dag-run artifacts: %w", err)
	}

	return api.GetDAGRunArtifacts200JSONResponse{
		Items: items,
	}, nil
}

func (a *API) GetDAGRunArtifactPreview(ctx context.Context, request api.GetDAGRunArtifactPreviewRequestObject) (api.GetDAGRunArtifactPreviewResponseObject, error) {
	status, err := a.getDAGRunArtifactStatus(ctx, request.Name, request.DagRunId)
	if err != nil {
		if isArtifactStatusNotFound(err) {
			return api.GetDAGRunArtifactPreview404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("get dag-run artifact status: %w", err)
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(status)); err != nil {
		return nil, err
	}

	preview, err := buildArtifactPreview(status.ArchiveDir, string(request.Params.Path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errArtifactUnavailable) {
			return api.GetDAGRunArtifactPreview404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact file not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("preview dag-run artifact: %w", err)
	}

	return api.GetDAGRunArtifactPreview200JSONResponse(preview), nil
}

func (a *API) DownloadDAGRunArtifact(ctx context.Context, request api.DownloadDAGRunArtifactRequestObject) (api.DownloadDAGRunArtifactResponseObject, error) {
	status, err := a.getDAGRunArtifactStatus(ctx, request.Name, request.DagRunId)
	if err != nil {
		if isArtifactStatusNotFound(err) {
			return api.DownloadDAGRunArtifact404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("get dag-run artifact status: %w", err)
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(status)); err != nil {
		return nil, err
	}

	file, info, err := openArtifactFile(status.ArchiveDir, string(request.Params.Path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errArtifactUnavailable) {
			return api.DownloadDAGRunArtifact404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact file not found for dag-run %s", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("open dag-run artifact: %w", err)
	}

	return api.DownloadDAGRunArtifact200ApplicationoctetStreamResponse{
		Body: file,
		Headers: api.DownloadDAGRunArtifact200ResponseHeaders{
			ContentDisposition: ptrOf(fmt.Sprintf("attachment; filename=\"%s\"", sanitizeFilename(info.Name()))),
		},
		ContentLength: info.Size(),
	}, nil
}

// findVisibleAttempt resolves a DAG-run attempt by run ID ("latest" allowed)
// and checks that its workspace is visible. A non-empty notFound message means
// that the run does not exist.
func (a *API) findVisibleAttempt(ctx context.Context, name, dagRunID string) (attempt dagrun.Attempt, notFound string, err error) {
	attempt, err = a.findRunAttempt(ctx, name, dagRunID)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, "", err
		}
		if dagRunID == "latest" {
			return nil, fmt.Sprintf("no dag-runs found for DAG %s", name), nil
		}
		return nil, fmt.Sprintf("dag-run ID %s not found for DAG %s", dagRunID, name), nil
	}
	workspaceName, err := workspaceNameForAttempt(ctx, attempt)
	if err != nil {
		return nil, "", err
	}
	if err := a.requireWorkspaceVisible(ctx, workspaceName); err != nil {
		return nil, "", err
	}
	return attempt, "", nil
}

func (a *API) GetDAGRunOutputs(ctx context.Context, request api.GetDAGRunOutputsRequestObject) (api.GetDAGRunOutputsResponseObject, error) {
	attempt, notFound, err := a.findVisibleAttempt(ctx, request.Name, request.DagRunId)
	if err != nil {
		return nil, err
	}
	if notFound != "" {
		return api.GetDAGRunOutputs404JSONResponse{Code: api.ErrorCodeNotFound, Message: notFound}, nil
	}

	outputs, err := attempt.ReadOutputs(ctx)
	if err != nil {
		resolvedRunID := request.DagRunId
		if status, statusErr := attempt.ReadStatus(ctx); statusErr == nil && status != nil && status.DAGRunID != "" {
			resolvedRunID = status.DAGRunID
		}
		logger.Error(ctx, "Failed to read outputs",
			tag.Error(err),
			tag.DAG(request.Name),
			tag.RunID(resolvedRunID),
		)
		return nil, fmt.Errorf("error reading outputs: %w", err)
	}

	if outputs == nil {
		outputs = &ir.DAGRunOutputs{
			Metadata: ir.OutputsMetadata{},
			Outputs:  make(map[string]string),
		}
	}

	var completedAt time.Time
	if outputs.Metadata.CompletedAt != "" {
		if t, err := time.Parse(time.RFC3339, outputs.Metadata.CompletedAt); err == nil {
			completedAt = t
		}
	}

	return api.GetDAGRunOutputs200JSONResponse{
		Metadata: api.OutputsMetadata{
			DagName:     outputs.Metadata.DAGName,
			DagRunId:    outputs.Metadata.DAGRunID,
			AttemptId:   outputs.Metadata.AttemptID,
			Status:      api.StatusLabel(outputs.Metadata.Status),
			CompletedAt: completedAt,
			Params:      &outputs.Metadata.Params,
		},
		Outputs: outputs.Outputs,
	}, nil
}

// DAGRunDetailsWithOutputs is a run details response together with the
// outputs read from the attempt the details came from.
type DAGRunDetailsWithOutputs struct {
	// Details is the same value GetDAGRunDetailsData or
	// GetSubDAGRunDetailsData returns.
	Details any
	// Outputs is nil when the run has no outputs or has not finished yet.
	Outputs *ir.DAGRunOutputs
	// OutputsErr is set when the outputs could not be read. Details are still
	// valid then.
	OutputsErr error
}

// GetDAGRunDetailsWithOutputsData returns the details of a DAG run, or of the
// sub DAG run subDAGRunID under that root, together with its outputs. Details
// and outputs are loaded in one pass under the same read timeout and
// visibility checks as GetDAGRunDetailsData and GetSubDAGRunDetailsData.
// Outputs are only read for a finished run, since the outputs file is
// written when the run finishes.
func (a *API) GetDAGRunDetailsWithOutputsData(ctx context.Context, name, dagRunID, subDAGRunID string) (DAGRunDetailsWithOutputs, error) {
	if subDAGRunID != "" {
		return a.getSubDAGRunDetails(ctx, name, dagRunID, subDAGRunID, true)
	}
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs/{name}/{dagRunId}",
		dagName:  name,
		dagRunID: dagRunID,
	}, func(readCtx context.Context) (DAGRunDetailsWithOutputs, error) {
		details, err := a.getDAGRunDetailsData(readCtx, name, dagRunID)
		if err != nil {
			return DAGRunDetailsWithOutputs{}, err
		}
		result := DAGRunDetailsWithOutputs{Details: details.response}
		// The outputs file is written before the final status, so a run
		// with a terminal status has its outputs on disk.
		if details.status.Status.IsTerminal() {
			result.Outputs, result.OutputsErr = readAttemptOutputs(readCtx, details.attempt,
				tag.DAG(name),
				tag.RunID(details.status.DAGRunID),
			)
		}
		return result, nil
	})
}

// readAttemptOutputs reads the outputs of attempt and logs a read error with
// the given run identity attributes.
func readAttemptOutputs(ctx context.Context, attempt dagrun.Attempt, runAttrs ...slog.Attr) (*ir.DAGRunOutputs, error) {
	outputs, err := attempt.ReadOutputs(ctx)
	if err != nil {
		logOutputsError(ctx, "Failed to read outputs", err, runAttrs...)
		return nil, fmt.Errorf("error reading outputs: %w", err)
	}
	return outputs, nil
}

// logOutputsError logs why a run's outputs could not be loaded. MCP clients
// only see a fixed message, so this log is the only place the cause shows up.
func logOutputsError(ctx context.Context, msg string, err error, runAttrs ...slog.Attr) {
	logger.Error(ctx, msg, append([]slog.Attr{tag.Error(err)}, runAttrs...)...)
}

func (a *API) GetDAGRunStepLog(ctx context.Context, request api.GetDAGRunStepLogRequestObject) (api.GetDAGRunStepLogResponseObject, error) {
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.GetDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(dagStatus)); err != nil {
		return nil, err
	}

	node, err := dagStatus.NodeByName(request.StepName)
	if err != nil {
		return api.GetDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	options, err := a.buildLogReadOptions(request.Params.Head, request.Params.Tail, request.Params.Offset, request.Params.Limit)
	if err != nil {
		return nil, err
	}
	logFile := selectLogFile(node, valueOf(request.Params.Stream))

	content, lineCount, totalLines, hasMore, isEstimate, err := fileutil.ReadLogContent(logFile, options)
	if err != nil {
		if strings.Contains(err.Error(), "file not found") {
			return api.GetDAGRunStepLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for step %s", request.StepName),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", logFile, err)
	}

	return api.GetDAGRunStepLog200JSONResponse{
		Content:    content,
		LineCount:  ptrOf(lineCount),
		TotalLines: ptrOf(totalLines),
		HasMore:    ptrOf(hasMore),
		IsEstimate: ptrOf(isEstimate),
	}, nil
}

func (a *API) DownloadDAGRunStepLog(ctx context.Context, request api.DownloadDAGRunStepLogRequestObject) (api.DownloadDAGRunStepLogResponseObject, error) {
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.DownloadDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	node, err := dagStatus.NodeByName(request.StepName)
	if err != nil {
		return api.DownloadDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	logFile, streamName := node.Stdout, "stdout"
	if request.Params.Stream != nil && *request.Params.Stream == api.StreamStderr {
		logFile, streamName = node.Stderr, "stderr"
	}

	reader, err := a.dagRunRepository.OpenLog(ctx, logFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return api.DownloadDAGRunStepLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for step %s", request.StepName),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", logFile, err)
	}

	return &logFileResponse{
		ctx:      ctx,
		reader:   reader,
		filename: fmt.Sprintf("%s-%s-%s-%s.log", sanitizeFilename(request.Name), sanitizeFilename(request.DagRunId), sanitizeFilename(request.StepName), streamName),
	}, nil
}

func (a *API) DownloadDAGRunStepLogs(ctx context.Context, request api.DownloadDAGRunStepLogsRequestObject) (api.DownloadDAGRunStepLogsResponseObject, error) {
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return api.DownloadDAGRunStepLogs404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
			}, nil
		}
		return nil, err
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	return &stepLogArchiveResponse{
		ctx:      ctx,
		status:   dagStatus,
		openLog:  a.dagRunRepository.OpenLog,
		filename: fmt.Sprintf("%s-%s-steps.zip", sanitizeFilename(request.Name), sanitizeFilename(request.DagRunId)),
	}, nil
}

func (a *API) UpdateDAGRunStepStatus(ctx context.Context, request api.UpdateDAGRunStepStatusRequestObject) (api.UpdateDAGRunStepStatusResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return &api.UpdateDAGRunStepStatus404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	if dagStatus.Status == ir.NotStarted || dagStatus.Status.IsActive() {
		return &api.UpdateDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("dag-run ID %s for DAG %s is still active", request.DagRunId, request.Name),
		}, nil
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.UpdateDAGRunStepStatus404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}
	if dagStatus.Nodes[stepIdx].Step.HumanTask != nil {
		return &api.UpdateDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("human task step %s must be completed through the human-task API", request.StepName),
		}, nil
	}

	newStatus := nodeStatusMapping[request.Body.Status]
	if request.Body.Outputs != nil && newStatus != ir.NodeSucceeded {
		return &api.UpdateDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: stepOutputsNeedSuccessMessage,
		}, nil
	}
	_, swapped, err := a.compareAndSwapManualStatus(ctx, ref, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in DAG %s", request.StepName, request.Name)
		}
		if latest.Nodes[latestStepIdx].Step.HumanTask != nil {
			return errManualStepHumanTask
		}
		if outputs := request.Body.Outputs; outputs != nil {
			if err := supplyStepOutputs(latest.Nodes[latestStepIdx], *outputs); err != nil {
				return err
			}
		}
		setManualStepStatus(latest, latestStepIdx, newStatus)
		return nil
	})
	if err != nil {
		if outputsErr, ok := errors.AsType[*stepOutputsError](err); ok {
			return &api.UpdateDAGRunStepStatus400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: outputsErr.Error(),
			}, nil
		}
		if errors.Is(err, errManualStepHumanTask) {
			return &api.UpdateDAGRunStepStatus400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("human task step %s must be completed through the human-task API", request.StepName),
			}, nil
		}
		return nil, fmt.Errorf("error updating status: %w", err)
	}
	if !swapped {
		return &api.UpdateDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "DAG-run state changed before the step status could be updated",
		}, nil
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_step_status_update", withReplacedOutputs(map[string]any{
		"dag_name":   request.Name,
		"dag_run_id": request.DagRunId,
		"step_name":  request.StepName,
		"new_status": newStatus.String(),
	}, request.Body.Outputs))

	return &api.UpdateDAGRunStepStatus200Response{}, nil
}

// ApproveDAGRunStep approves a waiting step.
func (a *API) ApproveDAGRunStep(ctx context.Context, request api.ApproveDAGRunStepRequestObject) (api.ApproveDAGRunStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return &api.ApproveDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return &api.ApproveDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	dagStatus, err = a.waitForManualStepMutationReady(ctx, attempt, dagStatus)
	if err != nil {
		return nil, fmt.Errorf("error waiting for dag-run to settle: %w", err)
	}
	if dagStatus.Status != ir.Waiting {
		return &api.ApproveDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("dag-run is not waiting for approval (status: %s)", dagStatus.Status),
		}, nil
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.ApproveDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	if dagStatus.Nodes[stepIdx].Status != ir.NodeWaiting {
		return &api.ApproveDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("step %s is not waiting for approval (status: %s)", request.StepName, dagStatus.Nodes[stepIdx].Status),
		}, nil
	}
	if err := requireApprovalNode(dagStatus.Nodes[stepIdx], request.StepName); err != nil {
		return &api.ApproveDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	if err := validateRequiredInputs(dagStatus.Nodes[stepIdx].Step, request.Body); err != nil {
		return &api.ApproveDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	ctx, watch := a.watchManualResume(ctx, ref, dagStatus, request.StepName, true)
	defer watch.Done(ctx)
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, ref, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in DAG %s", request.StepName, request.Name)
		}
		latestNode := latest.Nodes[latestStepIdx]
		if err := requireApprovalNode(latestNode, request.StepName); err != nil {
			return err
		}
		if latestNode.Status != ir.NodeWaiting {
			return fmt.Errorf("step %s is not waiting for approval (status: %s)", request.StepName, latestNode.Status)
		}
		if err := validateRequiredInputs(latestNode.Step, request.Body); err != nil {
			return err
		}
		applyApproval(ctx, latestNode, request.Body)
		return nil
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return nil, fmt.Errorf("error persisting step approval: %w", err)
		}
		return &api.ApproveDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}
	if !swapped {
		return &api.ApproveDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "DAG-run state changed before the step could be approved",
		}, nil
	}

	// Resume DAG if no more waiting steps, or if the approval unblocked a step
	// while other manual steps keep waiting.
	shouldResume := humantask.ApprovalResumeReady(updated)
	if shouldResume {
		if resumeErr := a.resumeWaitingDAGRun(ctx, ref, updated); resumeErr != nil {
			logger.Error(ctx, "Failed to resume DAG", tag.Error(resumeErr))
			watch.Keep()
			a.logStepApproval(ctx, request.Name, request.DagRunId, "", request.StepName, false)
			if errors.Is(resumeErr, queue.ErrRetryStaleLatest) {
				return nil, staleManualResumeError()
			}
			return ptrOf(api.ApproveDAGRunStep503JSONResponse(approvalResumeFailure())), nil
		} else {
			logger.Info(ctx, "DAG resumed after approval",
				tag.RunID(request.DagRunId),
				slog.String("step", request.StepName),
			)
		}
	}

	a.logStepApproval(ctx, request.Name, request.DagRunId, "", request.StepName, shouldResume)

	return &api.ApproveDAGRunStep200JSONResponse{
		DagRunId: request.DagRunId,
		StepName: request.StepName,
		Resumed:  shouldResume,
	}, nil
}

func (a *API) ApproveSubDAGRunStep(ctx context.Context, request api.ApproveSubDAGRunStepRequestObject) (api.ApproveSubDAGRunStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	rootRef := ir.NewDAGRunRef(request.Name, request.DagRunId)
	mutationRef, dagStatus, err := a.getReferencedDAGRunStatusWithRef(ctx, rootRef, request.SubDAGRunId, "")
	if err != nil {
		return &api.ApproveSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub DAG-run ID %s not found", request.SubDAGRunId),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	attempt, err := a.getReferencedAttempt(ctx, rootRef, request.SubDAGRunId, dagStatus.Name)
	if err != nil {
		return &api.ApproveSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub DAG-run ID %s not found", request.SubDAGRunId),
		}, nil
	}
	dagStatus, err = a.waitForManualStepMutationReady(ctx, attempt, dagStatus)
	if err != nil {
		return nil, fmt.Errorf("error waiting for sub DAG-run to settle: %w", err)
	}
	if dagStatus.Status != ir.Waiting {
		return &api.ApproveSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("sub DAG-run is not waiting for approval (status: %s)", dagStatus.Status),
		}, nil
	}
	if mutationRef == rootRef {
		rootStatus, err := a.dagRunMgr.GetSavedStatus(ctx, rootRef)
		if err != nil {
			return nil, fmt.Errorf("error reading root dag-run status: %w", err)
		}
		if rootStatus.Status != ir.Waiting {
			return &api.ApproveSubDAGRunStep400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("root dag-run is not waiting for approval (status: %s)", rootStatus.Status),
			}, nil
		}
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.ApproveSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId),
		}, nil
	}

	if dagStatus.Nodes[stepIdx].Status != ir.NodeWaiting {
		return &api.ApproveSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("step %s is not waiting for approval (status: %s)", request.StepName, dagStatus.Nodes[stepIdx].Status),
		}, nil
	}
	if err := requireApprovalNode(dagStatus.Nodes[stepIdx], request.StepName); err != nil {
		return &api.ApproveSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	if err := validateRequiredInputs(dagStatus.Nodes[stepIdx].Step, request.Body); err != nil {
		return &api.ApproveSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	ctx, watch := a.watchManualResume(ctx, mutationRef, dagStatus, request.StepName, true)
	defer watch.Done(ctx)
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId)
		}
		latestNode := latest.Nodes[latestStepIdx]
		if err := requireApprovalNode(latestNode, request.StepName); err != nil {
			return err
		}
		if latestNode.Status != ir.NodeWaiting {
			return fmt.Errorf("step %s is not waiting for approval (status: %s)", request.StepName, latestNode.Status)
		}
		if err := validateRequiredInputs(latestNode.Step, request.Body); err != nil {
			return err
		}
		applyApproval(ctx, latestNode, request.Body)
		return nil
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return nil, fmt.Errorf("error persisting sub-DAG step approval: %w", err)
		}
		return &api.ApproveSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}
	if !swapped {
		return &api.ApproveSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "sub DAG-run state changed before the step could be approved",
		}, nil
	}

	// Child runs resume only after every manual step is resolved.
	shouldResume := !hasWaitingSteps(updated.Nodes)
	if shouldResume {
		if err := a.resumeSubDAGRun(ctx, rootRef, mutationRef, request.SubDAGRunId, request.StepName); err != nil {
			logger.Error(ctx, "Failed to resume sub DAG", tag.Error(err))
			watch.Keep()
			shouldResume = false
		} else {
			logger.Info(ctx, "Sub DAG resumed after approval",
				tag.SubRunID(request.SubDAGRunId),
				slog.String("step", request.StepName),
			)
		}
	}

	a.logStepApproval(ctx, request.Name, request.DagRunId, request.SubDAGRunId, request.StepName, shouldResume)

	return &api.ApproveSubDAGRunStep200JSONResponse{
		DagRunId: request.SubDAGRunId,
		StepName: request.StepName,
		Resumed:  shouldResume,
	}, nil
}

func (a *API) GetDAGRunStepMessages(ctx context.Context, request api.GetDAGRunStepMessagesRequestObject) (api.GetDAGRunStepMessagesResponseObject, error) {
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.GetDAGRunStepMessages404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	node, err := dagStatus.NodeByName(request.StepName)
	if err != nil {
		return api.GetDAGRunStepMessages404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.GetDAGRunStepMessages404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run attempt not found for %s/%s", request.Name, request.DagRunId),
		}, nil
	}

	messages, err := a.stepChatMessages(ctx, dagStatus, node, attempt)
	if err != nil {
		return nil, err
	}

	return api.GetDAGRunStepMessages200JSONResponse{
		Messages:         messages,
		ToolDefinitions:  toToolDefinitions(node.ToolDefinitions),
		SkillDefinitions: toSkillDefinitions(node.SkillDefinitions),
		StepStatus:       api.NodeStatus(node.Status),
		StepStatusLabel:  api.NodeStatusLabel(node.Status.String()),
		HasMore:          node.Status == ir.NodeRunning,
	}, nil
}

func (a *API) GetSubDAGRunStepMessages(ctx context.Context, request api.GetSubDAGRunStepMessagesRequestObject) (api.GetSubDAGRunStepMessagesResponseObject, error) {
	rootRef := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, rootRef, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.GetSubDAGRunStepMessages404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	node, err := dagStatus.NodeByName(request.StepName)
	if err != nil {
		return api.GetSubDAGRunStepMessages404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId),
		}, nil
	}

	attempt, err := a.getReferencedAttempt(ctx, rootRef, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return api.GetSubDAGRunStepMessages404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run attempt not found for %s", request.SubDAGRunId),
		}, nil
	}

	messages, err := a.stepChatMessages(ctx, dagStatus, node, attempt)
	if err != nil {
		return nil, err
	}

	return api.GetSubDAGRunStepMessages200JSONResponse{
		Messages:         messages,
		ToolDefinitions:  toToolDefinitions(node.ToolDefinitions),
		SkillDefinitions: toSkillDefinitions(node.SkillDefinitions),
		StepStatus:       api.NodeStatus(node.Status),
		StepStatusLabel:  api.NodeStatusLabel(node.Status.String()),
		HasMore:          node.Status == ir.NodeRunning,
	}, nil
}

// RejectDAGRunStep rejects a waiting step.
func (a *API) RejectDAGRunStep(ctx context.Context, request api.RejectDAGRunStepRequestObject) (api.RejectDAGRunStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return &api.RejectDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return &api.RejectDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	dagStatus, err = a.waitForManualStepMutationReady(ctx, attempt, dagStatus)
	if err != nil {
		return nil, fmt.Errorf("error waiting for dag-run to settle: %w", err)
	}
	if dagStatus.Status != ir.Waiting {
		return &api.RejectDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("dag-run is not waiting for approval (status: %s)", dagStatus.Status),
		}, nil
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.RejectDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	if dagStatus.Nodes[stepIdx].Status != ir.NodeWaiting {
		return &api.RejectDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("step %s is not waiting for approval (status: %s)", request.StepName, dagStatus.Nodes[stepIdx].Status),
		}, nil
	}
	if err := requireApprovalNode(dagStatus.Nodes[stepIdx], request.StepName); err != nil {
		return &api.RejectDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	var reason *string
	if request.Body != nil {
		reason = request.Body.Reason
	}
	_, swapped, err := a.compareAndSwapManualStatus(ctx, ref, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in DAG %s", request.StepName, request.Name)
		}
		latestNode := latest.Nodes[latestStepIdx]
		if err := requireApprovalNode(latestNode, request.StepName); err != nil {
			return err
		}
		if latestNode.Status != ir.NodeWaiting {
			return fmt.Errorf("step %s is not waiting for approval (status: %s)", request.StepName, latestNode.Status)
		}
		applyRejection(ctx, latestNode, latest, reason)
		return nil
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return nil, fmt.Errorf("error persisting step rejection: %w", err)
		}
		return &api.RejectDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}
	if !swapped {
		return &api.RejectDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "DAG-run state changed before the step could be rejected",
		}, nil
	}

	logger.Info(ctx, "Step rejected",
		tag.RunID(request.DagRunId),
		slog.String("step", request.StepName),
	)

	a.logStepRejection(ctx, request.Name, request.DagRunId, "", request.StepName, reason)

	return &api.RejectDAGRunStep200JSONResponse{
		DagRunId: request.DagRunId,
		StepName: request.StepName,
	}, nil
}

// RejectSubDAGRunStep rejects a waiting step in a sub DAG-run.
func (a *API) RejectSubDAGRunStep(ctx context.Context, request api.RejectSubDAGRunStepRequestObject) (api.RejectSubDAGRunStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	rootRef := ir.NewDAGRunRef(request.Name, request.DagRunId)
	mutationRef, dagStatus, err := a.getReferencedDAGRunStatusWithRef(ctx, rootRef, request.SubDAGRunId, "")
	if err != nil {
		return &api.RejectSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub DAG-run ID %s not found", request.SubDAGRunId),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	attempt, err := a.getReferencedAttempt(ctx, rootRef, request.SubDAGRunId, dagStatus.Name)
	if err != nil {
		return &api.RejectSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub DAG-run ID %s not found", request.SubDAGRunId),
		}, nil
	}
	dagStatus, err = a.waitForManualStepMutationReady(ctx, attempt, dagStatus)
	if err != nil {
		return nil, fmt.Errorf("error waiting for sub DAG-run to settle: %w", err)
	}
	if dagStatus.Status != ir.Waiting {
		return &api.RejectSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("sub DAG-run is not waiting for approval (status: %s)", dagStatus.Status),
		}, nil
	}
	if mutationRef == rootRef {
		rootStatus, err := a.dagRunMgr.GetSavedStatus(ctx, rootRef)
		if err != nil {
			return nil, fmt.Errorf("error reading root dag-run status: %w", err)
		}
		if rootStatus.Status != ir.Waiting {
			return &api.RejectSubDAGRunStep400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("root dag-run is not waiting for approval (status: %s)", rootStatus.Status),
			}, nil
		}
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.RejectSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId),
		}, nil
	}

	if dagStatus.Nodes[stepIdx].Status != ir.NodeWaiting {
		return &api.RejectSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("step %s is not waiting for approval (status: %s)", request.StepName, dagStatus.Nodes[stepIdx].Status),
		}, nil
	}
	if err := requireApprovalNode(dagStatus.Nodes[stepIdx], request.StepName); err != nil {
		return &api.RejectSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	var reason *string
	if request.Body != nil {
		reason = request.Body.Reason
	}
	ctx, watch := a.watchManualResume(ctx, mutationRef, dagStatus, request.StepName, true)
	defer watch.Done(ctx)
	_, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId)
		}
		latestNode := latest.Nodes[latestStepIdx]
		if err := requireApprovalNode(latestNode, request.StepName); err != nil {
			return err
		}
		if latestNode.Status != ir.NodeWaiting {
			return fmt.Errorf("step %s is not waiting for approval (status: %s)", request.StepName, latestNode.Status)
		}
		applyRejection(ctx, latestNode, latest, reason)
		return nil
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return nil, fmt.Errorf("error persisting sub-DAG step rejection: %w", err)
		}
		return &api.RejectSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}
	if !swapped {
		return &api.RejectSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "sub DAG-run state changed before the step could be rejected",
		}, nil
	}

	logger.Info(ctx, "Sub DAG step rejected",
		tag.SubRunID(request.SubDAGRunId),
		slog.String("step", request.StepName),
	)
	// Ancestors waiting on the rejected run take its result instead of
	// waiting on a run that does not continue.
	if mutationRef == rootRef {
		if _, err := a.resumeSubDAGRunAncestors(ctx, rootRef, request.SubDAGRunId, request.StepName, dagrun.RetryLeafReuse); err != nil {
			logger.Error(ctx, "Failed to resume ancestors of rejected sub DAG", tag.Error(err))
			watch.Keep()
		}
	}

	a.logStepRejection(ctx, request.Name, request.DagRunId, request.SubDAGRunId, request.StepName, reason)

	return &api.RejectSubDAGRunStep200JSONResponse{
		DagRunId: request.SubDAGRunId,
		StepName: request.StepName,
	}, nil
}

// PushBackDAGRunStep pushes back a waiting step for re-execution with feedback.
func (a *API) PushBackDAGRunStep(ctx context.Context, request api.PushBackDAGRunStepRequestObject) (api.PushBackDAGRunStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return &api.PushBackDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return &api.PushBackDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}, nil
	}
	dagStatus, err = a.waitForManualStepMutationReady(ctx, attempt, dagStatus)
	if err != nil {
		return nil, fmt.Errorf("error waiting for dag-run to settle: %w", err)
	}
	if dagStatus.Status != ir.Waiting {
		return &api.PushBackDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("dag-run is not waiting for approval (status: %s)", dagStatus.Status),
		}, nil
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.PushBackDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	node := dagStatus.Nodes[stepIdx]

	if node.Status != ir.NodeWaiting {
		return &api.PushBackDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("step %s is not waiting for approval (status: %s)", request.StepName, node.Status),
		}, nil
	}

	if err := requireApprovalNode(node, request.StepName); err != nil {
		return &api.PushBackDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	if err := validatePushBackInputs(node.Step, request.Body); err != nil {
		return &api.PushBackDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	ctx, watch := a.watchManualResume(ctx, ref, dagStatus, request.StepName, false)
	defer watch.Done(ctx)

	var original *ir.DAGRunStatus
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, ref, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in DAG %s", request.StepName, request.Name)
		}
		latestNode := latest.Nodes[latestStepIdx]
		if err := requireApprovalNode(latestNode, request.StepName); err != nil {
			return err
		}
		if latestNode.Status != ir.NodeWaiting {
			return fmt.Errorf("step %s is not waiting for approval (status: %s)", request.StepName, latestNode.Status)
		}
		if err := validatePushBackInputs(latestNode.Step, request.Body); err != nil {
			return err
		}
		original, err = cloneManualStatus(latest)
		if err != nil {
			return fmt.Errorf("serialize status for push-back rollback: %w", err)
		}
		return applyPushBack(ctx, latestNode, latest, request.Body)
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return nil, fmt.Errorf("error persisting step push-back: %w", err)
		}
		return &api.PushBackDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}
	if !swapped {
		return &api.PushBackDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "DAG-run state changed before the step could be pushed back",
		}, nil
	}
	applied, err := cloneManualStatus(updated)
	if err != nil {
		return nil, fmt.Errorf("error serializing pushed-back status: %w", err)
	}
	updatedNode, err := updated.NodeByName(request.StepName)
	if err != nil {
		return nil, fmt.Errorf("error reading pushed-back step: %w", err)
	}
	approvalIteration := updatedNode.ApprovalIteration

	if err := a.resumeWaitingDAGRun(ctx, ref, updated); err != nil {
		logger.Error(ctx, "Failed to resume DAG after push-back, rolling back", tag.Error(err))
		if rollbackErr := a.rollbackPushBack(ctx, ref, applied, original); rollbackErr != nil {
			watch.Keep()
			logger.Error(ctx, "Failed to rollback push-back state", tag.Error(rollbackErr))
		}
		return nil, fmt.Errorf("failed to resume DAG after push-back: %w", err)
	}

	logger.Info(ctx, "DAG resumed after push-back",
		tag.RunID(request.DagRunId),
		slog.String("step", request.StepName),
		slog.Int("iteration", approvalIteration),
	)

	a.logStepPushBack(ctx, request.Name, request.DagRunId, "", request.StepName, approvalIteration, true)

	return &api.PushBackDAGRunStep200JSONResponse{
		DagRunId:          request.DagRunId,
		StepName:          request.StepName,
		ApprovalIteration: approvalIteration,
		Resumed:           true,
	}, nil
}

// PushBackSubDAGRunStep pushes back a waiting step in a sub DAG-run for re-execution with feedback.
func (a *API) PushBackSubDAGRunStep(ctx context.Context, request api.PushBackSubDAGRunStepRequestObject) (api.PushBackSubDAGRunStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	rootRef := ir.NewDAGRunRef(request.Name, request.DagRunId)
	mutationRef, dagStatus, err := a.getReferencedDAGRunStatusWithRef(ctx, rootRef, request.SubDAGRunId, "")
	if err != nil {
		return &api.PushBackSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub DAG-run ID %s not found", request.SubDAGRunId),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	attempt, err := a.getReferencedAttempt(ctx, rootRef, request.SubDAGRunId, dagStatus.Name)
	if err != nil {
		return &api.PushBackSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub DAG-run ID %s not found", request.SubDAGRunId),
		}, nil
	}
	dagStatus, err = a.waitForManualStepMutationReady(ctx, attempt, dagStatus)
	if err != nil {
		return nil, fmt.Errorf("error waiting for sub DAG-run to settle: %w", err)
	}
	if dagStatus.Status != ir.Waiting {
		return &api.PushBackSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("sub DAG-run is not waiting for approval (status: %s)", dagStatus.Status),
		}, nil
	}
	if mutationRef == rootRef {
		rootStatus, err := a.dagRunMgr.GetSavedStatus(ctx, rootRef)
		if err != nil {
			return nil, fmt.Errorf("error reading root dag-run status: %w", err)
		}
		// The root resumes with the sub-run.
		if err := a.requireDAGRunStatusExecute(ctx, rootStatus); err != nil {
			return nil, err
		}
		if rootStatus.Status != ir.Waiting {
			return &api.PushBackSubDAGRunStep400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("root dag-run is not waiting for approval (status: %s)", rootStatus.Status),
			}, nil
		}
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.PushBackSubDAGRunStep404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId),
		}, nil
	}

	node := dagStatus.Nodes[stepIdx]

	if node.Status != ir.NodeWaiting {
		return &api.PushBackSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("step %s is not waiting for approval (status: %s)", request.StepName, node.Status),
		}, nil
	}

	if err := requireApprovalNode(node, request.StepName); err != nil {
		return &api.PushBackSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	if err := validatePushBackInputs(node.Step, request.Body); err != nil {
		return &api.PushBackSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}

	ctx, watch := a.watchManualResume(ctx, mutationRef, dagStatus, request.StepName, false)
	defer watch.Done(ctx)

	var original *ir.DAGRunStatus
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId)
		}
		latestNode := latest.Nodes[latestStepIdx]
		if err := requireApprovalNode(latestNode, request.StepName); err != nil {
			return err
		}
		if latestNode.Status != ir.NodeWaiting {
			return fmt.Errorf("step %s is not waiting for approval (status: %s)", request.StepName, latestNode.Status)
		}
		if err := validatePushBackInputs(latestNode.Step, request.Body); err != nil {
			return err
		}
		original, err = cloneManualStatus(latest)
		if err != nil {
			return fmt.Errorf("serialize sub DAG-run status for push-back rollback: %w", err)
		}
		return applyPushBack(ctx, latestNode, latest, request.Body)
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return nil, fmt.Errorf("error persisting sub-DAG step push-back: %w", err)
		}
		return &api.PushBackSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: err.Error(),
		}, nil
	}
	if !swapped {
		return &api.PushBackSubDAGRunStep400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "sub DAG-run state changed before the step could be pushed back",
		}, nil
	}
	applied, err := cloneManualStatus(updated)
	if err != nil {
		return nil, fmt.Errorf("error serializing pushed-back sub DAG-run status: %w", err)
	}
	updatedNode, err := updated.NodeByName(request.StepName)
	if err != nil {
		return nil, fmt.Errorf("error reading pushed-back sub DAG-run step: %w", err)
	}
	approvalIteration := updatedNode.ApprovalIteration

	if err := a.resumeSubDAGRun(ctx, rootRef, mutationRef, request.SubDAGRunId, request.StepName); err != nil {
		logger.Error(ctx, "Failed to resume sub DAG after push-back, rolling back", tag.Error(err))
		if rollbackErr := a.rollbackPushBack(ctx, mutationRef, applied, original); rollbackErr != nil {
			watch.Keep()
			logger.Error(ctx, "Failed to rollback push-back state", tag.Error(rollbackErr))
		}
		return nil, fmt.Errorf("failed to resume sub DAG after push-back: %w", err)
	}

	logger.Info(ctx, "Sub DAG resumed after push-back",
		tag.SubRunID(request.SubDAGRunId),
		slog.String("step", request.StepName),
		slog.Int("iteration", approvalIteration),
	)

	a.logStepPushBack(ctx, request.Name, request.DagRunId, request.SubDAGRunId, request.StepName, approvalIteration, true)

	return &api.PushBackSubDAGRunStep200JSONResponse{
		DagRunId:          request.SubDAGRunId,
		SubDAGRunId:       &request.SubDAGRunId,
		StepName:          request.StepName,
		ApprovalIteration: approvalIteration,
		Resumed:           true,
	}, nil
}

// GetDAGRunDetails implements api.StrictServerInterface.
func (a *API) GetDAGRunDetails(ctx context.Context, request api.GetDAGRunDetailsRequestObject) (api.GetDAGRunDetailsResponseObject, error) {
	resp, err := withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs/{name}/{dagRunId}",
		dagName:  request.Name,
		dagRunID: request.DagRunId,
	}, func(readCtx context.Context) (api.GetDAGRunDetails200JSONResponse, error) {
		details, err := a.getDAGRunDetailsData(readCtx, request.Name, request.DagRunId)
		return details.response, err
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return &api.GetDAGRunDetailsdefaultJSONResponse{
				StatusCode: statusClientClosedRequest,
				Body:       dagRunReadCanceledResponse("dag-run details request canceled"),
			}, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return &api.GetDAGRunDetailsdefaultJSONResponse{
				StatusCode: http.StatusGatewayTimeout,
				Body:       dagRunReadTimeoutResponse("dag-run details request timed out"),
			}, nil
		}
		return nil, err
	}
	return &resp, nil
}

// DeleteDAGRun implements api.StrictServerInterface.
func (a *API) DeleteDAGRun(ctx context.Context, request api.DeleteDAGRunRequestObject) (api.DeleteDAGRunResponseObject, error) {
	if request.DagRunId == "latest" {
		return api.DeleteDAGRun400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "latest cannot be used when deleting a DAG-run; select a concrete dag-run ID",
		}, nil
	}

	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	workspaceName, err := a.workspaceNameForDAGRun(ctx, ref)
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return api.DeleteDAGRun404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("DAG run %s not found", request.DagRunId),
			}, nil
		}
		return nil, fmt.Errorf("resolve DAG run workspace before delete: %w", err)
	}
	if err := a.requireDAGWriteForWorkspace(ctx, workspaceName); err != nil {
		return nil, err
	}
	err = a.dagRunRepository.RemoveDAGRun(ctx, ref, persis.DAGRunRemoveOptions{RejectActive: true})
	// No run event reports a removal, which may be partial when it fails.
	a.runListings.changed()
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return api.DeleteDAGRun404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("DAG run %s not found", request.DagRunId),
			}, nil
		}
		if errors.Is(err, dagrun.ErrDAGRunActive) {
			status := strings.TrimPrefix(err.Error(), dagrun.ErrDAGRunActive.Error()+": ")
			if status == err.Error() {
				return api.DeleteDAGRun400JSONResponse{
					Code:    api.ErrorCodeBadRequest,
					Message: fmt.Sprintf("DAG run %s is active; stop or dequeue it before deleting", request.DagRunId),
				}, nil
			}
			return api.DeleteDAGRun400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("DAG run %s is %s; stop or dequeue it before deleting", request.DagRunId, status),
			}, nil
		}
		return nil, fmt.Errorf("error deleting DAG run: %w", err)
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_run_delete", map[string]any{
		"dag_name":   request.Name,
		"dag_run_id": request.DagRunId,
	})

	return api.DeleteDAGRun204Response{}, nil
}

// isDAGRunLookupNotFound reports whether a lookup confirmed that the run does
// not exist. Any other failure, including a run without readable status
// (ErrNoStatusData), leaves the run's existence unknown.
func isDAGRunLookupNotFound(err error) bool {
	return errors.Is(err, dagrun.ErrDAGRunIDNotFound)
}

// dagRunLookupError converts a failed run lookup into the error a handler
// returns: a 404 with the given message when the run is confirmed absent, and
// err itself, which answers 500, otherwise.
func dagRunLookupError(err error, format string, args ...any) error {
	if !isDAGRunLookupNotFound(err) {
		return err
	}
	return &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    fmt.Sprintf(format, args...),
	}
}

// findRunAttempt finds the attempt of a run ID, where "latest" selects the
// newest run of the DAG.
func (a *API) findRunAttempt(ctx context.Context, name, dagRunID string) (dagrun.Attempt, error) {
	if dagRunID != "latest" {
		return a.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(name, dagRunID))
	}
	return a.dagRunRepository.LatestAttempt(ctx, name, persis.DAGRunLatestAttemptOptions{})
}

// rootDAGRunDetails is a root run details response together with the attempt
// and status it was built from.
type rootDAGRunDetails struct {
	response api.GetDAGRunDetails200JSONResponse
	attempt  dagrun.Attempt
	status   *ir.DAGRunStatus
}

// getDAGRunDetailsData returns DAG run details data, along with the attempt
// and status it was built from. Used by the HTTP handler, the SSE fetcher and
// the MCP run reads, so all of them build the response the same way.
func (a *API) getDAGRunDetailsData(ctx context.Context, dagName, dagRunId string) (rootDAGRunDetails, error) {
	attempt, dagStatus, err := a.loadRootDAGRunDetailsAttemptAndStatus(ctx, dagName, dagRunId)
	if err != nil {
		return rootDAGRunDetails{}, err
	}
	return rootDAGRunDetails{
		response: api.GetDAGRunDetails200JSONResponse{
			DagRunDetails: a.toDAGRunDetailsWithSpecSource(ctx, attempt, *dagStatus),
		},
		attempt: attempt,
		status:  dagStatus,
	}, nil
}

func (a *API) loadRootDAGRunDetailsAttemptAndStatus(
	ctx context.Context,
	dagName, dagRunId string,
) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	attempt, err := a.findRunAttempt(ctx, dagName, dagRunId)
	if err != nil {
		if dagRunId == "latest" {
			return nil, nil, dagRunLookupError(err, "no dag-runs found for DAG %s", dagName)
		}
		return nil, nil, dagRunLookupError(err, "dag-run ID %s not found for DAG %s", dagRunId, dagName)
	}
	saved, err := attempt.ReadStatus(ctx)
	if err != nil {
		if dagRunId == "latest" {
			return nil, nil, fmt.Errorf("error getting latest status: %w", err)
		}
		return nil, nil, dagRunLookupError(err, "dag-run ID %s not found for DAG %s", dagRunId, dagName)
	}
	if saved == nil {
		return nil, nil, fmt.Errorf("latest dag-run status is unavailable for DAG %s", dagName)
	}
	if err := a.requireDAGRunStatusVisible(ctx, saved); err != nil {
		return nil, nil, err
	}
	status := a.dagRunMgr.ResolveRootStatus(ctx, attempt, saved)
	status = a.repairStaleRunOnRead(ctx, status, attempt.ID())
	// A live socket or a concurrent repair can already describe a later retry.
	// Keep the response on the attempt supplying the definition and outputs.
	if status.AttemptID != saved.AttemptID {
		status = saved
	}
	return attempt, status, nil
}

func (a *API) repairStaleRunOnRead(
	ctx context.Context,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) *ir.DAGRunStatus {
	if status == nil || a.dagRunLeaseStore == nil || a.workerHeartbeatStore == nil {
		return status
	}

	attemptID := status.AttemptID
	if attemptID == "" {
		attemptID = fallbackAttemptID
	}
	fallbackWorkerID := status.WorkerID
	if fallbackWorkerID == "" {
		fallbackWorkerID = a.workerIDFromClaim(ctx, status, attemptID)
	}

	reconciled, _, err := runtime.RepairStaleRemoteRun(ctx, runtime.StaleRunRepairConfig{
		DAGRunRepository:     a.dagRunRepository,
		DAGRunLeaseStore:     a.dagRunLeaseStore,
		WorkerHeartbeatStore: a.workerHeartbeatStore,
		StaleLeaseThreshold:  a.leaseStaleThreshold,
	}, status, attemptID, fallbackWorkerID)
	if err != nil {
		logger.Warn(ctx, "Failed to auto-repair stale distributed run on read",
			tag.DAG(status.Name),
			tag.RunID(status.DAGRunID),
			tag.AttemptID(status.AttemptID),
			tag.Error(err),
		)
		return status
	}
	if reconciled != nil {
		return reconciled
	}
	return status
}

func (a *API) workerIDFromClaim(
	ctx context.Context,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) string {
	if status == nil || status.WorkerID != "" || a.dagRunLeaseStore == nil {
		return ""
	}

	claimKey := status.EffectiveClaimKey()
	if claimKey == "" {
		claimKey = dispatch.AttemptKeyForStatus(status, fallbackAttemptID)
	}
	if claimKey == "" {
		return ""
	}

	lease, err := a.dagRunLeaseStore.Get(ctx, claimKey)
	if err != nil || lease == nil || !dispatch.IsRemoteWorkerID(lease.WorkerID) {
		return ""
	}

	return lease.WorkerID
}

func (a *API) toDAGRunDetailsWithSpecSource(ctx context.Context, attempt dagrun.Attempt, status ir.DAGRunStatus) api.DAGRunDetails {
	details := ToDAGRunDetails(status)
	a.resolveHumanTaskResumePending(ctx, nil, attempt, &status, &details)
	specFromFile, sourceFileName := a.dagRunSourceInfo(ctx, attempt)
	details.SpecFromFile = ptrOf(specFromFile)
	if sourceFileName != "" {
		details.SourceFileName = ptrOf(sourceFileName)
	}
	details.BackfillSlot = a.backfillRunSlot(ctx, status)
	return details
}

// resolveHumanTaskResumePending corrects the resume-pending flags of a queued
// run whose resume the dispatcher has not acknowledged: a resume whose queue
// item is listed is not pending. A queue read that fails keeps the run
// pending, so recovery stays offered; repeating a resume is idempotent.
func (a *API) resolveHumanTaskResumePending(
	ctx context.Context,
	dag *ir.DAG,
	attempt dagrun.Attempt,
	status *ir.DAGRunStatus,
	details *api.DAGRunDetails,
) {
	if details == nil || !queue.ResumeAdmissionPending(status) {
		return
	}
	humanTaskPending := details.HumanTaskResumePending != nil && *details.HumanTaskResumePending
	approvalCheck := a.queueStore != nil && details.ApprovalResumePending == nil && hasRootApproval(status)
	if !humanTaskPending && !approvalCheck {
		return
	}
	if status.ProcGroup == "" {
		if attempt == nil && a.dagRunRepository != nil {
			if found, err := a.dagRunRepository.FindAttempt(ctx, status.DAGRun()); err == nil {
				attempt = found
			}
		}
		if attempt != nil {
			if loaded, err := attempt.ReadDAG(ctx); err == nil {
				dag = loaded
			}
		}
	}
	unpublished, err := queue.ResumeAdmissionUnpublished(ctx, a.queueStore, dag, status)
	if err == nil && !unpublished {
		if humanTaskPending {
			details.HumanTaskResumePending = nil
		}
		return
	}
	if approvalCheck {
		details.ApprovalResumePending = ptrOf(true)
	}
}

// backfillRunSlot tells which of its backfill's slots a backfill run ran,
// or nil for another run or when the backfill's record cannot be read.
func (a *API) backfillRunSlot(ctx context.Context, status ir.DAGRunStatus) *api.BackfillRunSlot {
	if status.BackfillID == "" || a.backfillStore == nil {
		return nil
	}
	at, err := stringutil.ParseTime(status.ScheduleTime)
	if err != nil {
		return nil
	}
	record, err := a.backfillStore.Get(ctx, status.BackfillID)
	if err != nil {
		return nil
	}
	position, ok := record.SlotPosition(at)
	if !ok {
		return nil
	}
	return &api.BackfillRunSlot{Index: position, Count: len(record.Slots)}
}

// GetDAGRunSpec returns the YAML spec used for a specific DAG-run.
// It reads from the DAG-run attempt's YamlData field to ensure we return
// the exact spec used at execution time, not the current spec.
func (a *API) GetDAGRunSpec(ctx context.Context, request api.GetDAGRunSpecRequestObject) (api.GetDAGRunSpecResponseObject, error) {
	notFoundMsg := fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name)
	if request.DagRunId == "latest" {
		notFoundMsg = fmt.Sprintf("no dag-runs found for DAG %s", request.Name)
	}

	attempt, err := a.findRunAttempt(ctx, request.Name, request.DagRunId)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return &api.GetDAGRunSpec404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: notFoundMsg,
		}, nil
	}
	workspaceName, err := workspaceNameForAttempt(ctx, attempt)
	if err != nil {
		return nil, err
	}
	if err := a.requireWorkspaceVisible(ctx, workspaceName); err != nil {
		return nil, err
	}

	dag, err := a.getSpecDAGFromAttempt(ctx, attempt)
	if err != nil {
		return &api.GetDAGRunSpec404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("DAG spec not found for dag-run %s", request.DagRunId),
		}, nil
	}

	response := &api.GetDAGRunSpec200JSONResponse{
		Spec:           string(dag.YamlData),
		ReferenceScope: a.readableReferenceScope(ctx, a.runSpecReferenceScope(ctx, dag)),
	}
	if dag.Type != "" {
		response.Type = ptrOf(api.DAGType(dag.Type))
	}
	return response, nil
}

// GetSubDAGRunDetails implements api.StrictServerInterface.
func (a *API) GetSubDAGRunDetails(ctx context.Context, request api.GetSubDAGRunDetailsRequestObject) (api.GetSubDAGRunDetailsResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	type subDetailsRead struct {
		details    api.DAGRunDetails
		visibleErr error
	}
	read, err := withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint:    "/dag-runs/{name}/{dagRunId}/sub/{subDAGRunId}",
		dagName:     request.Name,
		dagRunID:    request.DagRunId,
		subDAGRunID: request.SubDAGRunId,
	}, func(readCtx context.Context) (subDetailsRead, error) {
		dagStatus, err := a.getReferencedDAGRunStatus(readCtx, root, request.SubDAGRunId, "")
		if err != nil {
			return subDetailsRead{}, err
		}
		if visibleErr := a.requireDAGRunStatusVisible(readCtx, dagStatus); visibleErr != nil {
			return subDetailsRead{visibleErr: visibleErr}, nil
		}
		details := ToDAGRunDetails(*dagStatus)
		a.setChildFailureIDs(readCtx, root, dagStatus, &details)
		a.resolveHumanTaskResumePending(readCtx, nil, nil, dagStatus, &details)
		return subDetailsRead{details: details}, nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return &api.GetSubDAGRunDetailsdefaultJSONResponse{
				StatusCode: statusClientClosedRequest,
				Body:       dagRunReadCanceledResponse("sub dag-run details request canceled"),
			}, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return &api.GetSubDAGRunDetailsdefaultJSONResponse{
				StatusCode: http.StatusGatewayTimeout,
				Body:       dagRunReadTimeoutResponse("sub dag-run details request timed out"),
			}, nil
		}
		return nil, dagRunLookupError(err, "sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name)
	}
	if read.visibleErr != nil {
		return nil, read.visibleErr
	}
	return &api.GetSubDAGRunDetails200JSONResponse{
		DagRunDetails: read.details,
	}, nil
}

// GetSubDAGRunSpec returns the YAML spec used for a specific sub-DAG run.
func (a *API) GetSubDAGRunSpec(ctx context.Context, request api.GetSubDAGRunSpecRequestObject) (api.GetSubDAGRunSpecResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	attempt, err := a.getReferencedAttempt(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return &api.GetSubDAGRunSpec404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	workspaceName, err := workspaceNameForAttempt(ctx, attempt)
	if err != nil {
		return nil, err
	}
	if err := a.requireWorkspaceVisible(ctx, workspaceName); err != nil {
		return nil, err
	}

	dag, err := a.getSpecDAGFromAttempt(ctx, attempt)
	if err != nil {
		return &api.GetSubDAGRunSpec404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("DAG spec not found for sub dag-run %s", request.SubDAGRunId),
		}, nil
	}

	return &api.GetSubDAGRunSpec200JSONResponse{
		Spec: string(dag.YamlData),
	}, nil
}

// getSpecDAGFromAttempt reads the DAG of a DAG run attempt that has a YAML
// spec, or returns an error when the attempt has none.
// runSpecReferenceScope lists the values that steps of a run's definition can
// reference. The stored DAG of a run holds all of them but env, which comes
// from its definition text, loaded without fetching a params schema.
func (a *API) runSpecReferenceScope(ctx context.Context, dag *ir.DAG) *api.ReferenceScope {
	scope := buildReferenceScope(dag)
	loaded, _ := a.dagRepository.LoadSpec(ctx, dag.YamlData, dag.Name, persis.DAGLoadOptions{
		AllowBuildErrors:   true,
		WithoutSchemaFetch: true,
	})
	if loaded != nil {
		scope.Env = scopeEnv(loaded)
	}
	return scope
}

func (a *API) getSpecDAGFromAttempt(ctx context.Context, attempt dagrun.Attempt) (*ir.DAG, error) {
	dag, err := attempt.ReadDAG(ctx)
	if err != nil || dag == nil || len(dag.YamlData) == 0 {
		return nil, fmt.Errorf("DAG spec not found")
	}
	return dag, nil
}

func (a *API) GetSubDAGRunLog(ctx context.Context, request api.GetSubDAGRunLogRequestObject) (api.GetSubDAGRunLogResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return &api.GetSubDAGRunLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	options, err := a.buildLogReadOptions(request.Params.Head, request.Params.Tail, request.Params.Offset, request.Params.Limit)
	if err != nil {
		return nil, err
	}
	content, lineCount, totalLines, hasMore, isEstimate, err := fileutil.ReadLogContent(dagStatus.Log, options)
	if err != nil {
		if strings.Contains(err.Error(), "file not found") {
			return &api.GetSubDAGRunLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", dagStatus.Log, err)
	}

	return &api.GetSubDAGRunLog200JSONResponse{
		Content:    content,
		LineCount:  ptrOf(lineCount),
		TotalLines: ptrOf(totalLines),
		HasMore:    ptrOf(hasMore),
		IsEstimate: ptrOf(isEstimate),
	}, nil
}

func (a *API) DownloadSubDAGRunLog(ctx context.Context, request api.DownloadSubDAGRunLogRequestObject) (api.DownloadSubDAGRunLogResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return &api.DownloadSubDAGRunLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	reader, err := a.dagRunRepository.OpenLog(ctx, dagStatus.Log)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &api.DownloadSubDAGRunLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", dagStatus.Log, err)
	}

	return &logFileResponse{
		ctx:      ctx,
		reader:   reader,
		filename: fmt.Sprintf("%s-%s-sub-%s-scheduler.log", sanitizeFilename(request.Name), sanitizeFilename(request.DagRunId), sanitizeFilename(request.SubDAGRunId)),
	}, nil
}

func (a *API) GetSubDAGRunArtifacts(ctx context.Context, request api.GetSubDAGRunArtifactsRequestObject) (api.GetSubDAGRunArtifactsResponseObject, error) {
	status, err := a.getSubDAGRunArtifactStatus(ctx, request.Name, request.DagRunId, request.SubDAGRunId)
	if err != nil {
		if isArtifactStatusNotFound(err) {
			return &api.GetSubDAGRunArtifacts404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("get sub dag-run artifact status: %w", err)
	}
	if err := a.requireDAGRunStatusVisible(ctx, status); err != nil {
		return nil, err
	}

	items, err := listArtifactTree(status.ArchiveDir, artifactListRecursive(request.Params.Recursive))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errArtifactUnavailable) {
			return &api.GetSubDAGRunArtifacts404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("list sub dag-run artifacts: %w", err)
	}

	return &api.GetSubDAGRunArtifacts200JSONResponse{
		Items: items,
	}, nil
}

func (a *API) GetSubDAGRunArtifactPreview(ctx context.Context, request api.GetSubDAGRunArtifactPreviewRequestObject) (api.GetSubDAGRunArtifactPreviewResponseObject, error) {
	status, err := a.getSubDAGRunArtifactStatus(ctx, request.Name, request.DagRunId, request.SubDAGRunId)
	if err != nil {
		if isArtifactStatusNotFound(err) {
			return &api.GetSubDAGRunArtifactPreview404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("get sub dag-run artifact status: %w", err)
	}
	if err := a.requireDAGRunStatusVisible(ctx, status); err != nil {
		return nil, err
	}

	preview, err := buildArtifactPreview(status.ArchiveDir, string(request.Params.Path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errArtifactUnavailable) {
			return &api.GetSubDAGRunArtifactPreview404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact file not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("preview sub dag-run artifact: %w", err)
	}

	return api.GetSubDAGRunArtifactPreview200JSONResponse(preview), nil
}

func (a *API) DownloadSubDAGRunArtifact(ctx context.Context, request api.DownloadSubDAGRunArtifactRequestObject) (api.DownloadSubDAGRunArtifactResponseObject, error) {
	status, err := a.getSubDAGRunArtifactStatus(ctx, request.Name, request.DagRunId, request.SubDAGRunId)
	if err != nil {
		if isArtifactStatusNotFound(err) {
			return &api.DownloadSubDAGRunArtifact404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact directory not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("get sub dag-run artifact status: %w", err)
	}
	if err := a.requireDAGRunStatusVisible(ctx, status); err != nil {
		return nil, err
	}

	file, info, err := openArtifactFile(status.ArchiveDir, string(request.Params.Path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errArtifactUnavailable) {
			return &api.DownloadSubDAGRunArtifact404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("artifact file not found for sub dag-run %s", request.SubDAGRunId),
			}, nil
		}
		return nil, fmt.Errorf("open sub dag-run artifact: %w", err)
	}

	return &api.DownloadSubDAGRunArtifact200ApplicationoctetStreamResponse{
		Body: file,
		Headers: api.DownloadSubDAGRunArtifact200ResponseHeaders{
			ContentDisposition: ptrOf(fmt.Sprintf("attachment; filename=\"%s\"", sanitizeFilename(info.Name()))),
		},
		ContentLength: info.Size(),
	}, nil
}

func (a *API) GetSubDAGRunStepLog(ctx context.Context, request api.GetSubDAGRunStepLogRequestObject) (api.GetSubDAGRunStepLogResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return &api.GetSubDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	node, err := dagStatus.NodeByName(request.StepName)
	if err != nil {
		return &api.GetSubDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	options, err := a.buildLogReadOptions(request.Params.Head, request.Params.Tail, request.Params.Offset, request.Params.Limit)
	if err != nil {
		return nil, err
	}
	logFile := selectLogFile(node, valueOf(request.Params.Stream))

	content, lineCount, totalLines, hasMore, isEstimate, err := fileutil.ReadLogContent(logFile, options)
	if err != nil {
		if strings.Contains(err.Error(), "file not found") {
			return &api.GetSubDAGRunStepLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for step %s", request.StepName),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", logFile, err)
	}

	return &api.GetSubDAGRunStepLog200JSONResponse{
		Content:    content,
		LineCount:  ptrOf(lineCount),
		TotalLines: ptrOf(totalLines),
		HasMore:    ptrOf(hasMore),
		IsEstimate: ptrOf(isEstimate),
	}, nil
}

func (a *API) DownloadSubDAGRunStepLog(ctx context.Context, request api.DownloadSubDAGRunStepLogRequestObject) (api.DownloadSubDAGRunStepLogResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return &api.DownloadSubDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	node, err := dagStatus.NodeByName(request.StepName)
	if err != nil {
		return &api.DownloadSubDAGRunStepLog404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}

	logFile, streamName := node.Stdout, "stdout"
	if request.Params.Stream != nil && *request.Params.Stream == api.StreamStderr {
		logFile, streamName = node.Stderr, "stderr"
	}

	reader, err := a.dagRunRepository.OpenLog(ctx, logFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &api.DownloadSubDAGRunStepLog404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("log file not found for step %s", request.StepName),
			}, nil
		}
		return nil, fmt.Errorf("error reading %s: %w", logFile, err)
	}

	return &logFileResponse{
		ctx:      ctx,
		reader:   reader,
		filename: fmt.Sprintf("%s-%s-sub-%s-%s-%s.log", sanitizeFilename(request.Name), sanitizeFilename(request.DagRunId), sanitizeFilename(request.SubDAGRunId), sanitizeFilename(request.StepName), streamName),
	}, nil
}

func (a *API) DownloadSubDAGRunStepLogs(ctx context.Context, request api.DownloadSubDAGRunStepLogsRequestObject) (api.DownloadSubDAGRunStepLogsResponseObject, error) {
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return &api.DownloadSubDAGRunStepLogs404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
			}, nil
		}
		return nil, err
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	return &stepLogArchiveResponse{
		ctx:      ctx,
		status:   dagStatus,
		openLog:  a.dagRunRepository.OpenLog,
		filename: fmt.Sprintf("%s-%s-sub-%s-steps.zip", sanitizeFilename(request.Name), sanitizeFilename(request.DagRunId), sanitizeFilename(request.SubDAGRunId)),
	}, nil
}

func (a *API) UpdateSubDAGRunStepStatus(ctx context.Context, request api.UpdateSubDAGRunStepStatusRequestObject) (api.UpdateSubDAGRunStepStatusResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	mutationRef, dagStatus, err := a.getReferencedDAGRunStatusWithRef(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		return &api.UpdateSubDAGRunStepStatus404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
		}, nil
	}
	if err := a.requireDAGRunStatusExecute(ctx, dagStatus); err != nil {
		return nil, err
	}
	if dagStatus.Status == ir.NotStarted || dagStatus.Status.IsActive() {
		return &api.UpdateSubDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("dag-run ID %s for DAG %s is still active", request.SubDAGRunId, request.Name),
		}, nil
	}
	if mutationRef == root {
		rootStatus, err := a.dagRunMgr.GetSavedStatus(ctx, root)
		if err != nil {
			return nil, fmt.Errorf("error reading root dag-run status: %w", err)
		}
		if rootStatus.Status == ir.NotStarted || rootStatus.Status.IsActive() {
			return &api.UpdateSubDAGRunStepStatus400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("root dag-run ID %s for DAG %s is still active", request.DagRunId, request.Name),
			}, nil
		}
	}

	stepIdx := findStepByName(dagStatus.Nodes, request.StepName)
	if stepIdx < 0 {
		return &api.UpdateSubDAGRunStepStatus404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG %s", request.StepName, request.Name),
		}, nil
	}
	if dagStatus.Nodes[stepIdx].Step.HumanTask != nil {
		return &api.UpdateSubDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("human task step %s must be completed through the human-task API", request.StepName),
		}, nil
	}

	newStatus := nodeStatusMapping[request.Body.Status]
	if request.Body.Outputs != nil && newStatus != ir.NodeSucceeded {
		return &api.UpdateSubDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: stepOutputsNeedSuccessMessage,
		}, nil
	}
	_, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, dagStatus, func(latest *ir.DAGRunStatus) error {
		latestStepIdx := findStepByName(latest.Nodes, request.StepName)
		if latestStepIdx < 0 {
			return fmt.Errorf("step %s not found in sub DAG-run %s", request.StepName, request.SubDAGRunId)
		}
		if latest.Nodes[latestStepIdx].Step.HumanTask != nil {
			return errManualStepHumanTask
		}
		if outputs := request.Body.Outputs; outputs != nil {
			if err := supplyStepOutputs(latest.Nodes[latestStepIdx], *outputs); err != nil {
				return err
			}
		}
		setManualStepStatus(latest, latestStepIdx, newStatus)
		return nil
	})
	if err != nil {
		if outputsErr, ok := errors.AsType[*stepOutputsError](err); ok {
			return &api.UpdateSubDAGRunStepStatus400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: outputsErr.Error(),
			}, nil
		}
		if errors.Is(err, errManualStepHumanTask) {
			return &api.UpdateSubDAGRunStepStatus400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("human task step %s must be completed through the human-task API", request.StepName),
			}, nil
		}
		return nil, fmt.Errorf("error updating status: %w", err)
	}
	if !swapped {
		return &api.UpdateSubDAGRunStepStatus400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "sub DAG-run state changed before the step status could be updated",
		}, nil
	}

	a.logAudit(ctx, audit.CategoryDAG, "sub_dag_step_status_update", withReplacedOutputs(map[string]any{
		"dag_name":       request.Name,
		"dag_run_id":     request.DagRunId,
		"sub_dag_run_id": request.SubDAGRunId,
		"step_name":      request.StepName,
		"new_status":     newStatus.String(),
	}, request.Body.Outputs))

	return &api.UpdateSubDAGRunStepStatus200Response{}, nil
}

var nodeStatusMapping = map[api.NodeStatus]ir.NodeStatus{
	api.NodeStatusNotStarted:     ir.NodeNotStarted,
	api.NodeStatusRunning:        ir.NodeRunning,
	api.NodeStatusFailed:         ir.NodeFailed,
	api.NodeStatusAborted:        ir.NodeAborted,
	api.NodeStatusSuccess:        ir.NodeSucceeded,
	api.NodeStatusSkipped:        ir.NodeSkipped,
	api.NodeStatusPartialSuccess: ir.NodePartiallySucceeded,
	api.NodeStatusWaiting:        ir.NodeWaiting,
	api.NodeStatusRejected:       ir.NodeRejected,
	api.NodeStatusRetrying:       ir.NodeRetrying,
}

// setManualStepStatus sets the status a person gave a step, and the status and
// the error of the run that follow from it. The error of an incomplete run names
// its aborted steps, so it changes with them; other errors stay.
func setManualStepStatus(status *ir.DAGRunStatus, stepIdx int, newStatus ir.NodeStatus) {
	before := ir.IncompleteRunError(abortedSteps(status.Nodes))
	status.Nodes[stepIdx].Status = newStatus
	status.Status = deriveManualDAGRunStatus(status.Nodes, status.Status)
	if !status.Incomplete {
		return
	}

	status.Incomplete = status.Status == ir.Aborted
	others, found := strings.CutPrefix(status.Error, before)
	switch {
	case !found:
	case status.Incomplete:
		status.Error = ir.IncompleteRunError(abortedSteps(status.Nodes)) + others
	default:
		status.Error = strings.TrimPrefix(others, "; ")
	}
}

func abortedSteps(nodes []*ir.Node) []string {
	var names []string
	for _, node := range nodes {
		if node != nil && node.Status == ir.NodeAborted {
			names = append(names, node.Step.Name)
		}
	}
	return names
}

const stepOutputsNeedSuccessMessage = "outputs can be set only when a step is marked successful"

// stepOutputsError reports supplied outputs that a step cannot publish.
type stepOutputsError struct {
	cause error
}

func (e *stepOutputsError) Error() string {
	return "invalid outputs: " + e.cause.Error()
}

// supplyStepOutputs records outputs as published by the step.
func supplyStepOutputs(node *ir.Node, outputs map[string]string) error {
	data := runtime.NodeData{Step: node.Step, State: runtime.NodeState{
		OutputVariables:  node.OutputVariables,
		OutputValue:      node.OutputValue,
		OutputsValue:     node.OutputsValue,
		StepOutputsValue: node.StepOutputsValue,
		MaskedOutputs:    node.MaskedOutputs,
	}}
	if err := data.SupplyOutputs(outputs); err != nil {
		return &stepOutputsError{cause: err}
	}
	node.OutputVariables = data.State.OutputVariables
	node.OutputValue = data.State.OutputValue
	node.StepOutputsValue = data.State.StepOutputsValue
	node.MaskedOutputs = data.State.MaskedOutputs
	return nil
}

// withReplacedOutputs adds the names of replaced outputs to audit details.
// Their values stay out of the audit log.
func withReplacedOutputs(details map[string]any, outputs *map[string]string) map[string]any {
	if outputs != nil {
		details["replaced_outputs"] = slices.Sorted(maps.Keys(*outputs))
	}
	return details
}

func deriveManualDAGRunStatus(nodes []*ir.Node, fallback ir.Status) ir.Status {
	if len(nodes) == 0 {
		return fallback
	}

	var (
		hasRunning              bool
		hasRetrying             bool
		hasWaiting              bool
		hasRejected             bool
		hasFailed               bool
		hasUncontinuableFailure bool
		hasContinuableFailure   bool
		hasAborted              bool
		hasPartial              bool
		hasSuccess              bool
		hasNotStarted           bool
		isAgentDAG              bool
	)

	for _, node := range nodes {
		if node == nil {
			continue
		}
		isAgentDAG = isAgentDAG || node.Step.Name == ir.AgentStepName
		switch node.Status {
		case ir.NodeRunning:
			hasRunning = true
		case ir.NodeRetrying:
			hasRetrying = true
		case ir.NodeWaiting:
			hasWaiting = true
		case ir.NodeRejected:
			hasRejected = true
		case ir.NodeFailed:
			hasFailed = true
			if node.Step.ContinueOn.Failure {
				hasContinuableFailure = true
			} else {
				hasUncontinuableFailure = true
			}
		case ir.NodeAborted:
			hasAborted = true
		case ir.NodePartiallySucceeded:
			hasPartial = true
			hasSuccess = true
		case ir.NodeSucceeded, ir.NodeSkipped:
			hasSuccess = true
		case ir.NodeNotStarted:
			hasNotStarted = true
		}
	}

	switch {
	case hasRunning:
		return ir.Running
	case hasRetrying:
		return ir.Running
	case hasWaiting:
		return ir.Waiting
	case hasRejected:
		return ir.Rejected
	case hasFailed && hasUncontinuableFailure:
		return ir.Failed
	case hasContinuableFailure && hasSuccess && hasAborted && !isAgentDAG:
		return ir.Aborted
	case hasFailed && hasContinuableFailure && hasSuccess:
		return ir.PartiallySucceeded
	case hasFailed:
		return ir.Failed
	case hasAborted:
		return ir.Aborted
	case hasPartial:
		return ir.PartiallySucceeded
	case hasNotStarted && !hasSuccess:
		return ir.NotStarted
	case hasNotStarted:
		return ir.PartiallySucceeded
	default:
		return ir.Succeeded
	}
}

// SubmitRetry submits a retry without waiting and returns its concrete run ID.
func (a *API) SubmitRetry(ctx context.Context, request api.RetryDAGRunRequestObject) (string, error) {
	result, err := a.retryDAGRunRequest(ctx, request, retryDAGRunOptions{})
	return result.runID, err
}

// RetryAttempt retries a failure in the running attempt that the request names.
// It never starts a new attempt of the root run.
func (a *API) RetryAttempt(ctx context.Context, request api.RetryAttemptRequestObject) (api.RetryAttemptResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}
	req, err := toStepRetryRequest(request)
	if err != nil {
		return nil, err
	}
	req.Actor = triggerActorFromContext(ctx)
	dag, err := a.requireRetryableAttempt(ctx, req)
	if err != nil {
		return nil, err
	}

	result := retryResultRejected
	defer func() {
		a.logAudit(context.WithoutCancel(ctx), audit.CategoryDAG, "dag_retry", map[string]any{
			"dag_name": req.Run.Name, "dag_run_id": req.Run.ID, "attempt_id": req.AttemptID,
			"step_name": req.StepName, "failure_id": req.FailureID, "result": result,
			"parent_step": req.ParentStep, "sub_dag_run_id": req.SubRunID,
			"include_downstream": req.IncludeDownstream, "bypass_preconditions": req.BypassPreconditions,
		})
	}()
	if err := a.checkNewRunAfter(ctx, dag, dag, req.Run.ID); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A client that disconnects now must not hide whether the run accepted the
	// retry. The socket client has its own timeout.
	result, err = stepRetryResult(a.dagRunMgr.RetryFailedStep(context.WithoutCancel(ctx), req))
	if err != nil {
		return nil, err
	}
	return api.RetryAttempt202Response{}, nil
}

// Results of an attempt retry in the audit log.
const (
	retryResultAccepted    = "accepted"
	retryResultRejected    = "rejected"
	retryResultUnconfirmed = "unconfirmed"
)

func toStepRetryRequest(request api.RetryAttemptRequestObject) (runtime.StepRetryRequest, error) {
	body := request.Body
	if body == nil || body.FailureId == "" || body.StepName == "" ||
		request.AttemptId == "" || request.DagRunId == "" || request.DagRunId == "latest" {
		return runtime.StepRetryRequest{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "A specific run, attempt, step and failure are required",
		}
	}
	req := runtime.StepRetryRequest{
		Run:       ir.NewDAGRunRef(request.Name, request.DagRunId),
		AttemptID: request.AttemptId,
		StepName:  body.StepName,
		FailureID: body.FailureId,
	}
	if child := body.Child; child != nil {
		if child.ParentStep == "" || child.SubDAGRunId == "" {
			return runtime.StepRetryRequest{}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    "A parallel step and a child run are required",
			}
		}
		req.ParentStep = child.ParentStep
		req.SubRunID = child.SubDAGRunId
		req.IncludeDownstream = valueOf(child.IncludeDownstream)
		req.BypassPreconditions = valueOf(child.BypassPreconditions)
	}
	return req, nil
}

// requireRetryableAttempt returns the DAG of the run that req names once the
// caller may retry the run. The process of the run decides whether the attempt
// and the failure are current.
func (a *API) requireRetryableAttempt(ctx context.Context, req runtime.StepRetryRequest) (*ir.DAG, error) {
	attempt, _, err := a.resolveAttemptForDAGRun(ctx, req.Run.Name, req.Run.ID)
	if err != nil {
		return nil, err
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	workspaceName := statusWorkspaceName(status)
	if workspaceName == "" {
		workspaceName = dagWorkspaceName(dag)
	}
	if err := a.requireExecuteForWorkspace(ctx, workspaceName); err != nil {
		return nil, err
	}
	if err := rejectEphemeralRun(status, "retried"); err != nil {
		return nil, err
	}
	if status.RetryDisabled {
		return nil, retryDisabledError(queue.ErrRetryDisabled)
	}
	return dag, nil
}

// stepRetryResult returns the audit result and the API error of a request that
// was sent to the process of the run.
func stepRetryResult(err error) (string, error) {
	switch {
	case err == nil:
		return retryResultAccepted, nil
	case errors.Is(err, os.ErrPermission):
		return retryResultRejected, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    "The run belongs to another account of this host, so nothing was retried.",
		}
	case errors.Is(err, sock.ErrNotSent), errors.Is(err, sock.ErrRejected):
		return retryResultRejected, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    "This failure cannot be retried now, or its retry is already accepted. Refresh the run.",
		}
	default:
		// A lost reply can follow an accepted retry.
		return retryResultUnconfirmed, &Error{
			HTTPStatus: http.StatusBadGateway,
			Code:       api.ErrorCodeBadGateway,
			Message:    "The retry may have been accepted. Refresh the run before trying again.",
		}
	}
}

func (a *API) RetryDAGRun(ctx context.Context, request api.RetryDAGRunRequestObject) (api.RetryDAGRunResponseObject, error) {
	if _, err := a.SubmitRetry(ctx, request); err != nil {
		return nil, err
	}
	return api.RetryDAGRun200Response{}, nil
}

func (a *API) retryDAGRunRequest(ctx context.Context, request api.RetryDAGRunRequestObject, opts retryDAGRunOptions) (retryDAGRunResult, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return retryDAGRunResult{}, err
	}
	if !opts.preview {
		if err := a.requireAdmission(); err != nil {
			return retryDAGRunResult{}, err
		}
	}

	retryDagRunID := request.DagRunId
	stepName := ""
	subDAGRunID := ""
	includeDownstream := false
	bypassPreconditions := false
	if request.Body != nil {
		if request.Body.DagRunId != "" && request.DagRunId != "" && request.Body.DagRunId != request.DagRunId {
			return retryDAGRunResult{}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    "dagRunId in the request body must match the path parameter",
			}
		}
		if request.Body.DagRunId != "" {
			retryDagRunID = request.Body.DagRunId
		}
		stepName = valueOf(request.Body.StepName)
		subDAGRunID = valueOf(request.Body.SubDAGRunId)
		includeDownstream = valueOf(request.Body.IncludeDownstream)
		bypassPreconditions = valueOf(request.Body.BypassPreconditions)
	}
	if subDAGRunID != "" && stepName == "" {
		return retryDAGRunResult{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "subDAGRunId requires stepName",
		}
	}
	if includeDownstream && stepName == "" {
		return retryDAGRunResult{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "includeDownstream requires stepName",
		}
	}
	if bypassPreconditions && stepName == "" {
		return retryDAGRunResult{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "bypassPreconditions requires stepName",
		}
	}
	if opts.preview && stepName == "" {
		return retryDAGRunResult{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "retry preview requires stepName",
		}
	}
	opts.retryRunID = retryDagRunID
	opts.stepName = stepName
	opts.subDAGRunID = subDAGRunID
	opts.includeDownstream = includeDownstream
	opts.bypassPreconditions = bypassPreconditions
	return a.retryDAGRun(ctx, request.Name, request.DagRunId, opts)
}

type retryDAGRunOptions struct {
	retryRunID          string
	stepName            string
	subDAGRunID         string
	includeDownstream   bool
	bypassPreconditions bool
	preview             bool
}

type retryDAGRunResult struct {
	queued  bool
	runID   string
	preview []StepRetryImpact
}

func (a *API) resolveAttemptForDAGRun(
	ctx context.Context,
	dagName, dagRunID string,
) (dagrun.Attempt, string, error) {
	if dagRunID != "latest" {
		attempt, err := a.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dagName, dagRunID))
		if err != nil {
			return nil, "", dagRunLookupError(err, "dag-run ID %s not found for DAG %s", dagRunID, dagName)
		}
		return attempt, dagRunID, nil
	}

	attempt, err := a.dagRunRepository.LatestAttempt(ctx, dagName, persis.DAGRunLatestAttemptOptions{})
	if err != nil {
		return nil, "", dagRunLookupError(err, "no dag-runs found for DAG %s", dagName)
	}
	if attempt == nil {
		return nil, "", &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("no dag-runs found for DAG %s", dagName),
		}
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read latest dag-run status: %w", err)
	}
	if status == nil || status.DAGRunID == "" {
		return nil, "", fmt.Errorf("failed to read latest dag-run status: status data is nil")
	}

	return attempt, status.DAGRunID, nil
}

func (a *API) retryDAGRun(ctx context.Context, dagName, dagRunID string, opts retryDAGRunOptions) (retryDAGRunResult, error) {
	retryDagRunID, stepName, subDAGRunID := opts.retryRunID, opts.stepName, opts.subDAGRunID
	includeDownstream, bypassPreconditions := opts.includeDownstream, opts.bypassPreconditions
	if retryDagRunID == "" {
		retryDagRunID = dagRunID
	}

	attempt, sourceDagRunID, err := a.resolveAttemptForDAGRun(ctx, dagName, dagRunID)
	if err != nil {
		return retryDAGRunResult{}, err
	}
	if retryDagRunID == "" || retryDagRunID == dagRunID {
		retryDagRunID = sourceDagRunID
	}

	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return retryDAGRunResult{}, fmt.Errorf("error reading DAG: %w", err)
	}
	prevStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return retryDAGRunResult{}, fmt.Errorf("error reading status: %w", err)
	}
	if prevStatus == nil {
		return retryDAGRunResult{}, fmt.Errorf("error reading status: status data is nil")
	}
	workspaceName := statusWorkspaceName(prevStatus)
	if workspaceName == "" {
		workspaceName = dagWorkspaceName(dag)
	}
	if err := a.requireExecuteForWorkspace(ctx, workspaceName); err != nil {
		return retryDAGRunResult{}, err
	}
	if err := rejectEphemeralRun(prevStatus, "retried"); err != nil {
		return retryDAGRunResult{}, err
	}
	if prevStatus.Status.IsActive() {
		message := fmt.Sprintf("DAG-run %s is active and cannot be retried", prevStatus.DAGRun())
		if prevStatus.Status == ir.Waiting {
			message = fmt.Sprintf("DAG-run %s is waiting and cannot be retried", prevStatus.DAGRun())
		}
		return retryDAGRunResult{}, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    message,
		}
	}
	if err := queue.CheckRetryable(prevStatus); err != nil {
		return retryDAGRunResult{}, retryDisabledError(err)
	}
	retryPath, steps, err := a.resolveStepRetry(ctx, ir.NewDAGRunRef(dagName, sourceDagRunID), dag, prevStatus, stepName, subDAGRunID, opts.preview)
	if err != nil {
		return retryDAGRunResult{}, err
	}
	auditStepName := stepName
	retryValidationStatus := prevStatus
	if len(steps) > 0 {
		target := steps[len(steps)-1]
		retryValidationStatus = target.status
		auditStepName = target.node.Step.Name
		stepName = steps[0].node.Step.Name
	}
	if opts.preview {
		err = a.checkNewRunPreview(ctx, dag, sourceDagRunID)
	} else {
		err = a.checkNewRunAfter(ctx, dag, dag, sourceDagRunID)
	}
	if err != nil {
		return retryDAGRunResult{}, err
	}

	if err := humantask.ValidateRetry(retryValidationStatus, auditStepName); err != nil {
		return retryDAGRunResult{}, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error(),
		}
	}
	profileName, err := a.inheritedRunProfileName(ctx, prevStatus.ProfileName)
	if err != nil {
		return retryDAGRunResult{}, err
	}

	// For DAGs using a global queue, enqueue the retry so it respects queue capacity.
	// Step retry is not supported via queue (queue processor does not pass step name).
	if stepName == "" && a.config.FindQueueConfig(dag.ProcGroup()) != nil {
		if err := a.checkLibraryRetry(ctx, dagName, true, false); err != nil {
			return retryDAGRunResult{}, err
		}
		if err := a.enqueueRetry(ctx, prevStatus, dag); err != nil {
			return retryDAGRunResult{}, err
		}
		a.logRetryAudit(ctx, dagName, sourceDagRunID, auditStepName, includeDownstream, false, false)
		return retryDAGRunResult{queued: true, runID: retryDagRunID}, nil
	}

	// A run bound to a worker node is retried on that worker.
	worker, err := a.boundWorker(ctx, dag, prevStatus.TargetNodes, prevStatus.BoundWorker, false)
	if err != nil {
		return retryDAGRunResult{}, err
	}
	// Check if this DAG should be dispatched to the coordinator for distributed execution
	distributed := worker != "" || dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode)
	if distributed {
		if err := a.checkLibraryRetry(ctx, dagName, false, true); err != nil {
			return retryDAGRunResult{}, err
		}
		if dag.Type == ir.TypeBuild {
			return retryDAGRunResult{}, buildRequiresLocalAPIError()
		}
	}

	if opts.preview {
		impacts, err := a.previewStepRetry(ctx, steps, retryPath, includeDownstream, distributed)
		return retryDAGRunResult{preview: impacts}, err
	}

	if distributed {
		dag, err = a.refreshBaseSMTP(ctx, dag, prevStatus)
		if err != nil {
			return retryDAGRunResult{}, err
		}
		// Create and dispatch retry task to coordinator
		opts := []executor.TaskOption{
			executor.WithWorkerSelector(dag.WorkerSelector),
			executor.WithPreviousStatus(prevStatus),
			executor.WithBaseConfig(executor.ResolveBaseConfig(dag.BaseConfigData, a.config.Paths.BaseConfig), dag.BaseConfigWorkspace),
			executor.WithSkills(ir.SkillEntries(dag)),
		}
		// A retry that resumes agent sessions goes to the worker that holds them.
		owner := ir.RetryAgentOwnerWorkerID(prevStatus, stepName, includeDownstream)
		if len(retryPath.Hops) > 0 {
			owner = ir.RetryPathAgentOwnerWorkerID(prevStatus, stepName, retryValidationStatus, retryPath.Step, includeDownstream)
		}
		if worker != "" {
			opts = append(opts, executor.WithTargetWorkerID(worker), executor.WithBoundNode(worker, ""))
		} else if owner != "" {
			opts = append(opts, executor.WithTargetWorkerID(owner))
		}
		if dag.SourceFile != "" {
			opts = append(opts, executor.WithSourceFile(dag.SourceFile, dag.IdentityFile))
		}
		if stepName != "" {
			opts = append(opts, executor.WithStep(stepName))
		}
		if includeDownstream {
			opts = append(opts, executor.WithIncludeDownstream(true))
		}
		if bypassPreconditions {
			opts = append(opts, executor.WithBypassPreconditions(true))
		}
		if len(retryPath.Hops) > 0 {
			opts = append(opts, executor.WithRetryPath(retryPath))
		}
		if profileName != "" {
			opts = append(opts, executor.WithProfileName(profileName))
		}
		if triggerActor := triggerActorFromContext(ctx); triggerActor != "" {
			opts = append(opts, executor.WithTriggerActor(triggerActor))
		}
		if retryValidationStatus.ParallelItem != "" {
			opts = append(opts, executor.WithParallelItem(retryValidationStatus.ParallelItem))
		}
		task := executor.CreateTask(
			dag.Name,
			string(dag.YamlData),
			dispatch.DispatchOperationRetry,
			retryDagRunID,
			opts...,
		)

		if err := a.coordinatorCli.Dispatch(ctx, dispatch.DispatchRequest{Task: task}); err != nil {
			if worker != "" {
				err = workerDispatchError(err)
			}
			return retryDAGRunResult{}, fmt.Errorf("error dispatching retry to coordinator: %w", err)
		}

		a.logRetryAudit(ctx, dagName, sourceDagRunID, auditStepName, includeDownstream, bypassPreconditions, true)
		return retryDAGRunResult{runID: retryDagRunID}, nil
	}

	// Local retry path: launch the retry subprocess asynchronously so the API
	// returns immediately instead of blocking until the DAG run completes.
	retryStatus := *prevStatus
	retryStatus.ParallelItem = retryValidationStatus.ParallelItem
	prepared, err := a.prepareRetryDAGForSubprocess(ctx, dag, &retryStatus)
	if err != nil {
		return retryDAGRunResult{}, fmt.Errorf("error preparing DAG retry env: %w", err)
	}

	spec := a.subCmdBuilder.Retry(prepared, launcher.RetryOptions{
		DAGRunID:            retryDagRunID,
		Step:                stepName,
		IncludeDownstream:   includeDownstream,
		BypassPreconditions: bypassPreconditions,
		RetryPath:           retryPath,
		TriggerActor:        triggerActorFromContext(ctx),
	})
	if err := a.libraryRetryTarget(ctx, &spec, prepared); err != nil {
		return retryDAGRunResult{}, err
	}
	spec.Env = append(spec.Env, a.managedOpenCodeEnv(ctx, prepared)...)
	if err := launcher.Start(ctx, spec); err != nil {
		return retryDAGRunResult{}, fmt.Errorf("error retrying DAG: %w", err)
	}

	// Wait briefly for the retry process to start, matching the pattern used
	// by the start endpoint to confirm the subprocess launched successfully.
	a.waitForRetryStarted(ctx, dag, retryDagRunID)

	a.logRetryAudit(ctx, dagName, sourceDagRunID, auditStepName, includeDownstream, bypassPreconditions, false)
	return retryDAGRunResult{runID: retryDagRunID}, nil
}

func retryDisabledError(err error) *Error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
}

func retryPathRequestError(err error) error {
	switch {
	case errors.Is(err, dagrun.ErrInvalidRetryPath), errors.Is(err, dagrun.ErrRepeatingStepTarget):
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	case errors.Is(err, dagrun.ErrRetryStepNotFound), errors.Is(err, dagrun.ErrDAGRunIDNotFound):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: err.Error()}
	default:
		return fmt.Errorf("resolve retry target: %w", err)
	}
}

// enqueueRetry queues the validated attempt only if its status still matches.
// Retries respect global queue capacity because the queue processor picks them up
// when capacity is available.
func (a *API) enqueueRetry(ctx context.Context, status *ir.DAGRunStatus, dag *ir.DAG) error {
	eventCtx := a.withEventContext(ctx)
	opts := queue.EnqueueRetryOptions{Processes: a.procRepository}
	if actor := triggerActorFromContext(ctx); actor != "" {
		opts.TriggerActor = &actor
	}
	if _, err := queue.EnqueueRetry(eventCtx, a.dagRunRepository, a.queueStore, dag, status, opts); err != nil {
		if errors.Is(err, queue.ErrRetryDisabled) {
			return retryDisabledError(err)
		}
		if errors.Is(err, queue.ErrRetryStaleLatest) {
			return &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    "dag-run state changed before retry could be queued",
			}
		}
		return err
	}
	return nil
}

func (a *API) logRetryAudit(ctx context.Context, dagName, dagRunID, stepName string, includeDownstream, bypassPreconditions, distributed bool) {
	detailsMap := map[string]any{
		"dag_name":    dagName,
		"dag_run_id":  dagRunID,
		"distributed": distributed,
	}
	if stepName != "" {
		detailsMap["step_name"] = stepName
	}
	if includeDownstream {
		detailsMap["include_downstream"] = true
	}
	if bypassPreconditions {
		detailsMap["bypass_preconditions"] = true
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_retry", detailsMap)
}

// waitForRetryStarted polls briefly to confirm the retry subprocess has started.
// This is best-effort: if the timeout elapses we still return 200 since the
// subprocess was spawned successfully by launcher.Start.
func (a *API) waitForRetryStarted(ctx context.Context, dag *ir.DAG, dagRunID string) {
	const (
		timeout      = 3 * time.Second
		pollInterval = 100 * time.Millisecond
	)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
			status, _ := a.dagRunMgr.GetCurrentStatus(ctx, dag, dagRunID)
			if status != nil && (status.Status == ir.Running || status.Status == ir.Queued) {
				return
			}
			time.Sleep(pollInterval)
		}
	}
}

func failedAutoRetryCancelError(status *ir.DAGRunStatus) *Error {
	switch dagrun.FailedAutoRetryCancelEligibilityOf(status) {
	case dagrun.FailedAutoRetryCancelEligible:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "failed DAG run cannot be canceled",
		}
	case dagrun.FailedAutoRetryCancelMissingStatus:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "failed DAG run cannot be canceled: missing status",
		}
	case dagrun.FailedAutoRetryCancelNotRoot:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "only root DAG runs with pending auto-retries can be canceled after failure",
		}
	case dagrun.FailedAutoRetryCancelNotPending:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "failed DAG run is not pending auto-retry and cannot be canceled",
		}
	default:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "failed DAG run cannot be canceled",
		}
	}
}

func failedAutoRetryCancelStateChangedError(updatedStatus *ir.DAGRunStatus) *Error {
	currentStatus := "unknown"
	if updatedStatus != nil {
		currentStatus = updatedStatus.Status.String()
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message: fmt.Sprintf(
			"dag-run state changed before cancel could be applied; current status is %s. Refresh and try again.",
			currentStatus,
		),
	}
}

func waitingStopError(err error) error {
	switch {
	case errors.Is(err, dagrun.ErrWaitingAbortNotRoot):
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	case errors.Is(err, dagrun.ErrWaitingAbortStateChanged):
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error() + ". Refresh and try again.",
		}
	default:
		return fmt.Errorf("error stopping waiting DAG-run: %w", err)
	}
}

func (a *API) TerminateDAGRun(ctx context.Context, request api.TerminateDAGRunRequestObject) (api.TerminateDAGRunResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
		}
	}

	// Get saved status to check if it's a distributed DAG
	savedStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG status not found for %s", request.Name),
		}
	}
	if err := a.requireDAGRunStatusExecute(ctx, savedStatus); err != nil {
		return nil, err
	}

	terminateMode := "running_stop"
	switch savedStatus.Status {
	case ir.Failed:
		if !dagrun.CanCancelFailedAutoRetryPendingRun(savedStatus) {
			return nil, failedAutoRetryCancelError(savedStatus)
		}
		if err := a.dagRunRepository.CancelFailedAutoRetryPendingRun(ctx, savedStatus); err != nil {
			if stateChangedErr, ok := errors.AsType[*dagrun.FailedAutoRetryCancelStateChangedError](err); ok {
				return nil, failedAutoRetryCancelStateChangedError(stateChangedErr.CurrentStatus)
			}
			return nil, err
		}
		terminateMode = "failed_auto_retry_cancel"
	case ir.Waiting:
		// A waiting run holds no process or worker, so it ends in the run
		// store whether it ran locally or on a worker.
		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return nil, fmt.Errorf("error reading DAG: %w", err)
		}
		if err := a.dagRunMgr.Stop(a.withEventContext(ctx), dag, request.DagRunId); err != nil {
			return nil, waitingStopError(err)
		}
		terminateMode = "waiting_stop"
	case ir.NotStarted, ir.Queued, ir.Running, ir.Succeeded, ir.PartiallySucceeded, ir.Aborted, ir.Rejected:
		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return nil, fmt.Errorf("error reading DAG: %w", err)
		}

		if dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
			// For distributed DAGs, use saved status for running check. A
			// queued run that no worker took, as one held for a worker, ends
			// at the coordinator too, which drops its hold.
			if savedStatus.Status != ir.Running && !queuedForWorker(savedStatus) {
				return nil, &Error{
					HTTPStatus: http.StatusBadRequest,
					Code:       api.ErrorCodeNotRunning,
					Message:    "DAG is not running",
				}
			}
			// Send cancel request via coordinator
			if a.coordinatorCli == nil {
				return nil, &Error{
					HTTPStatus: http.StatusServiceUnavailable,
					Code:       api.ErrorCodeInternalError,
					Message:    "coordinator not configured for distributed DAG cancellation",
				}
			}
			if err := a.coordinatorCli.RequestCancel(ctx, request.Name, request.DagRunId, nil); err != nil {
				return nil, fmt.Errorf("error requesting cancel: %w", err)
			}
		} else {
			// For local DAGs, use existing logic with GetCurrentStatus and socket
			dagStatus, err := a.dagRunMgr.GetCurrentStatus(ctx, dag, request.DagRunId)
			if err != nil {
				return nil, &Error{
					HTTPStatus: http.StatusNotFound,
					Code:       api.ErrorCodeNotFound,
					Message:    fmt.Sprintf("DAG %s not found", request.Name),
				}
			}

			if dagStatus.Status != ir.Running {
				return nil, &Error{
					HTTPStatus: http.StatusBadRequest,
					Code:       api.ErrorCodeNotRunning,
					Message:    "DAG is not running",
				}
			}

			if err := a.dagRunMgr.Stop(ctx, dag, dagStatus.DAGRunID); err != nil {
				return nil, fmt.Errorf("error stopping DAG: %w", err)
			}
		}
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_terminate", map[string]any{
		"dag_name":       request.Name,
		"dag_run_id":     request.DagRunId,
		"terminate_mode": terminateMode,
	})

	return api.TerminateDAGRun200Response{}, nil
}

// queuedForWorker reports whether status is of a queued run that no worker
// has taken.
func queuedForWorker(status *ir.DAGRunStatus) bool {
	return status.Status == ir.Queued && status.WorkerID == ""
}

// workerHoldReleaseTimeout bounds the coordinator call that a dequeue makes
// while it holds the queue's lock, which another process takes over once it
// is held for long.
const workerHoldReleaseTimeout = 3 * time.Second

// releaseWorkerHold returns what a dequeue runs once it has aborted dagRun:
// for a run of a distributed DAG, it asks the coordinator to cancel the run,
// which drops the coordinator's hold on a run that waits for a worker. It
// never fails the dequeue, only logs: no worker starts the dequeued run
// anyway, and the hold ends when its wait does.
func (a *API) releaseWorkerHold(dagRun ir.DAGRunRef) func(context.Context) error {
	return func(ctx context.Context) error {
		if a.coordinatorCli == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, workerHoldReleaseTimeout)
		defer cancel()
		err := func() error {
			attempt, err := a.dagRunRepository.FindAttempt(ctx, dagRun)
			if err != nil {
				return err
			}
			dag, err := attempt.ReadDAG(ctx)
			if err != nil || !dispatch.ShouldDispatchToCoordinator(dag, true, a.defaultExecMode) {
				return err
			}
			return a.coordinatorCli.RequestCancel(ctx, dagRun.Name, dagRun.ID, nil)
		}()
		if err != nil {
			logger.Warn(ctx, "Failed to release the worker hold of a dequeued run",
				tag.DAG(dagRun.Name), tag.RunID(dagRun.ID), tag.Error(err))
		}
		return nil
	}
}

func (a *API) DequeueDAGRun(ctx context.Context, request api.DequeueDAGRunRequestObject) (api.DequeueDAGRunResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	dagRun := ir.NewDAGRunRef(request.Name, request.DagRunId)
	workspaceName, err := a.workspaceNameForDAGRun(ctx, dagRun)
	if err != nil {
		return nil, mapAbortQueuedDAGRunAPIError(request.Name, request.DagRunId, err)
	}
	if err := a.requireExecuteForWorkspace(ctx, workspaceName); err != nil {
		return nil, err
	}
	queueName, err := a.queueNameForDAGRun(ctx, dagRun)
	if err != nil {
		return nil, mapAbortQueuedDAGRunAPIError(request.Name, request.DagRunId, err)
	}

	err = a.procRepository.WithLock(ctx, queueName, func() error {
		if err := a.abortQueuedRun(ctx, dagRun, a.releaseWorkerHold(dagRun)); err != nil {
			return mapAbortQueuedDAGRunAPIError(request.Name, request.DagRunId, err)
		}
		if _, err := a.queueStore.DequeueByDAGRunID(ctx, queueName, dagRun); err != nil && !errors.Is(err, queue.ErrQueueItemNotFound) {
			return fmt.Errorf("error dequeueing dag-run: %w", err)
		}
		return nil
	})
	if err != nil {
		if persis.IsProcLockError(err) {
			return nil, fmt.Errorf("failed to lock process group %s: %w", queueName, err)
		}
		return nil, err
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_dequeue", map[string]any{
		"dag_name":   request.Name,
		"dag_run_id": request.DagRunId,
	})

	return api.DequeueDAGRun200Response{}, nil
}

func (a *API) RescheduleDAGRun(ctx context.Context, request api.RescheduleDAGRunRequestObject) (api.RescheduleDAGRunResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}

	var opts rescheduleDAGRunOptions
	if body := request.Body; body != nil {
		if body.DagName != nil {
			opts.nameOverride = *body.DagName
		}
		if body.DagRunId != nil {
			opts.newDagRunID = *body.DagRunId
		}
		if body.UseCurrentDagFile != nil {
			opts.useCurrentDAGFile = *body.UseCurrentDagFile
		}
		opts.scheduleTime = body.ScheduleTime
		opts.dryRun = valueOf(body.DryRun)
	}

	result, err := a.rescheduleDAGRun(ctx, request.Name, request.DagRunId, opts)
	if err != nil {
		return nil, err
	}

	return api.RescheduleDAGRun200JSONResponse{
		DagRunId:     result.newDagRunID,
		Queued:       result.queued,
		ScheduleTime: result.scheduleTime,
	}, nil
}

type rescheduleDAGRunOptions struct {
	nameOverride      string
	newDagRunID       string
	useCurrentDAGFile bool
	// scheduleTime names the slot of the new run; nil keeps the historic
	// run's slot.
	scheduleTime *api.ScheduleSlotValue
	// dryRun checks the request and creates no run.
	dryRun bool
}

type rescheduleDAGRunResult struct {
	newDagRunID  string
	queued       bool
	scheduleTime *time.Time
}

func (a *API) rescheduleDAGRun(ctx context.Context, dagName, dagRunID string, opts rescheduleDAGRunOptions) (rescheduleDAGRunResult, error) {
	if !a.config.Queues.Enabled {
		return rescheduleDAGRunResult{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "reschedule requires queues to be enabled",
		}
	}

	attempt, sourceDagRunID, err := a.resolveAttemptForDAGRun(ctx, dagName, dagRunID)
	if err != nil {
		return rescheduleDAGRunResult{}, err
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return rescheduleDAGRunResult{}, fmt.Errorf("failed to read status: %w", err)
	}
	if status == nil {
		return rescheduleDAGRunResult{}, fmt.Errorf("failed to read status: status data is nil")
	}
	if err := rejectEphemeralRun(status, "rescheduled"); err != nil {
		return rescheduleDAGRunResult{}, err
	}
	if err := a.requireDAGRunStatusExecute(ctx, status); err != nil {
		return rescheduleDAGRunResult{}, err
	}
	profileName, err := a.inheritedRunProfileName(ctx, status.ProfileName)
	if err != nil {
		return rescheduleDAGRunResult{}, err
	}

	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return rescheduleDAGRunResult{}, fmt.Errorf("failed to read DAG snapshot: %w", err)
	}
	if dag == nil {
		return rescheduleDAGRunResult{}, fmt.Errorf("failed to read DAG snapshot: DAG data is nil")
	}
	snapshot := dag
	storedSourceFile, storedEntryFile := dag.SourceFile, dag.IdentityFile

	snapshotDAG, preservedSnapshotParams, err := a.restoreDAGRunSnapshot(ctx, dag, status)
	if err != nil {
		return rescheduleDAGRunResult{}, fmt.Errorf("failed to restore DAG snapshot: %w", err)
	}

	nameOverride := strings.TrimSpace(opts.nameOverride)
	if nameOverride != "" {
		if err := ir.ValidateDAGName(nameOverride); err != nil {
			return rescheduleDAGRunResult{}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
	}
	// A new run keeps the DAG name of its run unless told otherwise. The current
	// file gives its own name, which is not the name of a run started with --name.
	runName := nameOverride
	if runName == "" {
		runName = snapshotDAG.Name
	}
	currentFileParams := preservedSnapshotParams
	if currentFileParams == "" {
		currentFileParams = status.Params
	}

	newDagRunID := strings.TrimSpace(opts.newDagRunID)
	if err := validateDAGRunID(newDagRunID); err != nil {
		return rescheduleDAGRunResult{}, err
	}
	if newDagRunID == "" {
		id, genErr := ir.NewDAGRunID()
		if genErr != nil {
			return rescheduleDAGRunResult{}, fmt.Errorf("error generating dag-run ID: %w", genErr)
		}
		newDagRunID = id
	}

	var cleanup func()
	cleanup = func() {}
	defer func() {
		cleanup()
	}()

	// The snapshot's YAML predates any per-run selector, so a reschedule from
	// the snapshot carries the selector the run was routed with.
	var rescheduleSelector map[string]string
	if opts.useCurrentDAGFile {
		dag, err = a.loadCurrentRescheduleDAG(ctx, storedSourceFile, storedEntryFile, runName)
		if err != nil {
			return rescheduleDAGRunResult{}, err
		}
	} else {
		rescheduleSelector = snapshotDAG.WorkerSelector
		if len(snapshotDAG.YamlData) == 0 {
			return rescheduleDAGRunResult{}, fmt.Errorf("failed to enqueue dag-run: DAG snapshot YAML is missing")
		}
		snapshotLoadOpts := []spec.LoadOption{
			spec.WithDAGsDir(a.config.Paths.DAGsDir),
		}
		if len(snapshotDAG.BaseConfigData) > 0 {
			snapshotLoadOpts = append(snapshotLoadOpts, spec.WithBaseConfigContent(snapshotDAG.BaseConfigData))
		} else {
			snapshotLoadOpts = append(snapshotLoadOpts,
				spec.WithBaseConfig(a.config.Paths.BaseConfig),
				spec.WithBaseConfigFallback(a.baseConfigFallback...),
				spec.WithWorkspaceBaseConfigDir(a.config.WorkspaceBaseConfigDir()),
			)
		}

		dag, cleanup, err = a.loadInlineDAG(ctx, string(snapshotDAG.YamlData), &runName, newDagRunID, snapshotLoadOpts...)
		if err != nil {
			return rescheduleDAGRunResult{}, fmt.Errorf("failed to prepare reschedule snapshot: %w", err)
		}
		dag.SourceFile = snapshotDAG.SourceFile
		dag.IdentityWorkspace = snapshotDAG.IdentityWorkspace
		dag.IdentityFile = snapshotDAG.IdentityFile
		dag.WorkingDir = snapshotDAG.WorkingDir
	}
	// The new run keeps the node list of its run, checked again, since the
	// nodes or the current file may have changed since.
	targetNodes, err := a.checkTargetNodes(ctx, dag, status.TargetNodes)
	if err != nil {
		return rescheduleDAGRunResult{}, err
	}

	if err := a.ensureDAGRunIDUnique(ctx, dag, newDagRunID); err != nil {
		return rescheduleDAGRunResult{}, err
	}
	if err := a.checkNewRunAfter(ctx, dag, snapshot, newDagRunID); err != nil {
		return rescheduleDAGRunResult{}, err
	}

	slot, err := a.rescheduleSlot(dag, profileName, status, opts.scheduleTime)
	if err != nil {
		return rescheduleDAGRunResult{}, err
	}
	scheduleTime, _ := slot.slotResponse()
	if opts.dryRun {
		return rescheduleDAGRunResult{newDagRunID: newDagRunID, scheduleTime: scheduleTime}, nil
	}

	logger.Info(ctx, "Rescheduling dag-run",
		tag.DAG(dag.Name),
		slog.String("from-dag-run-id", sourceDagRunID),
		tag.RunID(newDagRunID))

	paramsToUse := preservedSnapshotParams
	if opts.useCurrentDAGFile {
		paramsToUse = currentFileParams
	}
	var enqueueErr error
	if opts.useCurrentDAGFile {
		enqueueErr = a.enqueueDAGRun(ctx, dag, enqueueRequest{
			params:       paramsToUse,
			dagRunID:     newDagRunID,
			nameOverride: runName,
			triggerType:  ir.TriggerTypeManual,
			profileName:  profileName,
			noReuse:      status.NoReuse,
			definitionID: status.DAGDefinitionID(),
			targetNodes:  targetNodes,
			scheduleTime: slot.scheduleTimeOrEmpty(),
		})
	} else {
		enqueueErr = a.enqueuePreparedDAGRun(ctx, dag, paramsToUse, newDagRunID, ir.TriggerTypeManual, profileName, status.NoReuse, rescheduleSelector, targetNodes, slot)
	}
	if enqueueErr != nil {
		return rescheduleDAGRunResult{}, fmt.Errorf("failed to enqueue dag-run: %w", enqueueErr)
	}

	queued := true

	detailsMap := map[string]any{
		"dag_name":        dagName,
		"from_dag_run_id": sourceDagRunID,
		"new_dag_run_id":  newDagRunID,
		"queued":          queued,
	}
	if nameOverride != "" {
		detailsMap["name_override"] = nameOverride
	}
	if len(targetNodes) > 0 {
		detailsMap["target_nodes"] = targetNodes
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_reschedule", detailsMap)

	return rescheduleDAGRunResult{
		newDagRunID:  newDagRunID,
		queued:       queued,
		scheduleTime: scheduleTime,
	}, nil
}

func (a *API) enqueuePreparedDAGRun(
	ctx context.Context,
	dag *ir.DAG,
	params string,
	dagRunID string,
	triggerType ir.TriggerType,
	profileName string,
	noReuse bool,
	workerSelector map[string]string,
	targetNodes []string,
	slot *requestedSlot,
) error {
	return a.enqueuePreparedDAGRunIn(ctx, a.defaultRunQueue(), dag, params, dagRunID, triggerType,
		profileName, noReuse, workerSelector, targetNodes, slot)
}

// runQueue is where a run is queued: the stores and directories of the
// namespace it runs in.
type runQueue struct {
	runs        *persis.DAGRunRepository
	queue       queue.QueueStore
	logDir      string
	artifactDir string
	baseConfig  string
	dagsDir     string
}

func (a *API) defaultRunQueue() runQueue {
	logDir, artifactDir := a.runDirs()
	return runQueue{
		runs:        a.dagRunRepository,
		queue:       a.queueStore,
		logDir:      logDir,
		artifactDir: artifactDir,
		baseConfig:  a.config.Paths.BaseConfig,
		dagsDir:     a.config.Paths.DAGsDir,
	}
}

// enqueuePreparedDAGRunIn is enqueuePreparedDAGRun for the namespace whose
// queue is target.
func (a *API) enqueuePreparedDAGRunIn(
	ctx context.Context,
	target runQueue,
	dag *ir.DAG,
	params string,
	dagRunID string,
	triggerType ir.TriggerType,
	profileName string,
	noReuse bool,
	workerSelector map[string]string,
	targetNodes []string,
	slot *requestedSlot,
	adjust ...func(*intake.QueueRequest),
) error {
	resolvedDAG, err := spec.ResolveRuntimeParams(ctx, dag, params, spec.ResolveRuntimeParamsOptions{
		BaseConfig: target.baseConfig,
		DAGsDir:    target.dagsDir,
	})
	if err != nil {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	resolvedDAG.WorkingDir = dag.WorkingDir
	// Resolution rebuilds the DAG from its YAML, so a per-run selector is
	// applied again here.
	if err := reapplyWorkerSelector(resolvedDAG, workerSelector); err != nil {
		return err
	}
	dag = resolvedDAG

	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return err
	}
	if err := spec.ValidateStartParams(dag.DefaultParams, spec.StartParamInput{
		RawParams: params,
	}); err != nil {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}

	// The queued run keeps the worker node it is bound to.
	worker, err := a.boundWorker(ctx, dag, targetNodes, "", true)
	if err != nil {
		return err
	}
	queuedDAG := dag.Clone()
	queuedDAG.Location = ""

	req := intake.QueueRequest{
		DAGRunRepository:        target.runs,
		QueueStore:              target.queue,
		DAG:                     queuedDAG,
		DAGRunID:                dagRunID,
		LogBaseDir:              target.logDir,
		ArtifactBaseDir:         target.artifactDir,
		TriggerType:             triggerType,
		TriggerActor:            triggerActorFromContext(ctx),
		ProceedOnStatusCloseErr: true,
		ProfileName:             profileName,
		NoReuse:                 noReuse,
		TargetNodes:             targetNodes,
		BoundWorker:             worker,
		ScheduleTime:            slot.scheduleTimeOrEmpty(),
		ScheduleWindow:          slot.windowOrZero(),
	}
	for _, f := range adjust {
		f(&req)
	}
	queued, err := intake.EnqueueRun(ctx, req)
	if err != nil {
		return err
	}
	if queued.StatusCloseErr != nil {
		logger.Warn(ctx, "Failed to close queued dag-run status before enqueue",
			tag.Error(queued.StatusCloseErr))
	}

	return nil
}

// GetSubDAGRuns returns timing and status information for all sub DAG runs.
// When parentSubDAGRunId is provided, it returns sub-runs of that specific sub DAG run
// (for multi-level nested DAGs).
func (a *API) GetSubDAGRuns(ctx context.Context, request api.GetSubDAGRunsRequestObject) (api.GetSubDAGRunsResponseObject, error) {
	rootRef := ir.NewDAGRunRef(request.Name, request.DagRunId)
	parentSubDAGRunId := request.Params.ParentSubDAGRunId

	var dagStatus *ir.DAGRunStatus
	var err error
	detailParentRef := rootRef

	if parentSubDAGRunId != nil && *parentSubDAGRunId != "" {
		dagStatus, err = a.getReferencedDAGRunStatus(ctx, rootRef, *parentSubDAGRunId, "")
		if err != nil {
			if !isDAGRunLookupNotFound(err) {
				return nil, err
			}
			return &api.GetSubDAGRuns404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("sub dag-run ID %s not found for root DAG %s/%s", *parentSubDAGRunId, request.Name, request.DagRunId),
			}, nil
		}
		if dagStatus.Parent.Zero() && !dagStatus.Root.Zero() && dagStatus.Root == dagStatus.DAGRun() {
			detailParentRef = dagStatus.Root
		}
	} else {
		dagStatus, err = a.dagRunMgr.GetSavedStatus(ctx, rootRef)
		if err != nil {
			if !isDAGRunLookupNotFound(err) {
				return nil, err
			}
			return &api.GetSubDAGRuns404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
			}, nil
		}
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}

	subRuns := make([]api.SubDAGRunDetail, 0)
	for _, node := range dagStatus.Nodes {
		if len(node.SubRuns) == 0 && len(node.SubRunsRepeated) == 0 {
			continue
		}

		for _, subRun := range node.SubRuns {
			if detail, err := a.getSubDAGRunDetail(ctx, detailParentRef, subRun.DAGRunID, subRun.Params, subRun.DAGName); err == nil {
				subRuns = append(subRuns, detail)
			}
		}

		for _, subRun := range node.SubRunsRepeated {
			if detail, err := a.getSubDAGRunDetail(ctx, detailParentRef, subRun.DAGRunID, subRun.Params, subRun.DAGName); err == nil {
				subRuns = append(subRuns, detail)
			}
		}
	}

	return &api.GetSubDAGRuns200JSONResponse{
		SubRuns: subRuns,
	}, nil
}

// getSubDAGRunDetail fetches timing and status info for a single sub DAG run
func (a *API) getSubDAGRunDetail(ctx context.Context, parentRef ir.DAGRunRef, subRunID string, params string, dagName string) (api.SubDAGRunDetail, error) {
	status, err := a.getReferencedDAGRunStatus(ctx, parentRef, subRunID, dagName)
	if err != nil {
		return api.SubDAGRunDetail{}, err
	}

	detail := api.SubDAGRunDetail{
		DagRunId:    subRunID,
		Status:      api.Status(status.Status),
		StatusLabel: api.StatusLabel(status.Status.String()),
		StartedAt:   status.StartedAt,
		FinishedAt:  &status.FinishedAt,
	}

	if params != "" {
		detail.Params = &params
	}

	if dagName != "" {
		detail.DagName = &dagName
	}

	return detail, nil
}

func (a *API) getReferencedDAGRunStatus(ctx context.Context, parentRef ir.DAGRunRef, subRunID string, dagName string) (*ir.DAGRunStatus, error) {
	_, status, err := a.getReferencedDAGRunStatusWithRef(ctx, parentRef, subRunID, dagName)
	return status, err
}

func (a *API) getReferencedDAGRunStatusWithRef(ctx context.Context, parentRef ir.DAGRunRef, subRunID string, dagName string) (ir.DAGRunRef, *ir.DAGRunStatus, error) {
	status, err := a.dagRunMgr.FindSubDAGRunStatus(ctx, parentRef, subRunID)
	if err == nil {
		return parentRef, status, nil
	}
	subErr := err

	if strings.TrimSpace(dagName) == "" {
		resolved, err := a.findReferencedDAGName(ctx, parentRef, subRunID)
		if err != nil && isDAGRunLookupNotFound(subErr) {
			return ir.DAGRunRef{}, nil, err
		}
		dagName = resolved
	}
	if strings.TrimSpace(dagName) == "" {
		return ir.DAGRunRef{}, nil, subErr
	}

	ref := ir.NewDAGRunRef(dagName, subRunID)
	status, err = a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return ir.DAGRunRef{}, nil, err
		}
		return ir.DAGRunRef{}, nil, subErr
	}
	return ref, status, nil
}

func (a *API) getReferencedAttempt(ctx context.Context, parentRef ir.DAGRunRef, subRunID string, dagName string) (dagrun.Attempt, error) {
	attempt, _, err := a.getReferencedAttemptWithRoot(ctx, parentRef, subRunID, dagName)
	return attempt, err
}

func (a *API) getReferencedAttemptWithRoot(ctx context.Context, parentRef ir.DAGRunRef, subRunID string, dagName string) (dagrun.Attempt, ir.DAGRunRef, error) {
	attempt, err := a.dagRunRepository.FindSubAttempt(ctx, parentRef, subRunID)
	if err == nil {
		return attempt, parentRef, nil
	}
	subErr := err

	if strings.TrimSpace(dagName) == "" {
		resolved, err := a.findReferencedDAGName(ctx, parentRef, subRunID)
		if err != nil && isDAGRunLookupNotFound(subErr) {
			return nil, ir.DAGRunRef{}, err
		}
		dagName = resolved
	}
	if strings.TrimSpace(dagName) == "" {
		return nil, ir.DAGRunRef{}, subErr
	}

	ref := ir.NewDAGRunRef(dagName, subRunID)
	attempt, err = a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, ir.DAGRunRef{}, err
		}
		return nil, ir.DAGRunRef{}, subErr
	}
	return attempt, ref, nil
}

// findReferencedDAGName returns the DAG name that the parent run records for a
// child run, or "" when it records none. It fails when the parent run exists
// but cannot be read.
func (a *API) findReferencedDAGName(ctx context.Context, parentRef ir.DAGRunRef, subRunID string) (string, error) {
	status, err := a.dagRunMgr.GetSavedStatus(ctx, parentRef)
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return "", nil
		}
		return "", err
	}
	if status == nil {
		return "", nil
	}
	for _, node := range status.Nodes {
		if node == nil {
			continue
		}
		if dagName, ok := findDAGNameInSubRuns(node.SubRuns, subRunID); ok {
			return dagName, nil
		}
		if dagName, ok := findDAGNameInSubRuns(node.SubRunsRepeated, subRunID); ok {
			return dagName, nil
		}
	}
	return "", nil
}

func findDAGNameInSubRuns(subRuns []ir.SubDAGRun, subRunID string) (string, bool) {
	for _, subRun := range subRuns {
		if subRun.DAGRunID == subRunID && strings.TrimSpace(subRun.DAGName) != "" {
			return subRun.DAGName, true
		}
	}
	return "", false
}

func (a *API) waitForManualStepMutationReady(
	ctx context.Context,
	attempt dagrun.Attempt,
	status *ir.DAGRunStatus,
) (*ir.DAGRunStatus, error) {
	return queue.Settle(ctx, a.procRepository, attempt, status, manualStepSettleTimeout, manualStepSettlePollInterval)
}

func applyApproval(ctx context.Context, node *ir.Node, body *api.ApproveStepRequest) {
	var inputs map[string]string
	if body != nil && body.Inputs != nil {
		inputs = *body.Inputs
	}
	by, byID := manualActionSubject(ctx)
	dagrun.ApproveStep(node, inputs, by, byID)
}

func applyRejection(ctx context.Context, node *ir.Node, status *ir.DAGRunStatus, reason *string) {
	by, byID := manualActionSubject(ctx)
	dagrun.RejectStep(status, node, reason, by, byID)
}

// resumeWaitingDAGRun accepts a manual resume only while its attempt and status
// still match the accepted action. A run that no worker can take is queued, and
// takes no slot until one can.
func (a *API) resumeWaitingDAGRun(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus) error {
	ctx, cancel := context.WithTimeout(a.withEventContext(context.WithoutCancel(ctx)), manualResumeTimeout)
	defer cancel()
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return fmt.Errorf("find attempt: %w", err)
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return fmt.Errorf("read DAG: %w", err)
	}
	group := status.ProcGroup
	if group == "" {
		group = dag.ProcGroup()
	}
	opts := queue.EnqueueRetryOptions{Processes: a.procRepository, Resume: true}
	if actor := triggerActorFromContext(ctx); actor != "" {
		opts.TriggerActor = &actor
	}
	resumer := a.pathResumer(ctx)
	if a.config.FindQueueConfig(group) != nil || (queue.ResumeAdmissionPending(status) && a.queueStore != nil) {
		// Without a scheduler, no one answers a queued message. An action that
		// cannot be undone stays queued until one runs.
		if takenAction(ctx).Undo != nil {
			if err := a.requireScheduler(ctx); err != nil {
				return err
			}
		}
		opts.Conditions = resumer.QueuedConditions(ctx, dag, status)
		_, err := queue.EnqueueRetry(ctx, a.dagRunRepository, a.queueStore, dag, status, opts)
		return err
	}
	err = resumer.ResumeAlone(ctx, ir.DAGRunRef{}, dag, status, func(ctx context.Context, admission *queue.RetryAdmission) error {
		return a.resumeManagedAttempt(ctx, dag, admission.Status, ref.ID, admission, dagrun.RetryPath{}, "")
	})
	wait, ok := errors.AsType[*pathresume.WorkerWait](err)
	if !ok || inLibraryScope(ctx) {
		// No scheduler reads the queues of library DAGs.
		return err
	}
	if err := a.requireScheduler(ctx); err != nil {
		return err
	}
	opts.Conditions = wait.Conditions(time.Now())
	_, err = queue.EnqueueRetry(ctx, a.dagRunRepository, a.queueStore, dag, status, opts)
	return err
}

// pathResumer returns the resumer of the waiting runs that a person acts on.
func (a *API) pathResumer(ctx context.Context) pathresume.Resumer {
	resumer := pathresume.Resumer{
		Repository: a.dagRunRepository,
		Processes:  a.procRepository,
		Settle:     a.waitForManualStepMutationReady,
		AnyWorker:  a.goesToAnyWorker,
	}
	if actor := triggerActorFromContext(ctx); actor != "" {
		resumer.TriggerActor = &actor
	}
	if a.workerHeartbeatStore != nil {
		name := a.dagRunMgr.Namespace()
		resumer.Workers = &queue.Workers{
			Heartbeats: a.workerHeartbeatStore, Certificates: a.workerCertificates,
			OtherNamespace: name != "" && name != namespace.DefaultName,
		}
	}
	return resumer
}

// goesToAnyWorker reports whether a retry of the run of dag and status goes to
// whichever worker dag selects, and so neither runs on this host nor is bound
// to a worker node.
func (a *API) goesToAnyWorker(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	if !dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		return false, nil
	}
	if !status.Parent.Zero() {
		return true, nil
	}
	worker, err := a.boundWorker(ctx, dag, status.TargetNodes, status.BoundWorker, false)
	return worker == "", err
}

// awaitWorker leaves a resume that failed with err since no worker can take it
// to the scheduler, which continues it once one can. Every run of the resume
// waits until then. Any other err is returned.
func (a *API) awaitWorker(ctx context.Context, err error) error {
	wait, ok := errors.AsType[*pathresume.WorkerWait](err)
	if !ok {
		return err
	}
	if err := a.requireScheduler(ctx); err != nil {
		return err
	}
	if handOverErr := takenAction(ctx).Watch.HandOver(ctx); handOverErr != nil {
		return errors.Join(handOverErr, err)
	}
	// The scheduler records the wait too when it looks at the resume.
	if err := wait.Record(ctx, a.dagRunRepository); err != nil {
		logger.Warn(ctx, "Failed to record that a resumed run waits for a worker", tag.Error(err))
	}
	return nil
}

// requireScheduler returns queue.ErrNoScheduler when no scheduler runs, so
// that no run is left to one. A scheduler that cannot be looked up may run.
func (a *API) requireScheduler(ctx context.Context) error {
	if running, known := a.schedulerRunning(ctx); known && !running {
		return queue.ErrNoScheduler
	}
	return nil
}

// resumeSubDAGRunAlone resumes a sub-run without the runs that called it. It
// fails with a pathresume.WorkerWait when no worker can take the sub-run.
func (a *API) resumeSubDAGRunAlone(ctx context.Context, rootRef ir.DAGRunRef, subDAGRunID string) error {
	attempt, storageRoot, err := a.getReferencedAttemptWithRoot(ctx, rootRef, subDAGRunID, "")
	if err != nil {
		return fmt.Errorf("find sub-attempt: %w", err)
	}

	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return fmt.Errorf("read sub-DAG: %w", err)
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("read sub-DAG status: %w", err)
	}

	if status.Status == ir.Queued {
		return nil
	}
	if status.Status == ir.Running {
		return fmt.Errorf("sub DAG-run is not waiting for resume (status: %s)", status.Status)
	}

	return a.pathResumer(ctx).ResumeAlone(ctx, storageRoot, dag, status, func(ctx context.Context, admission *queue.RetryAdmission) error {
		return a.resumeManagedAttempt(ctx, dag, admission.Status, subDAGRunID, admission, dagrun.RetryPath{}, "")
	})
}

// resumeSubDAGRun resumes a sub-run after a manual action. Ancestors that wait
// on it resume with it and take its outcome, whether it ends or waits again.
// A sub-run that no ancestor waits on, or that is a run of its own, resumes
// alone. It fails with pathresume.ErrRootNotWaiting while the root of the
// sub-run does not wait.
func (a *API) resumeSubDAGRun(ctx context.Context, rootRef, mutationRef ir.DAGRunRef, subDAGRunID, stepName string) error {
	if mutationRef == rootRef {
		resumed, err := a.resumeSubDAGRunAncestors(ctx, rootRef, subDAGRunID, stepName, dagrun.RetryLeafResume)
		if err != nil || resumed {
			return err
		}
	}
	return a.awaitWorker(ctx, a.resumeSubDAGRunAlone(ctx, rootRef, subDAGRunID))
}

// resumeSubDAGRunAncestors continues a waiting root run through the call steps
// that wait on subDAGRunID, so every ancestor takes the sub-run's outcome. leaf
// selects whether the sub-run resumes from its checkpoint or reports its
// persisted result. stepName names any step of the sub-run. It reports what
// pathresume.Resumer.Resume does, and leaves a resume that no worker can take
// to the scheduler.
func (a *API) resumeSubDAGRunAncestors(
	ctx context.Context,
	rootRef ir.DAGRunRef,
	subDAGRunID, stepName string,
	leaf dagrun.RetryLeaf,
) (bool, error) {
	ctx, cancel := context.WithTimeout(a.withEventContext(context.WithoutCancel(ctx)), manualResumeTimeout)
	defer cancel()

	resumed, err := a.pathResumer(ctx).Resume(ctx, rootRef, subDAGRunID, stepName, leaf, func(ctx context.Context, plan *pathresume.Plan) error {
		return a.resumeManagedAttempt(ctx, plan.RootDAG, plan.Status, rootRef.ID, plan, plan.Path, plan.Owner)
	})
	if err != nil {
		// A resume that is left to the scheduler counts as accepted.
		err = a.awaitWorker(ctx, err)
		return err == nil, err
	}
	return resumed, nil
}

// retryAdmission is an accepted checkpoint that a launched retry claims, and
// that is restored when the retry exits without claiming it.
type retryAdmission interface {
	Rollback(ctx context.Context) error
}

// resumeManagedAttempt launches the retry that continues status. A path with
// hops retries path.RootStep along path instead of running the default retry
// plan, and pathOwner is the worker that holds the sessions it resumes.
func (a *API) resumeManagedAttempt(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, runID string, admission retryAdmission, path dagrun.RetryPath, pathOwner string) error {
	step := path.RootStep()
	owner := pathOwner
	if len(path.Hops) == 0 {
		owner = ir.RetryAgentOwnerWorkerID(status, "", false)
	}
	// A root run bound to a worker node resumes on that worker.
	var worker string
	var err error
	if status.Parent.Zero() {
		if worker, err = a.boundWorker(ctx, dag, status.TargetNodes, status.BoundWorker, false); err != nil {
			return err
		}
	}
	if worker != "" || dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		dag, err = a.refreshBaseSMTP(ctx, dag, status)
		if err != nil {
			return err
		}
		options := []executor.TaskOption{
			executor.WithWorkerSelector(dag.WorkerSelector),
			executor.WithPreviousStatus(status),
			executor.WithBaseConfig(executor.ResolveBaseConfig(dag.BaseConfigData, a.config.Paths.BaseConfig), dag.BaseConfigWorkspace),
			executor.WithSkills(ir.SkillEntries(dag)),
		}
		if worker != "" {
			options = append(options, executor.WithTargetWorkerID(worker), executor.WithBoundNode(worker, ""))
		} else if owner != "" {
			options = append(options, executor.WithTargetWorkerID(owner))
		}
		if dag.SourceFile != "" {
			options = append(options, executor.WithSourceFile(dag.SourceFile, dag.IdentityFile))
		}
		if step != "" {
			options = append(options, executor.WithStep(step), executor.WithRetryPath(path))
		}
		if status.ProfileName != "" {
			options = append(options, executor.WithProfileName(status.ProfileName))
		}
		if status.TriggerActor != "" {
			options = append(options, executor.WithTriggerActor(status.TriggerActor))
		}
		if status.DefinitionID != "" {
			options = append(options, executor.WithDefinitionID(status.DefinitionID))
		}
		if !status.Root.Zero() {
			options = append(options, executor.WithRootDagRun(status.Root))
		}
		if !status.Parent.Zero() {
			options = append(options, executor.WithParentDagRun(status.Parent))
		}
		if len(status.ParamsList) == 0 && status.Params != "" {
			options = append(options, executor.WithTaskParams(status.Params))
		}
		task := executor.CreateTask(dag.Name, string(dag.YamlData), dispatch.DispatchOperationRetry, runID, options...)
		if err := a.coordinatorCli.Dispatch(ctx, dispatch.DispatchRequest{Task: task}); err != nil {
			if worker != "" {
				err = workerDispatchError(err)
			}
			return fmt.Errorf("dispatch managed-agent resume: %w", err)
		}
		return nil
	}

	prepared, err := a.prepareRetryDAGForSubprocess(ctx, dag, status)
	if err != nil {
		return fmt.Errorf("prepare DAG retry env: %w", err)
	}
	action := takenAction(ctx)
	opts := launcher.RetryOptions{
		DAGRunID: runID, Step: step, RetryPath: path,
		TriggerActor: status.TriggerActor, QueueDispatch: admission != nil,
	}
	if !status.Root.Zero() && status.Root.ID != runID {
		opts.Root = status.Root
	}
	retrySpec := a.subCmdBuilder.Retry(prepared, opts)
	retrySpec.Env = append(retrySpec.Env, a.managedOpenCodeEnv(ctx, prepared)...)
	if admission != nil {
		// A subprocess can fail before claiming the admitted checkpoint.
		// Once it claims the run, rollback cannot change its newer state.
		retrySpec.OnExit = func(exitErr error) {
			if err := admission.Rollback(ctx); err != nil {
				if errors.Is(err, queue.ErrRetryStaleLatest) {
					action.Watch.Remove(ctx)
				} else {
					logger.Error(ctx, "Failed to restore manual resume checkpoint", tag.Error(err))
				}
				return
			}
			logger.Error(ctx, "Manual resume process exited before claiming the run", tag.RunID(runID), tag.Error(exitErr))
			if action.Undo != nil {
				if err := action.Undo(context.WithoutCancel(ctx)); err != nil {
					logger.Error(ctx, "Failed to undo the action of an unclaimed resume", tag.Error(err))
				}
			}
		}
	}
	// The watch stays until the retry exits or a scheduler sees its claim.
	if _, err = launcher.StartProcess(ctx, retrySpec); err == nil {
		action.Watch.Keep()
	}
	return err
}

// takenActionKey carries the stored action behind a resume to the retry that
// resumeManagedAttempt launches, which takes the action over.
type takenActionKey struct{}

func withTakenAction(ctx context.Context, action chatstep.TakenAction) context.Context {
	return context.WithValue(ctx, takenActionKey{}, action)
}

// takenAction returns the stored action behind ctx, or a zero one.
func takenAction(ctx context.Context) chatstep.TakenAction {
	action, _ := ctx.Value(takenActionKey{}).(chatstep.TakenAction)
	return action
}

// resumeWatches returns the store of resume watches, or nil for a library
// run: no scheduler settles the watches of a library.
func (a *API) resumeWatches(ctx context.Context) dagrun.ResumeWatchStore {
	if inLibraryScope(ctx) {
		return nil
	}
	return a.dagRunRepository.ResumeWatches()
}

// watchManualResume watches the resume of an action on step of the waiting
// run of status, which root's storage holds, and returns the context that
// hands the watch to the retry. The caller ends the watch with Done.
func (a *API) watchManualResume(ctx context.Context, root ir.DAGRunRef, status *ir.DAGRunStatus, step string, whenReady bool) (context.Context, *dagrun.WatchedResume) {
	if root == status.DAGRun() {
		root = ir.DAGRunRef{}
	}
	watch := dagrun.WatchResume(ctx, a.resumeWatches(ctx), status, dagrun.ResumeWatch{Step: step, Root: root, WhenReady: whenReady})
	return withTakenAction(ctx, chatstep.TakenAction{Watch: watch}), watch
}

func (a *API) managedOpenCodeEnv(ctx context.Context, dag *ir.DAG) []string {
	if !opencodehost.DAGUsesManaged(dag) {
		return nil
	}
	if a.openCodeHost == nil {
		return opencodehost.UnavailableEnv(errors.New("managed OpenCode is not available in this server process"))
	}
	hostConfig, err := a.openCodeHost.Ensure()
	if err != nil {
		logger.Warn(ctx, "Managed OpenCode host is unavailable; the harness will apply its configured compatibility policy", tag.Error(err))
		return opencodehost.UnavailableEnv(err)
	}
	return hostConfig.Env()
}

func (a *API) prepareRetryDAGForSubprocess(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (*ir.DAG, error) {
	return runtimeenvtransport.PrepareRetry(ctx, dag, status, runtimeenvtransport.Options{
		BaseConfig: a.config.Paths.BaseConfig,
	})
}

func (a *API) logStepApproval(ctx context.Context, dagName, dagRunID, subDAGRunID, stepName string, resumed bool) {
	detailsMap := map[string]any{
		"dag_name":   dagName,
		"dag_run_id": dagRunID,
		"step_name":  stepName,
		"resumed":    resumed,
	}
	if subDAGRunID != "" {
		detailsMap["sub_dag_run_id"] = subDAGRunID
	}

	action := "dag_step_approve"
	if subDAGRunID != "" {
		action = "sub_dag_step_approve"
	}

	a.logAudit(ctx, audit.CategoryDAG, action, detailsMap)
}

func (a *API) logStepRejection(ctx context.Context, dagName, dagRunID, subDAGRunID, stepName string, reason *string) {
	detailsMap := map[string]any{
		"dag_name":   dagName,
		"dag_run_id": dagRunID,
		"step_name":  stepName,
	}
	if subDAGRunID != "" {
		detailsMap["sub_dag_run_id"] = subDAGRunID
	}
	if reason != nil {
		detailsMap["reason"] = *reason
	}

	action := "dag_step_reject"
	if subDAGRunID != "" {
		action = "sub_dag_step_reject"
	}

	a.logAudit(ctx, audit.CategoryDAG, action, detailsMap)
}

func findStepByName(nodes []*ir.Node, stepName string) int {
	for idx, n := range nodes {
		if n.Step.Name == stepName {
			return idx
		}
	}
	return -1
}

func hasWaitingSteps(nodes []*ir.Node) bool {
	for _, n := range nodes {
		if n.Status == ir.NodeWaiting {
			return true
		}
	}
	return false
}

// requiredFieldsForStep returns the list of required input field names for a step.
func requiredFieldsForStep(step ir.Step) []string {
	if step.Approval != nil {
		return step.Approval.Required
	}
	return nil
}

func validateRequiredInputs(step ir.Step, body *api.ApproveStepRequest) error {
	required := requiredFieldsForStep(step)
	if len(required) == 0 {
		return nil
	}
	var provided map[string]string
	if body != nil && body.Inputs != nil {
		provided = *body.Inputs
	}
	return dagrun.CheckRequiredInputs(required, provided)
}

func validatePushBackInputs(step ir.Step, body *api.PushBackStepRequest) error {
	var provided map[string]string
	if body != nil && body.Inputs != nil {
		provided = *body.Inputs
	}
	if step.Approval != nil && len(step.Approval.Required) > 0 {
		if err := dagrun.CheckRequiredInputs(step.Approval.Required, provided); err != nil {
			return err
		}
	}
	return dagrun.ValidatePushBackInputsSize(dagrun.FilterPushBackInputs(pushBackAllowedInputs(step), provided))
}

func applyPushBack(ctx context.Context, node *ir.Node, status *ir.DAGRunStatus, body *api.PushBackStepRequest) error {
	targetName := node.Step.Name
	if node.Step.Approval != nil && strings.TrimSpace(node.Step.Approval.RewindTo) != "" {
		targetName = strings.TrimSpace(node.Step.Approval.RewindTo)
	}
	var inputs map[string]string
	if body != nil && body.Inputs != nil {
		inputs = cloneStringMap(*body.Inputs)
	}
	actor, actorID := manualActionSubject(ctx)
	if _, err := dagrun.ApplyPushBack(status, node, dagrun.PushBack{
		TargetName:    targetName,
		AllowedInputs: pushBackAllowedInputs(node.Step),
		Inputs:        inputs,
		By:            actor,
		ByID:          actorID,
		At:            time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return fmt.Errorf("step %s approval.rewind_to: %w", node.Step.Name, err)
	}
	return nil
}

func pushBackAllowedInputs(step ir.Step) []string {
	if step.Approval == nil {
		return nil
	}
	return step.Approval.Input
}

func (a *API) logStepPushBack(ctx context.Context, dagName, dagRunID, subDAGRunID, stepName string, iteration int, resumed bool) {
	detailsMap := map[string]any{
		"dag_name":           dagName,
		"dag_run_id":         dagRunID,
		"step_name":          stepName,
		"approval_iteration": iteration,
		"resumed":            resumed,
	}
	if subDAGRunID != "" {
		detailsMap["sub_dag_run_id"] = subDAGRunID
	}

	action := "dag_step_push_back"
	if subDAGRunID != "" {
		action = "sub_dag_step_push_back"
	}

	a.logAudit(ctx, audit.CategoryDAG, action, detailsMap)
}

// SSE Data Methods for DAG Runs

// DAGRunLogsResponse represents the response for DAG run logs SSE.
type DAGRunLogsResponse struct {
	SchedulerLog SchedulerLogInfo `json:"schedulerLog"`
	StepLogs     []StepLogInfo    `json:"stepLogs"`
}

// SchedulerLogInfo contains scheduler log metadata.
type SchedulerLogInfo struct {
	Content    string `json:"content"`
	LineCount  int    `json:"lineCount"`
	TotalLines int    `json:"totalLines"`
	HasMore    bool   `json:"hasMore"`
}

// StepLogInfo contains step log metadata.
type StepLogInfo struct {
	StepName    string         `json:"stepName"`
	Status      api.NodeStatus `json:"status"`
	StatusLabel string         `json:"statusLabel"`
	StartedAt   string         `json:"startedAt"`
	FinishedAt  string         `json:"finishedAt"`
	HasStdout   bool           `json:"hasStdout"`
	HasStderr   bool           `json:"hasStderr"`
}

// StepLogResponse represents the response for step log SSE.
type StepLogResponse struct {
	StdoutContent string `json:"stdoutContent"`
	StderrContent string `json:"stderrContent"`
	LineCount     int    `json:"lineCount"`
	TotalLines    int    `json:"totalLines"`
	HasMore       bool   `json:"hasMore"`
}

// DAGRunDetailsEnded reports whether a payload of the DAG run details for SSE
// shows a run that ended, so that only a run event, such as one of a retry,
// can change it.
func DAGRunDetailsEnded(payload []byte) bool {
	var details struct {
		DagRunDetails struct {
			Status api.Status `json:"status"`
		} `json:"dagRunDetails"`
	}
	if json.Unmarshal(payload, &details) != nil {
		return false
	}
	switch details.DagRunDetails.Status {
	case api.StatusFailed, api.StatusAborted, api.StatusSuccess, api.StatusPartialSuccess, api.StatusRejected:
		return true
	case api.StatusNotStarted, api.StatusRunning, api.StatusQueued, api.StatusWaiting:
		return false
	}
	return false
}

// GetDAGRunDetailsData returns DAG run details for SSE.
// Identifier format: "dagName/dagRunId"
func (a *API) GetDAGRunDetailsData(ctx context.Context, identifier string) (any, error) {
	dagName, dagRunId, ok := strings.Cut(identifier, "/")
	if !ok {
		return nil, fmt.Errorf("invalid identifier format: %s (expected 'dagName/dagRunId')", identifier)
	}
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs/{name}/{dagRunId}",
		dagName:  dagName,
		dagRunID: dagRunId,
	}, func(readCtx context.Context) (api.GetDAGRunDetails200JSONResponse, error) {
		details, err := a.getDAGRunDetailsData(readCtx, dagName, dagRunId)
		return details.response, err
	})
}

// GetSubDAGRunDetailsData returns sub DAG run details for SSE.
// Identifier format: "dagName/dagRunId/subDAGRunId"
func (a *API) GetSubDAGRunDetailsData(ctx context.Context, identifier string) (any, error) {
	parts := strings.SplitN(identifier, "/", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf(
			"invalid identifier format: %s (expected 'dagName/dagRunId/subDAGRunId')",
			identifier,
		)
	}
	result, err := a.getSubDAGRunDetails(ctx, parts[0], parts[1], parts[2], false)
	if err != nil {
		return nil, err
	}
	return result.Details, nil
}

// setChildFailureIDs sets the failure ID of each step of child that the running
// root can retry. It reads the root only when child has such a step.
func (a *API) setChildFailureIDs(ctx context.Context, root ir.DAGRunRef, child *ir.DAGRunStatus, details *api.DAGRunDetails) {
	if child.Parent != root {
		return
	}
	var failed []*api.Node
	for i, node := range child.Nodes {
		if runtime.RetryableChildStep(child, node) {
			failed = append(failed, &details.Nodes[i])
		}
	}
	if len(failed) == 0 {
		return
	}
	rootStatus, err := a.dagRunMgr.GetSavedStatus(ctx, root)
	if err != nil {
		logger.Warn(ctx, "Failed to read the root run of a failed child", tag.DAG(root.Name), tag.RunID(root.ID), tag.Error(err))
		return
	}
	if !runtime.CanRetryInChild(rootStatus, child.DAGRunID) {
		return
	}
	for _, node := range failed {
		node.FailureId = &child.AttemptID
	}
}

// getSubDAGRunDetails loads the details of a sub DAG run and, when
// withOutputs is set, its outputs, under one read timeout.
func (a *API) getSubDAGRunDetails(ctx context.Context, name, dagRunID, subDAGRunID string, withOutputs bool) (DAGRunDetailsWithOutputs, error) {
	root := ir.NewDAGRunRef(name, dagRunID)
	if err := a.requireDAGRunVisible(ctx, root); err != nil {
		return DAGRunDetailsWithOutputs{}, err
	}
	type subRead struct {
		details    api.DAGRunDetails
		outputs    *ir.DAGRunOutputs
		outputsErr error
	}
	read, err := withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint:    "/dag-runs/{name}/{dagRunId}/sub/{subDAGRunId}",
		dagName:     name,
		dagRunID:    dagRunID,
		subDAGRunID: subDAGRunID,
	}, func(readCtx context.Context) (subRead, error) {
		ref, dagStatus, err := a.getReferencedDAGRunStatusWithRef(readCtx, root, subDAGRunID, "")
		if err != nil {
			return subRead{}, err
		}
		// Check the child's visibility before reading its outputs, so a
		// rejected read does no outputs I/O and logs nothing about the child.
		if err := a.requireDAGRunStatusVisible(readCtx, dagStatus); err != nil {
			return subRead{}, err
		}
		details := ToDAGRunDetails(*dagStatus)
		a.setChildFailureIDs(readCtx, root, dagStatus, &details)
		a.resolveHumanTaskResumePending(readCtx, nil, nil, dagStatus, &details)
		if !withOutputs || !dagStatus.Status.IsTerminal() {
			return subRead{details: details}, nil
		}
		runAttrs := []slog.Attr{
			tag.DAG(name),
			tag.RunID(dagRunID),
			tag.SubDAG(dagStatus.Name),
			tag.SubRunID(subDAGRunID),
		}
		// The status lookup does not return its attempt, so find the
		// attempt the same way it did: under the root, or by the DAG name
		// it fell back to.
		var attempt dagrun.Attempt
		if ref == root {
			attempt, err = a.dagRunRepository.FindSubAttempt(readCtx, root, subDAGRunID)
		} else {
			attempt, err = a.dagRunRepository.FindAttempt(readCtx, ref)
		}
		if err != nil {
			logOutputsError(readCtx, "Failed to find sub DAG run attempt for outputs", err, runAttrs...)
			return subRead{details: details, outputsErr: err}, nil
		}
		outputs, outputsErr := readAttemptOutputs(readCtx, attempt, runAttrs...)
		return subRead{details: details, outputs: outputs, outputsErr: outputsErr}, nil
	})
	if err != nil {
		return DAGRunDetailsWithOutputs{}, dagRunLookupError(err, "sub dag-run ID %s not found for DAG %s", subDAGRunID, name)
	}

	return DAGRunDetailsWithOutputs{
		Details: api.GetSubDAGRunDetails200JSONResponse{
			DagRunDetails: read.details,
		},
		Outputs:    read.outputs,
		OutputsErr: read.outputsErr,
	}, nil
}

// GetDAGRunLogsData returns DAG run logs for SSE.
// Identifier format: "dagName/dagRunId" or "dagName/dagRunId?tail=N"
func (a *API) GetDAGRunLogsData(ctx context.Context, identifier string) (any, error) {
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs/{name}/{dagRunId}/logs",
	}, func(readCtx context.Context) (DAGRunLogsResponse, error) {
		return a.getDAGRunLogsData(readCtx, identifier)
	})
}

func (a *API) getDAGRunLogsData(ctx context.Context, identifier string) (DAGRunLogsResponse, error) {
	// Parse query params if present
	pathPart := identifier
	var queryParams url.Values
	if before, after, ok := strings.Cut(identifier, "?"); ok {
		pathPart = before
		var err error
		queryParams, err = url.ParseQuery(after)
		if err != nil {
			logger.Warn(ctx, "Failed to parse query string in identifier",
				tag.Error(err),
				slog.String("identifier", identifier),
			)
		}
	}

	dagName, dagRunId, ok := strings.Cut(pathPart, "/")
	if !ok {
		return DAGRunLogsResponse{}, fmt.Errorf("invalid identifier format: %s (expected 'dagName/dagRunId')", identifier)
	}

	ref := ir.NewDAGRunRef(dagName, dagRunId)
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return DAGRunLogsResponse{}, fmt.Errorf("dag-run ID %s not found for DAG %s", dagRunId, dagName)
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(dagStatus)); err != nil {
		return DAGRunLogsResponse{}, err
	}

	// Parse tail parameter with bounds validation (1-10000, default 500)
	tail := 500
	if queryParams != nil {
		tail = clampInt(parseIntParam(queryParams.Get("tail"), 500), 1, maxLogReadLines)
	}

	options := fileutil.LogReadOptions{
		Tail:     tail,
		Encoding: a.logEncodingCharset,
	}

	content, lineCount, totalLines, hasMore, _, err := fileutil.ReadLogContent(dagStatus.Log, options)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return DAGRunLogsResponse{}, fmt.Errorf("error reading scheduler log: %w", err)
	}

	schedulerLog := SchedulerLogInfo{
		Content:    content,
		LineCount:  lineCount,
		TotalLines: totalLines,
		HasMore:    hasMore,
	}

	// Build step logs info
	stepLogs := make([]StepLogInfo, 0, len(dagStatus.Nodes))
	for _, node := range dagStatus.Nodes {
		stepLog := StepLogInfo{
			StepName:    node.Step.Name,
			Status:      api.NodeStatus(node.Status),
			StatusLabel: node.Status.String(),
			StartedAt:   node.StartedAt,
			FinishedAt:  node.FinishedAt,
			HasStdout:   node.Stdout != "" && fileExists(node.Stdout),
			HasStderr:   node.Stderr != "" && fileExists(node.Stderr),
		}
		stepLogs = append(stepLogs, stepLog)
	}

	return DAGRunLogsResponse{
		SchedulerLog: schedulerLog,
		StepLogs:     stepLogs,
	}, nil
}

// GetStepLogData returns the stdout log of a step for SSE.
// Identifier format: "dagName/dagRunId/stepName"
func (a *API) GetStepLogData(ctx context.Context, identifier string) (any, error) {
	parts := strings.SplitN(identifier, "/", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid identifier format: %s (expected 'dagName/dagRunId/stepName')", identifier)
	}
	return a.GetStepLogDataByRef(ctx, ir.NewDAGRunRef(parts[0], parts[1]), parts[2], StepLogReadOptions{
		Stream: string(api.StreamStdout),
	})
}

// StepLogReadOptions selects which step log streams and lines to return.
// Zero positioning fields fall back to a tail of the last 1000 lines, and an
// empty Stream reads both streams.
type StepLogReadOptions struct {
	Tail   int
	Head   int
	Offset int
	Limit  int
	Stream string
}

func (o StepLogReadOptions) logReadOptions(encoding string) fileutil.LogReadOptions {
	options := fileutil.LogReadOptions{
		Tail:     o.Tail,
		Head:     o.Head,
		Offset:   o.Offset,
		Limit:    o.Limit,
		Encoding: encoding,
	}
	if options.Tail == 0 && options.Head == 0 && options.Offset == 0 && options.Limit == 0 {
		options.Tail = 1000
	}
	return options
}

// GetStepLogDataByRef returns log output for a step in a DAG run.
func (a *API) GetStepLogDataByRef(ctx context.Context, ref ir.DAGRunRef, stepName string, opts StepLogReadOptions) (any, error) {
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs/{name}/{dagRunId}/logs/steps/{stepName}",
		dagName:  ref.Name,
		dagRunID: ref.ID,
	}, func(readCtx context.Context) (StepLogResponse, error) {
		return a.getStepLogData(readCtx, ref, stepName, opts)
	})
}

func (a *API) getStepLogData(ctx context.Context, ref ir.DAGRunRef, stepName string, opts StepLogReadOptions) (StepLogResponse, error) {
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ref)
	if err != nil {
		return StepLogResponse{}, fmt.Errorf("dag-run ID %s not found for DAG %s", ref.ID, ref.Name)
	}
	return a.stepLogFromStatus(ctx, dagStatus, stepName, opts)
}

// GetSubStepLogDataByRef returns log output for a step in a child DAG-run
// addressed under the given root run.
func (a *API) GetSubStepLogDataByRef(ctx context.Context, root ir.DAGRunRef, subRunID, stepName string, opts StepLogReadOptions) (any, error) {
	if err := a.requireDAGRunVisible(ctx, root); err != nil {
		return nil, err
	}
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint:    "/dag-runs/{name}/{dagRunId}/sub/{subDAGRunId}/steps/{stepName}/log",
		dagName:     root.Name,
		dagRunID:    root.ID,
		subDAGRunID: subRunID,
	}, func(readCtx context.Context) (StepLogResponse, error) {
		dagStatus, err := a.getReferencedDAGRunStatus(readCtx, root, subRunID, "")
		if err != nil {
			return StepLogResponse{}, fmt.Errorf("sub dag-run ID %s not found for DAG %s", subRunID, root.Name)
		}
		return a.stepLogFromStatus(readCtx, dagStatus, stepName, opts)
	})
}

func (a *API) stepLogFromStatus(ctx context.Context, dagStatus *ir.DAGRunStatus, stepName string, opts StepLogReadOptions) (StepLogResponse, error) {
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return StepLogResponse{}, err
	}

	node, err := dagStatus.NodeByName(stepName)
	if err != nil {
		return StepLogResponse{}, fmt.Errorf("step %s not found in DAG %s", stepName, dagStatus.Name)
	}
	return a.stepLogFromFiles(ctx, node.Stdout, node.Stderr, stepName, opts)
}

// stepLogFromFiles reads a step's stdout and stderr files as the step log
// response. An empty path leaves that stream empty.
func (a *API) stepLogFromFiles(ctx context.Context, stdoutPath, stderrPath, stepName string, opts StepLogReadOptions) (StepLogResponse, error) {
	options := opts.logReadOptions(a.logEncodingCharset)
	readStdout := opts.Stream == "" || opts.Stream == string(api.StreamStdout)
	readStderr := opts.Stream == "" || opts.Stream == string(api.StreamStderr)

	// Read stdout. The line counters describe stdout unless only stderr is
	// requested.
	var stdoutContent string
	var lineCount, totalLines int
	var hasMore bool
	var err error
	if readStdout && stdoutPath != "" {
		stdoutContent, lineCount, totalLines, hasMore, _, err = fileutil.ReadLogContent(stdoutPath, options)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return StepLogResponse{}, fmt.Errorf("error reading stdout: %w", err)
		}
	}

	// Read stderr
	var stderrContent string
	if readStderr && stderrPath != "" {
		var stderrLineCount, stderrTotalLines int
		var stderrHasMore bool
		stderrContent, stderrLineCount, stderrTotalLines, stderrHasMore, _, err = fileutil.ReadLogContent(stderrPath, options)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			// Log warning for real errors, return empty stderr
			logger.Warn(ctx, "Failed to read stderr log",
				tag.Error(err),
				slog.String("stepName", stepName),
				slog.String("stderrPath", stderrPath),
			)
			stderrContent = ""
		}
		if !readStdout {
			lineCount, totalLines, hasMore = stderrLineCount, stderrTotalLines, stderrHasMore
		}
	}

	return StepLogResponse{
		StdoutContent: stdoutContent,
		StderrContent: stderrContent,
		LineCount:     lineCount,
		TotalLines:    totalLines,
		HasMore:       hasMore,
	}, nil
}

func (a *API) getDAGRunArtifactStatus(ctx context.Context, dagName, dagRunID string) (*ir.DAGRunStatus, error) {
	attempt, err := a.findRunAttempt(ctx, dagName, dagRunID)
	if err != nil {
		return nil, err
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status == nil || status.ArchiveDir == "" {
		return nil, errArtifactUnavailable
	}
	return status, nil
}

func (a *API) getSubDAGRunArtifactStatus(ctx context.Context, dagName, dagRunID, subDAGRunID string) (*ir.DAGRunStatus, error) {
	attempt, err := a.getReferencedAttempt(ctx, ir.NewDAGRunRef(dagName, dagRunID), subDAGRunID, "")
	if err != nil {
		return nil, err
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status == nil || status.ArchiveDir == "" {
		return nil, errArtifactUnavailable
	}
	return status, nil
}

func isArtifactStatusNotFound(err error) bool {
	return isDAGRunLookupNotFound(err) || errors.Is(err, errArtifactUnavailable)
}

func artifactListRecursive(recursive *api.ArtifactRecursive) bool {
	return recursive != nil && bool(*recursive)
}

func listArtifactTree(archiveDir string, recursive bool) ([]api.ArtifactTreeNode, error) {
	if archiveDir == "" {
		return nil, errArtifactUnavailable
	}
	info, err := os.Stat(archiveDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errArtifactUnavailable
	}
	return listArtifactTreeNodes(archiveDir, archiveDir, recursive)
}

func listArtifactTreeNodes(rootDir, currentDir string, recursive bool) ([]api.ArtifactTreeNode, error) {
	entries, err := os.ReadDir(currentDir)
	if err != nil {
		return nil, err
	}

	nodes := make([]api.ArtifactTreeNode, 0, len(entries))
	for _, entry := range entries {
		if fileutil.IsSymlinkDirEntry(entry) {
			continue
		}
		node, err := buildArtifactTreeNode(rootDir, currentDir, entry, recursive)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}

	sortArtifactTreeNodes(nodes)
	return nodes, nil
}

func sortArtifactTreeNodes(nodes []api.ArtifactTreeNode) {
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Type != nodes[j].Type {
			return nodes[i].Type == api.ArtifactNodeTypeDirectory
		}
		leftLower := strings.ToLower(nodes[i].Name)
		rightLower := strings.ToLower(nodes[j].Name)
		if leftLower != rightLower {
			return leftLower < rightLower
		}
		return nodes[i].Name < nodes[j].Name
	})
}

func buildArtifactTreeNode(rootDir, currentDir string, entry fs.DirEntry, recursive bool) (api.ArtifactTreeNode, error) {
	fullPath := filepath.Join(currentDir, entry.Name())
	relPath, err := filepath.Rel(rootDir, fullPath)
	if err != nil {
		return api.ArtifactTreeNode{}, err
	}
	relPath = filepath.ToSlash(relPath)

	nodeType := api.ArtifactNodeTypeFile
	if entry.IsDir() {
		nodeType = api.ArtifactNodeTypeDirectory
	}

	node := api.ArtifactTreeNode{
		Name: entry.Name(),
		Path: relPath,
		Type: nodeType,
	}

	info, err := entry.Info()
	if err != nil {
		return api.ArtifactTreeNode{}, err
	}
	if entry.IsDir() && recursive {
		children, err := listArtifactTreeNodes(rootDir, fullPath, recursive)
		if err != nil {
			return api.ArtifactTreeNode{}, err
		}
		if len(children) > 0 {
			node.Children = &children
		}
		return node, nil
	}

	size := info.Size()
	node.Size = &size
	return node, nil
}

func resolveArtifactPath(archiveDir, relPath string) (string, error) {
	if archiveDir == "" {
		return "", errArtifactUnavailable
	}
	resolved, err := fileutil.ResolveExistingPathWithinBase(archiveDir, relPath)
	if errors.Is(err, fileutil.ErrPathEscapesBase) {
		return "", os.ErrNotExist
	}
	return resolved, err
}

func buildArtifactPreview(archiveDir, relPath string) (api.ArtifactPreviewResponse, error) {
	absPath, err := resolveArtifactPath(archiveDir, relPath)
	if err != nil {
		return api.ArtifactPreviewResponse{}, err
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return api.ArtifactPreviewResponse{}, err
	}
	if !info.Mode().IsRegular() {
		return api.ArtifactPreviewResponse{}, os.ErrNotExist
	}

	file, err := os.Open(filepath.Clean(absPath))
	if err != nil {
		return api.ArtifactPreviewResponse{}, err
	}
	defer func() {
		_ = file.Close()
	}()

	sniffBytes, err := io.ReadAll(io.LimitReader(file, 512))
	if err != nil {
		return api.ArtifactPreviewResponse{}, err
	}
	mimeType := detectArtifactMimeType(absPath, sniffBytes)
	kind := artifactPreviewKind(relPath, mimeType, sniffBytes)
	previewLimit := artifactPreviewLimit(kind)
	tooLarge := previewLimit > 0 && info.Size() > previewLimit

	resp := api.ArtifactPreviewResponse{
		Name:      filepath.Base(absPath),
		Path:      filepath.ToSlash(filepath.Clean(relPath)),
		Kind:      kind,
		MimeType:  mimeType,
		Size:      info.Size(),
		TooLarge:  tooLarge,
		Truncated: false,
	}
	if tooLarge || previewLimit <= 0 {
		return resp, nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return api.ArtifactPreviewResponse{}, err
	}

	previewBytes, err := io.ReadAll(io.LimitReader(file, previewLimit+1))
	if err != nil {
		return api.ArtifactPreviewResponse{}, err
	}
	if int64(len(previewBytes)) > previewLimit {
		previewBytes = previewBytes[:previewLimit]
		resp.Truncated = true
	}
	if kind == api.ArtifactPreviewKindMarkdown ||
		kind == api.ArtifactPreviewKindHtml ||
		kind == api.ArtifactPreviewKindText {
		content := string(previewBytes)
		resp.Content = &content
	}
	return resp, nil
}

func openArtifactFile(archiveDir, relPath string) (*os.File, os.FileInfo, error) {
	absPath, err := resolveArtifactPath(archiveDir, relPath)
	if err != nil {
		return nil, nil, err
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}

	file, err := os.Open(filepath.Clean(absPath))
	if err != nil {
		return nil, nil, err
	}
	return file, info, nil
}

func detectArtifactMimeType(path string, previewBytes []byte) string {
	if ext := strings.ToLower(filepath.Ext(path)); ext != "" {
		if detected := mime.TypeByExtension(ext); detected != "" {
			if mediaType, _, err := mime.ParseMediaType(detected); err == nil && mediaType != "" {
				return mediaType
			}
			return detected
		}
	}
	if len(previewBytes) == 0 {
		return "application/octet-stream"
	}
	return http.DetectContentType(previewBytes)
}

// Office files report a MIME type that mentions "xml", but their content is
// binary: a zip package, or an OLE compound file once password-protected.
var (
	zipMagic = []byte("PK\x03\x04")
	oleMagic = []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")
)

func artifactPreviewKind(path, mimeType string, previewBytes []byte) api.ArtifactPreviewKind {
	if bytes.HasPrefix(previewBytes, zipMagic) || bytes.HasPrefix(previewBytes, oleMagic) {
		return api.ArtifactPreviewKindBinary
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return api.ArtifactPreviewKindMarkdown
	case ".html", ".htm":
		return api.ArtifactPreviewKindHtml
	}
	if strings.HasPrefix(mimeType, "image/") {
		return api.ArtifactPreviewKindImage
	}
	if mimeType == "text/html" {
		return api.ArtifactPreviewKindHtml
	}
	if strings.HasPrefix(mimeType, "text/") ||
		strings.Contains(mimeType, "json") ||
		strings.Contains(mimeType, "xml") ||
		strings.Contains(mimeType, "yaml") ||
		strings.Contains(mimeType, "toml") ||
		strings.Contains(mimeType, "javascript") {
		return api.ArtifactPreviewKindText
	}
	return api.ArtifactPreviewKindBinary
}

func artifactPreviewLimit(kind api.ArtifactPreviewKind) int64 {
	switch kind {
	case api.ArtifactPreviewKindMarkdown, api.ArtifactPreviewKindHtml, api.ArtifactPreviewKindText:
		return artifactTextPreviewMaxBytes
	case api.ArtifactPreviewKindImage:
		return artifactImagePreviewMaxBytes
	case api.ArtifactPreviewKindBinary:
		return 0
	}
	return 0
}

// GetLiveDAGRunsListData returns what GetDAGRunsListData returns, for a live
// SSE topic. While the run events are followed, it reuses the runs it read
// until one is read, for at most runListingMaxAge.
func (a *API) GetLiveDAGRunsListData(ctx context.Context, queryString string) (any, error) {
	return a.dagRunsListData(ctx, queryString, true)
}

// GetDAGRunsListData returns DAG runs list, reading the runs at each call.
// Identifier format: URL query string (e.g., "status=running&name=mydag")
func (a *API) GetDAGRunsListData(ctx context.Context, queryString string) (any, error) {
	return a.dagRunsListData(ctx, queryString, false)
}

// dagRunsListData returns the DAG runs list that queryString selects; live
// marks the read of a live topic.
func (a *API) dagRunsListData(ctx context.Context, queryString string, live bool) (any, error) {
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dag-runs",
	}, func(readCtx context.Context) (any, error) {
		opts, err := a.dagRunListOptionsFromQueryString(readCtx, queryString)
		if err != nil {
			return nil, err
		}
		opts.query.ExcludeDAGNames = a.excludedDAGNames(readCtx, opts.excludeServiceDAGRuns)

		response, err := reuseRunListing(readCtx, a, live, "dagruns", opts.query, func() (api.DAGRunsPageResponse, int, error) {
			page, err := a.dagRunRepository.ListStatusesPage(readCtx, opts.query)
			if err != nil {
				return api.DAGRunsPageResponse{}, 0, err
			}
			response := toDAGRunsPageResponse(page)
			return response, runListBytes(response.DagRuns), nil
		})
		if err != nil {
			if apiErr := dagRunListBadRequest(err); apiErr != nil {
				return nil, apiErr
			}
			return nil, fmt.Errorf("error listing dag-runs: %w", err)
		}

		return response, nil
	})
}

// ValidateDAGRunsListQuery returns a 400 *Error when GetDAGRunsListData would
// reject the query string's filters.
func (a *API) ValidateDAGRunsListQuery(ctx context.Context, queryString string) error {
	_, err := a.dagRunListOptionsFromQueryString(ctx, queryString)
	return err
}

func (a *API) dagRunListOptionsFromQueryString(ctx context.Context, queryString string) (dagRunListOptions, error) {
	params, err := url.ParseQuery(queryString)
	if err != nil {
		logger.Warn(ctx, "Failed to parse query string for DAG runs list",
			tag.Error(err),
			slog.String("queryString", queryString),
		)
		return dagRunListOptions{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("invalid query parameters: %s", err),
		}
	}

	var (
		statusValues *api.StatusList
		fromDate     *int64
		toDate       *int64
		name         *string
		dagRunID     *string
		labels       *string
		limit        *int
		cursor       *string
		backfillID   *string

		excludeServiceDAGRuns bool
	)

	if rawStatuses, hasStatus := params["status"]; hasStatus {
		parsed, parseErr := parseStatusListQueryValues(ctx, rawStatuses)
		if parseErr != nil {
			return dagRunListOptions{}, parseErr
		}
		if len(parsed) == 0 {
			return dagRunListOptions{}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    "status parameter must include at least one valid status value",
			}
		}
		statusValues = &parsed
	}
	if rawFromDate := params.Get("fromDate"); rawFromDate != "" {
		ts, convErr := strconv.ParseInt(rawFromDate, 10, 64)
		if convErr != nil {
			return dagRunListOptions{}, invalidDAGRunListParam(ctx, "fromDate", rawFromDate, convErr)
		}
		fromDate = &ts
	}
	if rawToDate := params.Get("toDate"); rawToDate != "" {
		ts, convErr := strconv.ParseInt(rawToDate, 10, 64)
		if convErr != nil {
			return dagRunListOptions{}, invalidDAGRunListParam(ctx, "toDate", rawToDate, convErr)
		}
		toDate = &ts
	}
	if rawName := params.Get("name"); rawName != "" {
		name = &rawName
	}
	if rawDAGRunID := params.Get("dagRunId"); rawDAGRunID != "" {
		dagRunID = &rawDAGRunID
	}
	if rawLabels := params.Get("labels"); rawLabels != "" {
		labels = &rawLabels
	}
	if rawTags := params.Get("tags"); rawTags != "" {
		if labels != nil {
			return dagRunListOptions{}, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    "labels and deprecated tags cannot both be set",
			}
		}
		labels = &rawTags
	}
	if rawLimit := params.Get("limit"); rawLimit != "" {
		parsed, convErr := strconv.Atoi(rawLimit)
		if convErr != nil {
			return dagRunListOptions{}, invalidDAGRunListParam(ctx, "limit", rawLimit, convErr)
		}
		limit = &parsed
	}
	if rawCursor := params.Get("cursor"); rawCursor != "" {
		cursor = &rawCursor
	}
	if rawBackfillID := params.Get("backfillId"); rawBackfillID != "" {
		backfillID = &rawBackfillID
	}
	if rawExclude := params.Get(excludeServiceDAGRunsParam); rawExclude != "" {
		parsed, convErr := strconv.ParseBool(rawExclude)
		if convErr != nil {
			return dagRunListOptions{}, invalidDAGRunListParam(ctx, excludeServiceDAGRunsParam, rawExclude, convErr)
		}
		excludeServiceDAGRuns = parsed
	}

	opts, err := buildDAGRunListOptions(dagRunListFilterInput{
		statuses: statusValues,
		fromDate: fromDate,
		toDate:   toDate,
		name:     name,
		dagRunID: dagRunID,
		labels:   labels,
		limit:    limit,
		cursor:   cursor,

		backfillID:            backfillID,
		backfill:              params.Get("backfill"),
		excludeServiceDAGRuns: excludeServiceDAGRuns,
	})
	if err != nil {
		return dagRunListOptions{}, err
	}

	workspaceParam := workspaceParamFromValues(params)
	workspaceFilter, err := a.workspaceFilterForParams(ctx, workspaceParam)
	if err != nil {
		return dagRunListOptions{}, err
	}
	opts.query.WorkspaceFilter = workspaceFilter
	if err := a.scopeToBackfill(ctx, &opts.query); err != nil {
		return dagRunListOptions{}, err
	}

	return opts, nil
}

func toCoreStatuses(statuses *api.StatusList) []ir.Status {
	if statuses == nil || len(*statuses) == 0 {
		return nil
	}

	result := make([]ir.Status, 0, len(*statuses))
	for _, status := range *statuses {
		result = append(result, ir.Status(status))
	}
	return result
}

func invalidDAGRunListParam(ctx context.Context, name, value string, err error) *Error {
	logger.Warn(ctx, "Invalid "+name+" parameter", slog.String(name, value), tag.Error(err))
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    fmt.Sprintf("invalid %s parameter: %q", name, value),
	}
}

func parseStatusListQueryValues(ctx context.Context, rawValues []string) (api.StatusList, error) {
	if len(rawValues) == 0 {
		return nil, nil
	}

	result := make(api.StatusList, 0, len(rawValues))
	for _, rawValue := range rawValues {
		for part := range strings.SplitSeq(rawValue, ",") {
			value := strings.TrimSpace(part)
			if value == "" {
				continue
			}

			statusInt, convErr := strconv.Atoi(value)
			if convErr != nil {
				logger.Warn(ctx, "Invalid status parameter", slog.String("status", value), tag.Error(convErr))
				return nil, &Error{
					HTTPStatus: http.StatusBadRequest,
					Code:       api.ErrorCodeBadRequest,
					Message:    fmt.Sprintf("invalid status parameter: %s", value),
				}
			}

			status := api.Status(statusInt)
			if !isValidAPIStatus(status) {
				logger.Warn(ctx, "Status parameter out of range", slog.String("status", value))
				return nil, &Error{
					HTTPStatus: http.StatusBadRequest,
					Code:       api.ErrorCodeBadRequest,
					Message:    fmt.Sprintf("invalid status parameter: %s", value),
				}
			}
			result = append(result, status)
		}
	}

	return result, nil
}

func isValidAPIStatus(status api.Status) bool {
	switch status {
	case api.StatusNotStarted,
		api.StatusRunning,
		api.StatusFailed,
		api.StatusAborted,
		api.StatusSuccess,
		api.StatusQueued,
		api.StatusPartialSuccess,
		api.StatusWaiting,
		api.StatusRejected:
		return true
	default:
		return false
	}
}

func clampInt(value, minVal, maxVal int) int {
	return max(minVal, min(value, maxVal))
}

// loadCurrentRescheduleDAG loads the current definition of the DAG of a run
// that was loaded from sourceFile. entryFile is the path of that file in its
// DAG directory when links lead from there to sourceFile. The current file is
// then the one that they lead to now, if the DAG store still finds it.
func (a *API) loadCurrentRescheduleDAG(ctx context.Context, sourceFile, entryFile, nameOverride string) (*ir.DAG, error) {
	if entryFile != "" {
		current, err := a.dagRepository.GetDetails(ctx, entryFile, persis.DAGLoadOptions{AllowBuildErrors: true})
		if err == nil {
			sourceFile = current.SourceFile
		} else {
			entryFile = ""
		}
	}
	if sourceFile == "" || !fileExists(sourceFile) {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "original DAG file is not available for this DAG run",
		}
	}

	loadOpts := []spec.LoadOption{
		spec.DeferAllParamEvals(),
		spec.WithBaseConfig(a.config.Paths.BaseConfig),
		spec.WithBaseConfigFallback(a.baseConfigFallback...),
		spec.WithWorkspaceBaseConfigDir(a.config.WorkspaceBaseConfigDir()),
		spec.WithDAGsDir(a.config.Paths.DAGsDir),
		spec.WithEntryFile(entryFile),
	}
	if nameOverride != "" {
		loadOpts = append(loadOpts, spec.WithName(nameOverride))
	}

	dag, err := spec.Load(ctx, sourceFile, loadOpts...)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}

	return dag, nil
}

func (a *API) dagRunSourceInfo(ctx context.Context, attempt dagrun.Attempt) (specFromFile bool, sourceFileName string) {
	if attempt == nil {
		return false, ""
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil || dag == nil {
		return false, ""
	}
	// loadCurrentRescheduleDAG looks for the current file in the same order.
	sourceFile := dag.SubjectFile()
	if !fileExists(sourceFile) {
		sourceFile = dag.SourceFile
	}
	if sourceFile == "" || !fileExists(sourceFile) {
		return false, ""
	}
	// Only return sourceFileName if the file is under the DAGs directory,
	// since the definition page route only resolves files within it.
	absSource, err := filepath.Abs(sourceFile)
	if err != nil {
		return true, ""
	}
	absDAGsDir, err := filepath.Abs(a.config.Paths.DAGsDir)
	if err != nil {
		return true, ""
	}
	rel, err := filepath.Rel(absDAGsDir, absSource)
	if err != nil {
		return true, ""
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true, ""
	}
	base := filepath.Base(sourceFile)
	ext := filepath.Ext(base)
	return true, strings.TrimSuffix(base, ext)
}

func fileExists(path string) bool {
	_, err := os.Stat(path) // #nosec G703 -- callers pass paths stored with a run, not request input.
	return err == nil
}

func selectLogFile(node *ir.Node, stream api.Stream) string {
	if stream == api.StreamStderr {
		return node.Stderr
	}
	return node.Stdout
}

func (a *API) refreshBaseSMTP(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (*ir.DAG, error) {
	if dag.BaseConfigWorkspace == nil && !status.Parent.Zero() {
		var attempt dagrun.Attempt
		var err error
		if status.Root.Zero() || status.Parent.ID == status.Root.ID {
			attempt, err = a.dagRunRepository.FindAttempt(ctx, status.Parent)
		} else {
			attempt, err = a.dagRunRepository.FindSubAttempt(ctx, status.Root, status.Parent.ID)
		}
		if err != nil {
			return nil, err
		}
		parent, err := attempt.ReadDAG(ctx)
		if err != nil {
			return nil, err
		}
		parentStatus, err := attempt.ReadStatus(ctx)
		if err != nil {
			return nil, err
		}
		parentCopy := *parent
		parentCopy.LocalDAGs = map[string]*ir.DAG{dag.Name: dag}
		parent, err = a.refreshBaseSMTP(ctx, &parentCopy, parentStatus)
		if err != nil {
			return nil, err
		}
		return parent.LocalDAGs[dag.Name], nil
	}
	return spec.RefreshBaseSMTP(dag,
		spec.WithBaseConfig(a.config.Paths.BaseConfig),
		spec.WithBaseConfigFallback(a.baseConfigFallback...),
		spec.WithWorkspaceBaseConfigDir(a.config.WorkspaceBaseConfigDir()),
	)
}
