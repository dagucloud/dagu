// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	osrt "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// maxRunSortDAGs caps how many matching DAGs the server will read when sorting
// by status or lastRun. The sort key is the latest run of each DAG, which is
// only known after reading every matching DAG, so the set is bounded to keep
// the per-DAG status reads reasonable. Above the cap the list falls back to
// the name sort.
const maxRunSortDAGs = 300

const (
	defaultHistoryLimit = 30
	// upcomingRunsLimit caps the fire times listed in DAG details.
	upcomingRunsLimit = 10
	// coincidenceScanLimit caps the fire times searched for schedules due at
	// the same time. It covers about 41 days of an hourly schedule.
	coincidenceScanLimit = 1000
)

// resolveDAGName returns the DAG name from metadata, or falls back to fileName if metadata lookup fails.
func (a *API) resolveDAGName(ctx context.Context, fileName string) string {
	dag, err := a.dagRepository.GetMetadata(ctx, fileName)
	if err != nil {
		return fileName
	}
	return dag.Name
}

// checkSingletonRunning returns an error if the DAG is already running in singleton mode.
func (a *API) checkSingletonRunning(ctx context.Context, dag *ir.DAG) error {
	alive, err := a.procRepository.CountAliveByDAGName(ctx, dag.ProcGroup(), dag.Name)
	if err != nil {
		return fmt.Errorf("failed to check singleton execution status: %w", err)
	}
	if alive > 0 {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeAlreadyExists,
			Message:    fmt.Sprintf("DAG %s is already running (singleton mode)", dag.Name),
		}
	}
	return nil
}

// checkSingletonQueued returns an error if the DAG is already queued in singleton mode.
func (a *API) checkSingletonQueued(ctx context.Context, dag *ir.DAG) error {
	queued, err := a.queueStore.ListByDAGName(ctx, dag.ProcGroup(), dag.Name)
	if err != nil {
		return fmt.Errorf("failed to check singleton queue status: %w", err)
	}
	if len(queued) > 0 {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeAlreadyExists,
			Message:    fmt.Sprintf("DAG %s is already in queue (singleton mode)", dag.Name),
		}
	}
	return nil
}

// checkNewRun returns a conflict if the DAG is disabled, or if a new run of a
// DAG that sets restart_policy would run next to its active run.
func (a *API) checkNewRun(ctx context.Context, dag *ir.DAG, dagRunID string) error {
	if err := a.dagRunMgr.CheckNewRun(ctx, dag, dagRunID); err != nil {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error(),
		}
	}
	return nil
}

// checkNewRunFromSpec is checkNewRun for dag, a definition sent in a request.
// A definition that sets disabled: true is refused. Otherwise the stored DAG
// of its name decides, as the scheduler follows it, or dag when there is
// none.
func (a *API) checkNewRunFromSpec(ctx context.Context, dag *ir.DAG, dagRunID string) error {
	if !dag.Disabled && a.dagRepository != nil {
		if current, err := a.dagRepository.GetMetadata(ctx, dag.Name); err == nil {
			dag = current
		}
	}
	return a.checkNewRun(ctx, dag, dagRunID)
}

// checkNewRunAfter is checkNewRun for dag, the DAG of a new run that follows
// the run whose saved DAG is prior.
func (a *API) checkNewRunAfter(ctx context.Context, dag, prior *ir.DAG, dagRunID string) error {
	return a.checkNewRun(ctx, a.definitionAfter(ctx, dag, prior), dagRunID)
}

// definitionAfter returns the definition that decides whether dag, the DAG of
// a new run that follows the run whose saved DAG is prior, may start. A dag
// that sets disabled: true, as an edited one may, decides. Otherwise the
// current definition of prior's DAG decides, as the scheduler reads it, or
// dag when that does not load.
func (a *API) definitionAfter(ctx context.Context, dag, prior *ir.DAG) *ir.DAG {
	if dag.Disabled {
		return dag
	}
	current, err := spec.LoadRunMetadata(ctx, prior,
		spec.WithBaseConfig(a.config.Paths.BaseConfig),
		spec.WithBaseConfigFallback(a.baseConfigFallback...),
		spec.WithWorkspaceBaseConfigDir(a.config.WorkspaceBaseConfigDir()),
		spec.WithDAGsDir(a.config.Paths.DAGsDir),
	)
	if err != nil {
		return dag
	}
	return current
}

// ValidateDAGSpec implements api.StrictServerInterface.
func (a *API) ValidateDAGSpec(ctx context.Context, request api.ValidateDAGSpecRequestObject) (api.ValidateDAGSpecResponseObject, error) {
	if request.Body == nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "request body is required",
		}
	}

	name := "validated-dag"
	if request.Body.Name != nil {
		name = *request.Body.Name
	}
	response, dag, err := a.validateDAGSpecData(ctx, name, request.Body.Spec)
	if err != nil {
		return nil, err
	}
	// A DAG with errors can lack the defaults that decide the sandbox.
	if response.Valid {
		response.NewStepSandboxes = a.newStepSandboxes(ctx, dag)
	}
	return response, nil
}

// ValidateDAGSpecData validates the spec of the DAG called name as dagu
// validate does, and returns its canonical form. It refuses some specs that
// the REST API and the web editor save. A rule of Spec 002 "Documents" that
// the stored DAG breaks already gives a warning, as that DAG may be running.
// Only a caller who may write DAGs in the spec's workspace has a spec
// validated.
func (a *API) ValidateDAGSpecData(ctx context.Context, name, source string) (*api.ValidateDAGSpec200JSONResponse, *ir.DAG, error) {
	response, dag, err := a.validateDAGSpecData(ctx, name, source)
	if err != nil {
		return nil, nil, err
	}
	errs, warnings, err := a.validateDocuments(ctx, name, source)
	if err != nil {
		return nil, nil, err
	}
	if len(errs) == 0 && response.Valid {
		errs = a.missingModelConnections(dag)
	}
	if len(errs) > 0 {
		response.Valid = false
		response.Errors = errs.ToStringList()
		response.Issues = buildValidationIssues(errs, nil, nil)
		return response, dag, nil
	}
	if dag != nil && len(dag.Schedule) > 0 && a.isLibraryDAG(ctx, name) {
		warnings = append(warnings, spec.LibraryScheduleWarning)
	}
	for _, warning := range warnings {
		response.Warnings = append(response.Warnings, warning)
		response.Issues = append(response.Issues, api.ValidationIssue{
			Severity: api.ValidationIssueSeverityWarning,
			Source:   api.ValidationIssueSourceWarning,
			Message:  warning,
		})
	}
	return response, dag, nil
}

// validateDocuments checks the documents of source, the next spec of the DAG
// called name. A stored DAG that the caller may not see counts as none.
func (a *API) validateDocuments(ctx context.Context, name, source string) (ir.ErrorList, []string, error) {
	response, err := a.GetDAGSpec(ctx, api.GetDAGSpecRequestObject{FileName: name})
	if apiErr, ok := errors.AsType[*Error](err); errors.Is(err, persis.ErrDAGNotFound) || ok && apiErr.Code == api.ErrorCodeNotFound {
		return spec.ValidateDocuments([]byte(source)), nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	stored, ok := response.(*api.GetDAGSpec200JSONResponse)
	if !ok {
		return nil, nil, fmt.Errorf("unexpected get DAG spec response %T", response)
	}
	errs, warnings := spec.ValidateDocumentsEdit([]byte(stored.Spec), []byte(source), fileutil.TrimYAMLFileExtension(name))
	return errs, warnings, nil
}

// validateDAGSpecData is ValidateDAGSpecData with the rules that a save
// through the REST API enforces.
func (a *API) validateDAGSpecData(ctx context.Context, name, source string) (*api.ValidateDAGSpec200JSONResponse, *ir.DAG, error) {
	// Loading a spec reads the files and the environment it names, as a DAG
	// author does.
	if err := a.requireWorkspaceWrite(ctx, workspaceNameFromSubmittedSpec(source)); err != nil {
		return nil, nil, err
	}
	dag, err := a.dagRepository.LoadSpec(ctx,
		[]byte(source),
		name,
		persis.DAGLoadOptions{AllowBuildErrors: true},
	)

	var errs []string
	if loadErrs, ok := errors.AsType[ir.ErrorList](err); ok {
		errs = loadErrs.ToStringList()
	} else if err != nil {
		return nil, nil, err
	}

	if dag != nil && len(dag.BuildErrors) > 0 {
		errs = append(errs, spec.ErrorMessages([]byte(source), dag.BuildErrors)...)
	}

	details := toDAGDetails(dag)
	a.redactDAGEnvValues(ctx, details)
	a.setIdentityErrorCode(ctx, details)
	if details != nil {
		details.UpcomingRuns, details.ScheduleCoincidences = a.scheduleFires(ctx, name, dag)
		details.UpcomingRunsHold = a.upcomingRunsHold(ctx, name, dag, details.UpcomingRuns)
	}

	notices := a.specValueReferenceNotices(ctx, name, source)
	// These issues depend on the server, not only on the spec.
	serverIssues := a.hostCommandIssues(ctx, dag)
	// Only the connection checks read the document.
	var doc map[string]any
	if a.ConnectionsEnabled() {
		doc = firstDocument([]byte(source))
	}
	serverIssues = append(serverIssues, a.connectionIssues(ctx, dag, doc)...)
	serverIssues = append(serverIssues, a.requiredConnectionIssues(dag)...)
	serverIssues = append(serverIssues, a.oauthBlockIssues(doc)...)

	response := &api.ValidateDAGSpec200JSONResponse{
		Valid:                 len(errs) == 0,
		Dag:                   details,
		Errors:                errs,
		Issues:                append(slices.Clip(buildValidationIssues(err, dag, notices)), serverIssues...),
		ValueReferenceNotices: toAPIValueReferenceNotices(notices),
		ReferenceScope:        buildReferenceScope(dag),
	}
	if dag != nil {
		response.Warnings = slices.Clone(dag.BuildWarnings)
		for _, issue := range serverIssues {
			response.Warnings = append(response.Warnings, issue.Message)
		}
	}
	return response, dag, nil
}

func (a *API) CreateNewDAG(ctx context.Context, request api.CreateNewDAGRequestObject) (api.CreateNewDAGResponseObject, error) {
	if request.Body.Name == "" {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "DAG name must not be empty",
		}
	}

	if err := ir.ValidateDAGName(request.Body.Name); err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}

	var yamlSpec []byte
	var workspaceName string
	if request.Body.Spec != nil && strings.TrimSpace(*request.Body.Spec) != "" {
		if err := a.requireDAGWriteForWorkspace(ctx, workspaceNameFromSubmittedSpec(*request.Body.Spec)); err != nil {
			return nil, err
		}
		dag, err := a.dagRepository.LoadSpec(ctx,
			[]byte(*request.Body.Spec),
			request.Body.Name,
			persis.DAGLoadOptions{},
		)

		if err != nil {
			if verrs, ok := errors.AsType[ir.ErrorList](err); ok {
				return nil, &Error{
					HTTPStatus: http.StatusBadRequest,
					Code:       api.ErrorCodeBadRequest,
					Message:    strings.Join(verrs.ToStringList(), "; "),
				}
			}
			return nil, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		workspaceName = dagWorkspaceName(dag)
		yamlSpec = []byte(*request.Body.Spec)
	} else {
		yamlSpec = []byte(`steps:
  - run: echo hello
`)
	}
	if err := a.requireDAGWriteForWorkspace(ctx, workspaceName); err != nil {
		return nil, err
	}

	if err := a.dagRepository.Create(ctx, request.Body.Name, yamlSpec); err != nil {
		if errors.Is(err, persis.ErrDAGAlreadyExists) {
			return nil, &Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeAlreadyExists,
			}
		}
		if errors.Is(err, persis.ErrDAGNameReserved) {
			return nil, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		return nil, fmt.Errorf("error creating DAG: %w", err)
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_create", map[string]any{"dag_name": request.Body.Name})

	return &api.CreateNewDAG201JSONResponse{
		Name: request.Body.Name,
	}, nil
}

func (a *API) DeleteDAG(ctx context.Context, request api.DeleteDAGRequestObject) (api.DeleteDAGResponseObject, error) {
	if a.dagWritesDisabled.Load() {
		return nil, errDAGWritesDisabled
	}
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireDAGWriteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if err := a.requireLibraryWrite(ctx, request.FileName, dag); err != nil {
		return nil, err
	}
	if err := a.dagRepository.Delete(ctx, request.FileName); err != nil {
		return nil, fmt.Errorf("error deleting DAG: %w", err)
	}

	webhooks, err := a.dagWebhooks(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to delete webhook for deleted DAG", tag.Name(request.FileName), tag.Error(err))
	} else if webhooks != nil {
		webhook, _ := webhooks.GetByDAGName(ctx, request.FileName)
		if err := webhooks.DeleteByDAGName(ctx, request.FileName); err != nil && !errors.Is(err, auth.ErrWebhookNotFound) {
			logger.Warn(ctx, "Failed to delete webhook for deleted DAG",
				tag.Name(request.FileName),
				tag.Error(err),
			)
		} else {
			a.deletePublicWebhookLog(ctx, webhook)
		}
	}

	a.removeDAGPinAfterDelete(ctx, request.FileName)

	a.logAudit(ctx, audit.CategoryDAG, "dag_delete", map[string]any{"dag_name": request.FileName})

	return &api.DeleteDAG204Response{}, nil
}

func (a *API) GetDAGSpec(ctx context.Context, request api.GetDAGSpecRequestObject) (api.GetDAGSpecResponseObject, error) {
	yamlSpec, err := a.dagRepository.GetSpec(ctx, request.FileName)
	if err != nil {
		return nil, err
	}

	loadOpts := []spec.LoadOption{
		spec.WithName(request.FileName),
		spec.WithAllowBuildErrors(),
		spec.WithoutEval(),
		spec.WithWorkspaceBaseConfigDir(a.config.WorkspaceBaseConfigDir()),
		spec.WithCalendars(a.calendarSource()),
	}
	loadOpts = append(loadOpts, a.dagsDirLoadOptions()...)
	if a.config.Paths.BaseConfig != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfig(a.config.Paths.BaseConfig))
	}
	loadOpts = append(loadOpts, spec.WithBaseConfigFallback(a.baseConfigFallback...))

	loadResult, err := spec.LoadYAMLWithResult(ctx, []byte(yamlSpec), loadOpts...)
	var dag *ir.DAG
	valueReferenceNotices := []api.ValueReferenceNotice{}
	if loadResult != nil {
		dag = loadResult.DAG
		valueReferenceNotices = toAPIValueReferenceNotices(loadResult.ValueReferenceNotices)
	}
	var errs []string

	if loadErrs, ok := errors.AsType[ir.ErrorList](err); ok {
		errs = loadErrs.ToStringList()
	} else if err != nil {
		return nil, err
	}

	if dag == nil {
		dag = &ir.DAG{
			Name: request.FileName,
		}
		if err != nil {
			errs = append(errs, err.Error())
		}
	} else {
		errs = append(errs, spec.ErrorMessages([]byte(yamlSpec), dag.BuildErrors)...)
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	details := toDAGDetails(dag)
	a.redactDAGEnvValues(ctx, details)
	a.setIdentityErrorCode(ctx, details)
	if details != nil {
		projectionDAG := dag
		if dag != nil {
			projectionDAG = &ir.DAG{
				Name:     a.resolveDAGName(ctx, request.FileName),
				Schedule: dag.Schedule,
				Disabled: dag.Disabled,
			}
		}
		details.NextRun = a.projectNextRun(ctx, projectionDAG)
		details.UpcomingRuns, details.ScheduleCoincidences = a.scheduleFires(ctx, request.FileName, dag)
		details.UpcomingRunsHold = a.upcomingRunsHold(ctx, request.FileName, dag, details.UpcomingRuns)
	}

	return &api.GetDAGSpec200JSONResponse{
		Dag:                   details,
		Spec:                  yamlSpec,
		Sha256:                specSHA256(yamlSpec),
		Errors:                errs,
		Warnings:              dag.BuildWarnings,
		ValueReferenceNotices: valueReferenceNotices,
		ReferenceScope:        a.readableReferenceScope(ctx, buildReferenceScope(dag)),
	}, nil
}

func toAPIValueReferenceNotices(notices []cmnvalue.ValueReferenceNotice) []api.ValueReferenceNotice {
	out := make([]api.ValueReferenceNotice, 0, len(notices))
	for _, notice := range notices {
		apiNotice := api.ValueReferenceNotice{
			Message: notice.Message,
		}
		class := api.ValueReferenceNoticeClass(notice.Class)
		apiNotice.Class = &class
		if notice.Reason != "" {
			reason := api.ValueReferenceNoticeReason(notice.Reason)
			apiNotice.Reason = &reason
		}
		if notice.FieldPath != "" {
			apiNotice.FieldPath = ptrOf(notice.FieldPath)
		}
		if notice.Token != "" {
			apiNotice.Token = ptrOf(notice.Token)
		}
		out = append(out, apiNotice)
	}
	return out
}

func (a *API) UpdateDAGSpec(ctx context.Context, request api.UpdateDAGSpecRequestObject) (api.UpdateDAGSpecResponseObject, error) {
	if a.dagWritesDisabled.Load() {
		return nil, errDAGWritesDisabled
	}
	currentDAG, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, err
	}
	if err := a.requireDAGEdit(ctx, request.FileName, currentDAG); err != nil {
		return nil, err
	}
	expected := request.Body.ExpectedSha256
	if expected != nil {
		current, err := a.dagRepository.GetSpec(ctx, request.FileName)
		if err != nil {
			return nil, err
		}
		if actual := specSHA256(current); actual != *expected {
			return specConflict(request.FileName, *expected, actual), nil
		}
	}
	nextDAG, err := a.dagRepository.LoadSpec(ctx,
		[]byte(request.Body.Spec),
		string(request.FileName),
		persis.DAGLoadOptions{AllowBuildErrors: true},
	)
	if err != nil {
		return nil, err
	}
	if nextDAG != nil {
		if err := a.requireDAGWriteForWorkspace(ctx, dagWorkspaceName(nextDAG)); err != nil {
			return nil, err
		}
	}

	if expected != nil {
		// The check above answers early; this one holds against a write that
		// lands after it.
		err = a.dagRepository.UpdateSpecIfMatch(ctx, request.FileName, *expected, []byte(request.Body.Spec))
	} else {
		err = a.dagRepository.UpdateSpec(ctx, request.FileName, []byte(request.Body.Spec))
	}
	if errors.Is(err, persis.ErrConflict) {
		current, readErr := a.dagRepository.GetSpec(ctx, request.FileName)
		if readErr != nil {
			return nil, readErr
		}
		return specConflict(request.FileName, *expected, specSHA256(current)), nil
	}

	var errs []string

	if err != nil {
		// Decode only the submitted spec, since validation also reads the base config.
		if _, decodeErr := spec.Documents([]byte(request.Body.Spec)); decodeErr != nil {
			return nil, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    decodeErr.Error(),
			}
		}
		if loadErrs, ok := errors.AsType[ir.ErrorList](err); ok {
			errs = loadErrs.ToStringList()
		} else {
			return nil, err
		}
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_update", map[string]any{"dag_name": request.FileName})
	a.notifyDAGMutation(request.FileName)

	written := request.Body.Spec
	if len(errs) > 0 {
		// The repository rejected the spec, so the file still holds the old bytes.
		current, err := a.dagRepository.GetSpec(ctx, request.FileName)
		if err != nil {
			return nil, err
		}
		written = current
	}
	return api.UpdateDAGSpec200JSONResponse{
		Errors: errs,
		Sha256: specSHA256(written),
	}, nil
}

// requireDAGEdit allows a change to the definition of dag, the DAG called
// name: DAG write permission in its workspace, which a read-only Git sync
// blocks, and an admin for a library DAG.
func (a *API) requireDAGEdit(ctx context.Context, name string, dag *ir.DAG) error {
	if err := a.requireDAGWriteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return err
	}
	return a.requireLibraryWrite(ctx, name, dag)
}

// specConflict answers a save of a spec that changed since the client read it.
func specConflict(fileName, expected, actual string) api.UpdateDAGSpec409JSONResponse {
	return api.UpdateDAGSpec409JSONResponse{
		Code:    api.ErrorCodeConflict,
		Message: fmt.Sprintf("DAG %s changed since it was read: expected sha256 %s, current sha256 %s", fileName, expected, actual),
	}
}

// specSHA256 returns the lowercase hex SHA-256 of the spec bytes.
func specSHA256(spec string) string {
	sum := sha256.Sum256([]byte(spec))
	return hex.EncodeToString(sum[:])
}

func (a *API) RenameDAG(ctx context.Context, request api.RenameDAGRequestObject) (api.RenameDAGResponseObject, error) {
	if a.dagWritesDisabled.Load() {
		return nil, errDAGWritesDisabled
	}
	if err := ir.ValidateDAGName(request.Body.NewFileName); err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	// Checked before anything moves; the store refuses the name as well.
	if err := persis.ValidateNewDAGName(request.Body.NewFileName); err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}

	dag, err := a.dagRepository.GetMetadata(ctx, request.FileName)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireDAGWriteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if err := a.requireLibraryWrite(ctx, request.FileName, dag); err != nil {
		return nil, err
	}

	dagStatus, err := a.dagRunMgr.GetLatestStatus(ctx, dag)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}

	if dagStatus.Status == ir.Running {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeNotRunning,
			Message:    "DAG is running",
		}
	}

	if err := a.dagRepository.Rename(ctx, request.FileName, request.Body.NewFileName); err != nil {
		if errors.Is(err, auth.ErrWebhookAlreadyExists) {
			return nil, &Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeAlreadyExists,
				Message:    fmt.Sprintf("a webhook for DAG %s already exists; delete it before renaming", request.Body.NewFileName),
			}
		}
		return nil, fmt.Errorf("failed to move DAG: %w", err)
	}

	a.logAudit(ctx, audit.CategoryDAG, "dag_rename", map[string]any{
		"old_name": request.FileName,
		"new_name": request.Body.NewFileName,
	})

	return api.RenameDAG200Response{}, nil
}

func (a *API) GetDAGDAGRunHistory(ctx context.Context, request api.GetDAGDAGRunHistoryRequestObject) (api.GetDAGDAGRunHistoryResponseObject, error) {
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	dagName := a.resolveDAGName(ctx, request.FileName)
	limit := defaultHistoryLimit
	if request.Params.Limit != nil {
		limit = *request.Params.Limit
	}
	response, err := a.buildDAGRunHistoryResponse(ctx, dag, dagName, persis.RecentStatusesPageOptions{
		Limit:            limit,
		Cursor:           valueOf(request.Params.Cursor),
		IncludeEphemeral: valueOf(request.Params.IncludeEphemeral),
		ExcludeBackfill:  !valueOf(request.Params.IncludeBackfill),
	})
	if err != nil {
		if apiErr := dagRunListBadRequest(err); apiErr != nil {
			return nil, apiErr
		}
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    err.Error(),
		}
	}
	return response, nil
}

func (a *API) buildDAGRunHistoryResponse(
	ctx context.Context,
	dag *ir.DAG,
	dagName string,
	options persis.RecentStatusesPageOptions,
) (api.GetDAGDAGRunHistory200JSONResponse, error) {
	page, err := a.dagRunRepository.RecentStatusesPage(ctx, dagName, options)
	if err != nil {
		return api.GetDAGDAGRunHistory200JSONResponse{}, fmt.Errorf("list recent DAG runs for %s: %w", dagName, err)
	}

	recentHistory := make([]ir.DAGRunStatus, 0, len(page.Items))
	dagRuns := make([]api.DAGRunDetails, 0, len(page.Items))
	for _, status := range page.Items {
		recentHistory = append(recentHistory, *status)
		// History rows leave out the counts of node runs, which cost a file
		// read per step with nodes in each row. Run details carry them.
		details := toDAGRunDetails(*status, toNode)
		a.resolveHumanTaskResumePending(ctx, dag, nil, status, &details)
		dagRuns = append(dagRuns, details)
	}

	response := api.GetDAGDAGRunHistory200JSONResponse{
		DagRuns:  dagRuns,
		GridData: a.readHistoryData(ctx, dag, recentHistory),
	}
	if page.NextCursor != "" {
		response.NextCursor = &page.NextCursor
	}
	return response, nil
}

func (a *API) GetDAGDetails(ctx context.Context, request api.GetDAGDetailsRequestObject) (api.GetDAGDetailsResponseObject, error) {
	resp, err := a.getDAGDetailsData(ctx, request.FileName)
	if err != nil {
		if apiErr, ok := errors.AsType[*Error](err); ok {
			return nil, apiErr
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, persis.ErrDAGNotFound) {
			return nil, &Error{
				HTTPStatus: http.StatusNotFound,
				Code:       api.ErrorCodeNotFound,
				Message:    err.Error(),
			}
		}
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    err.Error(),
		}
	}
	// The live feed leaves the backfill out: reading it reads the run of
	// every slot the backfill has queued.
	latest, err := a.latestBackfill(ctx, request.FileName)
	if err != nil {
		logger.Warn(ctx, "Failed to read the latest backfill of a DAG", slog.String("dagFile", request.FileName), tag.Error(err))
	}
	resp.LatestBackfill = latest
	return resp, nil
}

// getDAGDetailsData returns DAG details data. Used by both HTTP handler and SSE fetcher.
func (a *API) getDAGDetailsData(ctx context.Context, fileName string) (api.GetDAGDetails200JSONResponse, error) {
	dag, err := a.dagRepository.GetDetails(ctx, fileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return api.GetDAGDetails200JSONResponse{}, fmt.Errorf("failed to load DAG %s: %w", fileName, err)
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return api.GetDAGDetails200JSONResponse{}, err
	}

	dagStatus, err := a.dagRunMgr.GetLatestStatus(ctx, dag)
	if err != nil && !errors.Is(err, dagrun.ErrNoStatusData) {
		return api.GetDAGDetails200JSONResponse{}, fmt.Errorf("failed to get latest status for DAG %s", fileName)
	}
	// If ErrNoStatusData, dagStatus will be zero-value (empty), which is fine for DAGs with no runs

	// Get the raw spec YAML for SSE updates
	yamlSpec, err := a.dagRepository.GetSpec(ctx, fileName)
	if err != nil {
		// Continue even if spec fetch fails - it's optional for SSE
		yamlSpec = ""
	}

	details := toDAGDetails(dag)
	a.redactDAGEnvValues(ctx, details)
	if details != nil {
		details.NextRun = a.projectNextRun(ctx, dag)
		details.UpcomingRuns, details.ScheduleCoincidences = a.scheduleFires(ctx, fileName, dag)
		details.UpcomingRunsHold = a.upcomingRunsHold(ctx, fileName, dag, details.UpcomingRuns)
		details.RecentFires = a.recentFires(ctx, fileName, dag)
	}

	localDAGs := make([]api.LocalDag, 0, len(dag.LocalDAGs))
	ofFile := []*api.DAGDetails{details}
	for _, localDAG := range dag.LocalDAGs {
		local := toLocalDAG(localDAG)
		a.redactDAGEnvValues(ctx, local.Dag)
		localDAGs = append(localDAGs, local)
		ofFile = append(ofFile, local.Dag)
	}
	a.setIdentityErrorCode(ctx, ofFile...)

	sort.Slice(localDAGs, func(i, j int) bool {
		return localDAGs[i].Name < localDAGs[j].Name
	})
	suspended, err := a.dagRepository.IsSuspended(ctx, fileName)
	if err != nil {
		return api.GetDAGDetails200JSONResponse{}, fmt.Errorf("failed to read suspension state for DAG %s: %w", fileName, err)
	}

	latestRun := ToDAGRunDetails(dagStatus)
	a.resolveHumanTaskResumePending(ctx, dag, nil, &dagStatus, &latestRun)

	return api.GetDAGDetails200JSONResponse{
		Dag:            details,
		LatestDAGRun:   latestRun,
		Suspended:      suspended,
		Pinned:         a.isDAGPinned(ctx, fileName),
		LocalDags:      localDAGs,
		Errors:         extractBuildErrors(dag.BuildErrors),
		Warnings:       dag.BuildWarnings,
		Spec:           &yamlSpec,
		EditorHints:    a.buildDAGEditorHints(ctx, dag, fileName),
		SandboxSignIns: len(a.signInUses(dag)) > 0,
	}, nil
}

// redactDAGEnvValues hides env values from callers below developer. A DAG's
// env includes the env of the global base config, which only developers and
// above may read.
func (a *API) redactDAGEnvValues(ctx context.Context, details *api.DAGDetails) {
	if details == nil || details.Env == nil || a.requireDeveloperInScope(ctx) == nil {
		return
	}
	redacted := maskEnvValues(*details.Env)
	details.Env = &redacted
}

// readableReferenceScope returns scope without const values below the
// developer role: a DAG inherits the consts of the global base config, which
// only developers and above may read.
func (a *API) readableReferenceScope(ctx context.Context, scope *api.ReferenceScope) *api.ReferenceScope {
	if scope == nil || a.requireDeveloperInScope(ctx) == nil {
		return scope
	}
	for i := range scope.Consts {
		scope.Consts[i].DefaultValue = nil
	}
	return scope
}

// maskEnvValues returns env with each value replaced by the mask.
func maskEnvValues(env []string) []string {
	masked := make([]string, len(env))
	for i, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		masked[i] = name + "=" + config.MaskedValue
	}
	return masked
}

func (a *API) buildDAGEditorHints(ctx context.Context, dag *ir.DAG, fileName string) *api.DAGEditorHints {
	baseConfigData := dag.BaseConfigData
	if len(baseConfigData) == 0 && a.config.Paths.BaseConfig != "" {
		raw, err := os.ReadFile(a.config.Paths.BaseConfig) //nolint:gosec
		switch {
		case err == nil:
			baseConfigData = raw
		case errors.Is(err, os.ErrNotExist):
			// No base config is a valid state.
		default:
			logger.Warn(ctx, "Failed to read base config for DAG editor hints",
				slog.String("dagFile", fileName),
				tag.Error(err),
			)
			return nil
		}
	}

	legacyDefinitionHints, err := spec.InheritedLegacyDefinitionEditorHints(baseConfigData)
	if err != nil {
		logger.Warn(ctx, "Failed to build inherited custom editor hints",
			slog.String("dagFile", fileName),
			tag.Error(err),
		)
		return nil
	}
	actionHints, err := spec.InheritedCustomActionEditorHints(baseConfigData)
	if err != nil {
		logger.Warn(ctx, "Failed to build inherited custom editor hints",
			slog.String("dagFile", fileName),
			tag.Error(err),
		)
		return nil
	}
	if len(legacyDefinitionHints) == 0 && len(actionHints) == 0 {
		return nil
	}

	editorLegacyDefinitionHints := make([]api.InheritedLegacyDefinitionHint, 0, len(legacyDefinitionHints))
	for _, hint := range legacyDefinitionHints {
		apiHint := api.InheritedLegacyDefinitionHint{
			InputSchema: hint.InputSchema,
			Name:        hint.Name,
			TargetType:  hint.TargetType,
		}
		if len(hint.OutputSchema) > 0 {
			outputSchema := hint.OutputSchema
			apiHint.OutputSchema = &outputSchema
		}
		if hint.Description != "" {
			desc := hint.Description
			apiHint.Description = &desc
		}
		editorLegacyDefinitionHints = append(editorLegacyDefinitionHints, apiHint)
	}

	editorActionHints := make([]api.InheritedCustomActionHint, 0, len(actionHints))
	for _, hint := range actionHints {
		apiHint := api.InheritedCustomActionHint{
			InputSchema: hint.InputSchema,
			Name:        hint.Name,
		}
		if len(hint.OutputSchema) > 0 {
			outputSchema := hint.OutputSchema
			apiHint.OutputSchema = &outputSchema
		}
		if hint.Description != "" {
			desc := hint.Description
			apiHint.Description = &desc
		}
		editorActionHints = append(editorActionHints, apiHint)
	}

	return &api.DAGEditorHints{
		InheritedCustomActions:     &editorActionHints,
		InheritedLegacyDefinitions: editorLegacyDefinitionHints,
	}
}

// extractBuildErrors converts a slice of errors to a slice of strings.
func extractBuildErrors(errs []error) []string {
	result := make([]string, 0, len(errs))
	for _, e := range errs {
		result = append(result, e.Error())
	}
	return result
}

func (a *API) readHistoryData(_ context.Context, dag *ir.DAG, statusList []ir.DAGRunStatus) []api.DAGGridItem {
	statusLen := len(statusList)
	nodeData := make(map[string][]ir.NodeStatus)
	handlerData := make(map[string][]ir.NodeStatus)
	originalIndex := make(map[string]int)
	nextOriginalIndex := 0

	addStatus := func(data map[string][]ir.NodeStatus, idx int, name string, status ir.NodeStatus) {
		if _, exists := data[name]; !exists {
			data[name] = make([]ir.NodeStatus, statusLen)
		}
		data[name][idx] = status
	}

	for idx, st := range statusList {
		for _, node := range st.Nodes {
			if _, ok := originalIndex[node.Step.Name]; !ok {
				originalIndex[node.Step.Name] = nextOriginalIndex
				nextOriginalIndex++
			}
			addStatus(nodeData, idx, node.Step.Name, node.Status)
		}
		// Key handlers by their type (onSuccess, onFailure, etc.) not step name
		// to ensure consistent lookup later
		handlerPairs := []struct {
			handlerType ir.HandlerType
			node        *ir.Node
		}{
			{ir.HandlerOnInit, st.OnInit},
			{ir.HandlerOnWait, st.OnWait},
			{ir.HandlerOnSuccess, st.OnSuccess},
			{ir.HandlerOnFailure, st.OnFailure},
			{ir.HandlerOnAbort, st.OnAbort},
			{ir.HandlerOnExit, st.OnExit},
		}
		for _, h := range handlerPairs {
			if h.node != nil {
				if _, ok := originalIndex[h.handlerType.String()]; !ok {
					originalIndex[h.handlerType.String()] = nextOriginalIndex
					nextOriginalIndex++
				}
				addStatus(handlerData, idx, h.handlerType.String(), h.node.Status)
			}
		}
	}

	toHistory := func(statuses []ir.NodeStatus) []api.NodeStatus {
		history := make([]api.NodeStatus, len(statuses))
		for i, s := range statuses {
			history[i] = api.NodeStatus(s)
		}
		return history
	}

	grid := make([]api.DAGGridItem, 0, len(nodeData)+len(handlerData))
	for name, statuses := range nodeData {
		grid = append(grid, api.DAGGridItem{Name: name, History: toHistory(statuses)})
	}

	var stepIndex map[string]int
	if dag != nil {
		stepIndex = make(map[string]int)
		if dag.Type == ir.TypeGraph {
			if len(dag.BuildErrors) > 0 {
				for i, step := range dag.Steps {
					stepIndex[step.Name] = i
				}
			} else {
				inDegree := make(map[string]int)
				adj := make(map[string][]string)

				for _, step := range dag.Steps {
					inDegree[step.Name] = 0
				}
				for _, step := range dag.Steps {
					for _, dep := range step.AllDepends() {
						adj[dep] = append(adj[dep], step.Name)
						inDegree[step.Name]++
					}
				}

				var queue []string
				for _, step := range dag.Steps {
					if inDegree[step.Name] == 0 {
						queue = append(queue, step.Name)
					}
				}

				origIdx := make(map[string]int)
				for i, s := range dag.Steps {
					origIdx[s.Name] = i
				}

				var topoOrder []string
				for len(queue) > 0 {
					sort.Slice(queue, func(i, j int) bool {
						return origIdx[queue[i]] < origIdx[queue[j]]
					})
					u := queue[0]
					queue = queue[1:]
					topoOrder = append(topoOrder, u)

					for _, v := range adj[u] {
						inDegree[v]--
						if inDegree[v] == 0 {
							queue = append(queue, v)
						}
					}
				}

				for i, name := range topoOrder {
					stepIndex[name] = i
				}

				// Assign any unreached steps an index offset
				offset := len(topoOrder)
				for i, s := range dag.Steps {
					if _, ok := stepIndex[s.Name]; !ok {
						stepIndex[s.Name] = offset + i
					}
				}
			}
		} else {
			for i, step := range dag.Steps {
				stepIndex[step.Name] = i
			}
		}
	}

	sort.Slice(grid, func(i, j int) bool {
		if stepIndex != nil {
			idxI, okI := stepIndex[grid[i].Name]
			idxJ, okJ := stepIndex[grid[j].Name]
			if okI && okJ {
				return idxI < idxJ
			}
			if okI {
				return true
			}
			if okJ {
				return false
			}
		}

		origI, okOrigI := originalIndex[grid[i].Name]
		origJ, okOrigJ := originalIndex[grid[j].Name]
		if okOrigI && okOrigJ {
			return origI < origJ
		}
		if okOrigI {
			return true
		}
		if okOrigJ {
			return false
		}
		return grid[i].Name < grid[j].Name
	})

	for _, handlerType := range []ir.HandlerType{
		ir.HandlerOnInit, ir.HandlerOnWait, ir.HandlerOnSuccess,
		ir.HandlerOnFailure, ir.HandlerOnAbort, ir.HandlerOnExit,
	} {
		if statuses, ok := handlerData[handlerType.String()]; ok {
			grid = append(grid, api.DAGGridItem{Name: handlerType.String(), History: toHistory(statuses)})
		}
	}

	return grid
}

func (a *API) ListDAGs(ctx context.Context, request api.ListDAGsRequestObject) (api.ListDAGsResponseObject, error) {
	sortField := a.config.UI.DAGs.SortField
	if sortField == "" {
		sortField = "name"
	}
	if request.Params.Sort != nil {
		sortField = string(*request.Params.Sort)
	}

	sortOrder := a.config.UI.DAGs.SortOrder
	if sortOrder == "" {
		sortOrder = "asc"
	}
	if request.Params.Order != nil {
		sortOrder = string(*request.Params.Order)
	}

	labelsParam, err := queryLabelsParam(request.Params.Labels, request.Params.Tags)
	if err != nil {
		return nil, err
	}
	pg := pagination.NewPaginator(valueOf(request.Params.Page), valueOf(request.Params.PerPage))
	labels, err := parseCommaSeparatedLabels(labelsParam)
	if err != nil {
		return nil, err
	}
	workspaceFilter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	resp, err := a.listDAGsDataWithSearchPaths(ctx, persis.DAGListOptions{
		Paginator:       &pg,
		Name:            valueOf(request.Params.Name),
		Labels:          labels,
		ActiveOnly:      valueOf(request.Params.Active),
		Sort:            sortField,
		Order:           sortOrder,
		WorkspaceFilter: workspaceFilter,
	}, dagListSource{pinnedFirst: true})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (a *API) GetAllDAGLabels(ctx context.Context, request api.GetAllDAGLabelsRequestObject) (api.GetAllDAGLabelsResponseObject, error) {
	if filter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace); err != nil {
		return nil, err
	} else if filter != nil {
		pg := pagination.NewPaginator(1, int(^uint(0)>>1))
		result, errs, err := a.dagRepository.List(ctx, persis.DAGListOptions{
			Paginator:       &pg,
			WorkspaceFilter: filter,
		})
		if err != nil {
			return nil, fmt.Errorf("error getting labels: %w", err)
		}
		seen := make(map[string]struct{})
		labels := make([]string, 0)
		for _, dag := range result.Items {
			for _, label := range dag.Labels.Strings() {
				if _, ok := seen[label]; ok {
					continue
				}
				seen[label] = struct{}{}
				labels = append(labels, label)
			}
		}
		sort.Strings(labels)
		return &api.GetAllDAGLabels200JSONResponse{
			Labels: labels,
			Errors: errs,
		}, nil
	}
	labels, errs, err := a.dagRepository.LabelList(ctx)
	if err != nil {
		return nil, fmt.Errorf("error getting labels: %w", err)
	}
	return &api.GetAllDAGLabels200JSONResponse{
		Labels: labels,
		Errors: errs,
	}, nil
}

func (a *API) GetAllDAGTags(ctx context.Context, request api.GetAllDAGTagsRequestObject) (api.GetAllDAGTagsResponseObject, error) {
	if filter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace); err != nil {
		return nil, err
	} else if filter != nil {
		pg := pagination.NewPaginator(1, int(^uint(0)>>1))
		result, errs, err := a.dagRepository.List(ctx, persis.DAGListOptions{
			Paginator:       &pg,
			WorkspaceFilter: filter,
		})
		if err != nil {
			return nil, fmt.Errorf("error getting labels: %w", err)
		}
		seen := make(map[string]struct{})
		labels := make([]string, 0)
		for _, dag := range result.Items {
			for _, label := range dag.Labels.Strings() {
				if _, ok := seen[label]; ok {
					continue
				}
				seen[label] = struct{}{}
				labels = append(labels, label)
			}
		}
		sort.Strings(labels)
		return &api.GetAllDAGTags200JSONResponse{
			Tags:   labels,
			Errors: errs,
		}, nil
	}
	labels, errs, err := a.dagRepository.LabelList(ctx)
	if err != nil {
		return nil, fmt.Errorf("error getting labels: %w", err)
	}
	return &api.GetAllDAGTags200JSONResponse{
		Tags:   labels,
		Errors: errs,
	}, nil
}

func (a *API) GetDAGDAGRunDetails(ctx context.Context, request api.GetDAGDAGRunDetailsRequestObject) (api.GetDAGDAGRunDetailsResponseObject, error) {
	dagFileName := request.FileName
	dagRunId := request.DagRunId

	// Try to get metadata first
	dag, err := a.dagRepository.GetMetadata(ctx, dagFileName)
	if err != nil {
		// For DAGs with errors, try to load with AllowBuildErrors
		dag, err = a.dagRepository.GetDetails(ctx, dagFileName, persis.DAGLoadOptions{AllowBuildErrors: true})
		if err != nil {
			return nil, &Error{
				HTTPStatus: http.StatusNotFound,
				Code:       api.ErrorCodeNotFound,
				Message:    fmt.Sprintf("DAG %s not found", dagFileName),
			}
		}
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	if dagRunId == "latest" {
		attempt, err := a.findRunAttempt(ctx, dag.Name, dagRunId)
		if err != nil {
			return nil, dagRunLookupError(fmt.Errorf("error getting latest attempt: %w", err),
				"no dag-runs found for DAG %s", dag.Name)
		}

		latestStatus, err := a.dagRunMgr.GetLatestStatus(ctx, dag)
		if err != nil {
			return nil, fmt.Errorf("error getting latest status: %w", err)
		}
		latestStatusPtr := a.repairStaleRunOnRead(ctx, &latestStatus, attempt.ID())
		if latestStatusPtr != nil {
			latestStatus = *latestStatusPtr
		}
		return &api.GetDAGDAGRunDetails200JSONResponse{
			DagRun: a.toDAGRunDetailsWithSpecSource(ctx, attempt, latestStatus),
		}, nil
	}

	attempt, err := a.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, dagRunId))
	if err != nil {
		return nil, dagRunLookupError(fmt.Errorf("error getting DAG run attempt: %w", err),
			"DAG run %s not found", dagRunId)
	}

	dagStatus, err := a.dagRunMgr.GetCurrentStatus(ctx, dag, dagRunId)
	if err != nil {
		return nil, dagRunLookupError(fmt.Errorf("error getting status by dag-run ID: %w", err),
			"DAG run %s not found", dagRunId)
	}

	dagStatus = a.repairStaleRunOnRead(ctx, dagStatus, attempt.ID())

	return &api.GetDAGDAGRunDetails200JSONResponse{
		DagRun: a.toDAGRunDetailsWithSpecSource(ctx, attempt, *dagStatus),
	}, nil
}

func (a *API) ExecuteDAG(ctx context.Context, request api.ExecuteDAGRequestObject) (api.ExecuteDAGResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if dag, err = a.libraryDAGByLink(ctx, request.FileName, dag); err != nil {
		return nil, err
	}
	if err := a.checkNamespaceDAGRun(ctx, request.FileName, dag); err != nil {
		return nil, err
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}

	if request.Body == nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "request body is required",
		}
	}

	selection, err := selectedStepsFromBody(request.Body.Steps, request.Body.OutputsFromRunId, request.Body.OutputsFromRuns, request.Body.Outputs, request.Body.OutputsSources, request.Body.Ephemeral, request.Body.ReuseFrom, request.Body.AllowChangedSteps)
	if err != nil {
		return nil, err
	}

	dagRunId := valueOf(request.Body.DagRunId)
	params := valueOf(request.Body.Params)
	singleton := valueOf(request.Body.Singleton)
	nameOverride := strings.TrimSpace(valueOf(request.Body.DagName))

	if err := validateDAGRunID(dagRunId); err != nil {
		return nil, err
	}

	if nameOverride != "" && inLibraryScope(ctx) {
		return nil, errLibraryRename(request.FileName)
	}
	if nameOverride != "" {
		if err := ir.ValidateDAGName(nameOverride); err != nil {
			return nil, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		dag.Name = nameOverride
	}
	workerSelector, err := applyWorkerSelectorOverride(dag, request.Body.WorkerSelector)
	if err != nil {
		return nil, err
	}
	targetNodes, err := a.checkTargetNodes(ctx, dag, valueOf(request.Body.TargetNodes))
	if err != nil {
		return nil, err
	}
	if err := a.checkLibraryStart(ctx, request.FileName, dag, targetNodes); err != nil {
		return nil, err
	}

	if dagRunId == "" {
		var err error
		dagRunId, err = ir.NewDAGRunID()
		if err != nil {
			return nil, fmt.Errorf("error generating dag-run ID: %w", err)
		}
	}

	if err := a.checkNewRun(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	if err := a.ensureDAGRunIDUnique(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	labels, err := extractLabelsParam(request.Body.Labels, request.Body.Tags)
	if err != nil {
		return nil, err
	}
	profileName, err := a.runProfileForDAG(ctx, request.FileName, dagWorkspaceName(dag), request.Body.Profile)
	if err != nil {
		return nil, err
	}
	slot, err := a.resolveRequestedSlot(dag, profileName, request.Body.ScheduleTime)
	if err != nil {
		return nil, err
	}
	if err := a.checkDates(dag, profileName, slot); err != nil {
		return nil, err
	}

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
			workerSelector: workerSelector,
			slot:           slot,
		}); err != nil {
			return nil, err
		}
	} else if _, err := a.startDAGRun(ctx, dag, manualStart{
		params:         params,
		dagRunID:       dagRunId,
		nameOverride:   nameOverride,
		labels:         labels,
		profileName:    profileName,
		noReuse:        valueOf(request.Body.NoReuse),
		singleton:      singleton,
		workerSelector: workerSelector,
		targetNodes:    targetNodes,
		slot:           slot,
	}); err != nil {
		return nil, fmt.Errorf("error starting dag-run: %w", err)
	}

	detailsMap := map[string]any{
		"dag_name":   request.FileName,
		"dag_run_id": dagRunId,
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
	if slot != nil {
		detailsMap["schedule_time"] = slot.scheduleTime
	}
	addSelectedStepsAudit(detailsMap, selection, consented)
	a.logAudit(ctx, audit.CategoryDAG, "dag_execute", detailsMap)

	scheduleTime, warnings := slot.slotResponse()
	return api.ExecuteDAG200JSONResponse{
		DagRunId:     dagRunId,
		ScheduleTime: scheduleTime,
		Warnings:     warnings,
	}, nil
}

// ExecuteDAGSync executes a DAG and waits for completion before returning.
// It returns the full DAGRunDetails including all node statuses.
func (a *API) ExecuteDAGSync(ctx context.Context, request api.ExecuteDAGSyncRequestObject) (api.ExecuteDAGSyncResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}

	if request.Body == nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "request body is required",
		}
	}

	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.checkNamespaceDAGRun(ctx, request.FileName, dag); err != nil {
		return nil, err
	}

	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	dagRunId := valueOf(request.Body.DagRunId)
	params := valueOf(request.Body.Params)
	singleton := valueOf(request.Body.Singleton)
	nameOverride := strings.TrimSpace(valueOf(request.Body.DagName))
	timeout := request.Body.Timeout

	if err := validateDAGRunID(dagRunId); err != nil {
		return nil, err
	}

	if nameOverride != "" {
		if err := ir.ValidateDAGName(nameOverride); err != nil {
			return nil, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		dag.Name = nameOverride
	}
	workerSelector, err := applyWorkerSelectorOverride(dag, request.Body.WorkerSelector)
	if err != nil {
		return nil, err
	}
	targetNodes, err := a.checkTargetNodes(ctx, dag, valueOf(request.Body.TargetNodes))
	if err != nil {
		return nil, err
	}

	if dagRunId == "" {
		var err error
		dagRunId, err = ir.NewDAGRunID()
		if err != nil {
			return nil, fmt.Errorf("error generating dag-run ID: %w", err)
		}
	}

	if err := a.checkNewRun(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	if err := a.ensureDAGRunIDUnique(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	labels, err := extractLabelsParam(request.Body.Labels, request.Body.Tags)
	if err != nil {
		return nil, err
	}
	profileName, err := a.runProfileForDAG(ctx, request.FileName, dagWorkspaceName(dag), request.Body.Profile)
	if err != nil {
		return nil, err
	}

	if _, err := a.startDAGRun(ctx, dag, manualStart{
		params:         params,
		dagRunID:       dagRunId,
		nameOverride:   nameOverride,
		labels:         labels,
		profileName:    profileName,
		noReuse:        valueOf(request.Body.NoReuse),
		singleton:      singleton,
		workerSelector: workerSelector,
		targetNodes:    targetNodes,
	}); err != nil {
		return nil, fmt.Errorf("error starting dag-run: %w", err)
	}

	detailsMap := map[string]any{
		"dag_name":   request.FileName,
		"dag_run_id": dagRunId,
		"timeout":    timeout,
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
	a.logAudit(ctx, audit.CategoryDAG, "dag_execute_sync", detailsMap)

	dagStatus, err := a.waitForDAGCompletion(ctx, dag, dagRunId, timeout)
	if err != nil {
		// Check if it's a timeout error
		if errors.Is(err, context.DeadlineExceeded) {
			return api.ExecuteDAGSync408JSONResponse{
				Code:     api.ErrorCodeTimeout,
				Message:  fmt.Sprintf("timeout waiting for DAG %s to complete after %d seconds; DAG run continues in background", dag.Name, timeout),
				DagRunId: dagRunId,
			}, nil
		}
		return nil, err
	}

	dagRunDetails := ToDAGRunDetails(*dagStatus)
	a.resolveHumanTaskResumePending(ctx, dag, nil, dagStatus, &dagRunDetails)
	return api.ExecuteDAGSync200JSONResponse{
		DagRun: dagRunDetails,
	}, nil
}

// waitForDAGCompletion polls the DAG status until it reaches a terminal state or timeout.
// It returns the final DAGRunStatus or an error if timeout is exceeded.
func (a *API) waitForDAGCompletion(
	ctx context.Context,
	dag *ir.DAG,
	dagRunId string,
	timeoutSeconds int,
) (*ir.DAGRunStatus, error) {
	// Create context with timeout
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()

	// Adaptive polling: start at 100ms, increase to max 2s
	pollInterval := 100 * time.Millisecond
	maxPollInterval := 2 * time.Second

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	var lastStatus *ir.DAGRunStatus

	for {
		select {
		case <-waitCtx.Done():
			// Timeout or context cancelled
			return lastStatus, waitCtx.Err()

		case <-ticker.C:
			status, err := a.readDAGRunStatusForSync(waitCtx, dag, dagRunId)
			if err != nil {
				// Log error but continue polling - DAG might still be initializing
				logger.Debug(waitCtx, "Error getting DAG status during wait", tag.Error(err))
				continue
			}

			if status == nil {
				continue
			}

			lastStatus = status

			// Check if execution is complete (not active) or waiting for manual action.
			// Waiting runs require external intervention and would otherwise block indefinitely.
			// The client can poll the status endpoint or use callbacks to resume monitoring.
			if !status.Status.IsActive() || status.Status.IsWaiting() {
				return status, nil
			}

			// Adaptive polling: increase interval up to max
			if pollInterval < maxPollInterval {
				pollInterval = min(time.Duration(float64(pollInterval)*1.5), maxPollInterval)
				ticker.Reset(pollInterval)
			}
		}
	}
}

func (a *API) readDAGRunStatusForSync(ctx context.Context, dag *ir.DAG, dagRunID string) (*ir.DAGRunStatus, error) {
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, dagRunID))
	if err != nil {
		return nil, fmt.Errorf("failed to find dag-run attempt: %w", err)
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read dag-run status: %w", err)
	}
	return status, nil
}

// manualStart is what a start request asks for a run started by a person or
// an API caller.
type manualStart struct {
	params       string
	dagRunID     string
	nameOverride string
	labels       string
	profileName  string
	noReuse      bool
	singleton    bool
	// workerSelector is the request's override, already applied to the DAG;
	// it travels to the start subprocess, which reloads the DAG from its file.
	workerSelector map[string]string
	// targetNodes is the checked node list, which travels to the start
	// subprocess.
	targetNodes []string
	// slot is the schedule slot the run is for, or nil.
	slot *requestedSlot
}

func (a *API) startDAGRun(ctx context.Context, dag *ir.DAG, req manualStart) (*launcher.StartResult, error) {
	return a.startDAGRunWithOptions(ctx, dag, startDAGRunOptions{
		params:         req.params,
		dagRunID:       req.dagRunID,
		nameOverride:   req.nameOverride,
		triggerType:    ir.TriggerTypeManual,
		triggerActor:   triggerActorFromContext(ctx),
		labels:         req.labels,
		profileName:    req.profileName,
		noReuse:        req.noReuse,
		singleton:      req.singleton,
		workerSelector: req.workerSelector,
		targetNodes:    req.targetNodes,
		scheduleTime:   req.slot.scheduleTimeOrEmpty(),
		scheduleWindow: req.slot.windowOrZero(),
	})
}

// applyWorkerSelectorOverride replaces the loaded DAG's worker selector with
// the request's, when one was given, and returns it for the launch options
// and the audit record.
func applyWorkerSelectorOverride(dag *ir.DAG, override *api.WorkerSelectorOverride) (map[string]string, error) {
	if override == nil || len(*override) == 0 {
		return nil, nil
	}
	selector := map[string]string(*override)
	if err := reapplyWorkerSelector(dag, selector); err != nil {
		return nil, err
	}
	return selector, nil
}

// reapplyWorkerSelector puts a per-run selector on a DAG. Runtime-param
// resolution rebuilds the DAG from its YAML, so every path that resolves
// applies the request's selector again to the DAG it goes on to use.
func reapplyWorkerSelector(dag *ir.DAG, selector map[string]string) error {
	if len(selector) == 0 {
		return nil
	}
	if err := dag.ApplyWorkerSelector(selector); err != nil {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "invalid workerSelector: " + err.Error(),
		}
	}
	return nil
}

// extractLabelsParam validates and serializes an optional labels array into a comma-separated string.
func extractLabelsParam(labels, deprecatedTags *[]string) (string, error) {
	if labels != nil && deprecatedTags != nil && len(*labels) > 0 && len(*deprecatedTags) > 0 {
		return "", &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "labels and deprecated tags cannot both be set",
		}
	}
	if (labels == nil || len(*labels) == 0) && deprecatedTags != nil {
		labels = deprecatedTags
	}
	if labels == nil || len(*labels) == 0 {
		return "", nil
	}
	parsed := ir.NewLabels(*labels)
	if err := ir.ValidateLabels(parsed); err != nil {
		return "", &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("invalid labels: %s", err.Error()),
		}
	}
	return strings.Join(parsed.Strings(), ","), nil
}

// buildErrorsToAPIError returns an API error if the DAG has build errors, nil otherwise.
func buildErrorsToAPIError(buildErrors []error) *Error {
	if len(buildErrors) == 0 {
		return nil
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    strings.Join(extractBuildErrors(buildErrors), "; "),
	}
}

// validateDAGRunID checks that a user-provided dagRunID contains only safe characters.
// Skips validation if the ID is empty (will be auto-generated).
func validateDAGRunID(dagRunID string) error {
	if dagRunID == "" {
		return nil
	}
	if err := ir.ValidateDAGRunID(dagRunID); err != nil {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	return nil
}

// ensureDAGRunIDUnique validates that the given dagRunID is not already in use for this DAG.
func (a *API) ensureDAGRunIDUnique(ctx context.Context, dag *ir.DAG, dagRunID string) error {
	if dagRunID == "" {
		return fmt.Errorf("dagRunID must be non-empty")
	}
	if _, err := a.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, dagRunID)); err == nil {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeAlreadyExists,
			Message:    fmt.Sprintf("dag-run ID %s already exists for DAG %s", dagRunID, dag.Name),
		}
	} else if !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return fmt.Errorf("failed to verify dag-run ID uniqueness: %w", err)
	}
	return nil
}

type startDAGRunOptions struct {
	params       string
	dagRunID     string
	nameOverride string
	fromRunID    string
	target       string
	triggerType  ir.TriggerType
	triggerActor string
	labels       string
	profileName  string
	noReuse      bool
	singleton    bool
	// workerSelector is a per-run override, passed to the start subprocess.
	workerSelector map[string]string
	// targetNodes is the run's node list, passed to the start subprocess.
	targetNodes []string
	// boundWorker is the worker that runs a run bound to a worker node.
	boundWorker string
	// scheduleTime and scheduleWindow name the schedule slot the run is for.
	scheduleTime   string
	scheduleWindow ir.ScheduleWindow
}

// waitForDAGStatusChange waits until the run's saved status moves past
// NotStarted, so a read of the run right after the start finds it; a run
// can answer on its control socket before it saves a status. It returns
// false with nil error when the wait times out normally.
func (a *API) waitForDAGStatusChange(ctx context.Context, dag *ir.DAG, dagRunID string, timeout time.Duration) (bool, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		default:
		}

		status, _ := a.dagRunMgr.GetSavedStatus(ctx, ir.NewDAGRunRef(dag.Name, dagRunID))
		if status != nil && status.Status != ir.NotStarted {
			return true, nil
		}

		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
			return false, nil
		case <-ticker.C:
		}
	}
}

func dagStartWaitContextError(err error) *Error {
	switch {
	case errors.Is(err, context.Canceled):
		return &Error{
			HTTPStatus: statusClientClosedRequest,
			Code:       api.ErrorCodeInternalError,
			Message:    "DAG start request canceled",
		}
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{
			HTTPStatus: http.StatusGatewayTimeout,
			Code:       api.ErrorCodeTimeout,
			Message:    "DAG start request timed out",
		}
	default:
		return &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    err.Error(),
		}
	}
}

func (a *API) waitForLocalDAGStart(
	ctx context.Context,
	dag *ir.DAG,
	dagRunID string,
	started *launcher.StartResult,
	timeout time.Duration,
) error {
	statusChanged, err := a.waitForDAGStatusChange(ctx, dag, dagRunID, timeout)
	if err != nil {
		return dagStartWaitContextError(err)
	}
	if statusChanged {
		return nil
	}

	if started != nil {
		select {
		case err, ok := <-started.Done:
			msg := "DAG start process exited before publishing status"
			if ok && err != nil {
				msg = fmt.Sprintf("%s: %v", msg, err)
			}
			return &Error{
				HTTPStatus: http.StatusInternalServerError,
				Code:       api.ErrorCodeInternalError,
				Message:    msg,
			}
		default:
		}

		if localStartProcessStillRunning(started) {
			logger.Warn(ctx, "Returning successful async start response because local starter process is still alive after status wait timeout",
				tag.RunID(dagRunID),
				tag.PID(started.PID),
				slog.Int64("pid-started-at", started.PIDStartedAt),
				tag.Timeout(timeout),
			)
			return nil
		}
	}

	return &Error{
		HTTPStatus: http.StatusInternalServerError,
		Code:       api.ErrorCodeInternalError,
		Message:    "DAG did not start",
	}
}

func localStartProcessStillRunning(started *launcher.StartResult) bool {
	if started == nil || started.PID <= 0 {
		return false
	}
	if started.PIDStartedAt > 0 {
		matched, _, ok := procutil.MatchesStartTime(started.PID, started.PIDStartedAt)
		if ok {
			return matched
		}
	}
	return procutil.IsAlive(started.PID)
}

// dispatchStartToCoordinator dispatches a DAG start operation to the coordinator
// and waits for the DAG status to change from NotStarted within the given timeout.
func (a *API) dispatchStartToCoordinator(ctx context.Context, dag *ir.DAG, opts startDAGRunOptions, params string, timeout time.Duration) error {
	var taskOpts []executor.TaskOption
	if len(dag.WorkerSelector) > 0 {
		taskOpts = append(taskOpts, executor.WithWorkerSelector(dag.WorkerSelector))
	}
	if params != "" {
		taskOpts = append(taskOpts, executor.WithTaskParams(params))
	}
	if opts.labels != "" {
		taskOpts = append(taskOpts, executor.WithLabels(opts.labels))
	}
	if opts.profileName != "" {
		taskOpts = append(taskOpts, executor.WithProfileName(opts.profileName))
	}
	if opts.triggerActor != "" {
		taskOpts = append(taskOpts, executor.WithTriggerActor(opts.triggerActor))
	}
	if len(opts.targetNodes) > 0 {
		taskOpts = append(taskOpts, executor.WithTargetNodes(opts.targetNodes))
	}
	if opts.boundWorker != "" {
		taskOpts = append(taskOpts,
			executor.WithTargetWorkerID(opts.boundWorker),
			executor.WithBoundNode(opts.boundWorker, ""),
		)
	}
	if opts.scheduleTime != "" {
		taskOpts = append(taskOpts,
			executor.WithScheduleTime(opts.scheduleTime),
			executor.WithScheduleWindow(opts.scheduleWindow),
		)
	}
	dates, err := a.runDates(dag, opts.profileName, opts.scheduleTime, opts.scheduleWindow)
	if err != nil {
		return err
	}
	if dates != nil {
		taskOpts = append(taskOpts, executor.WithDates(dates))
	}
	taskOpts = append(taskOpts, executor.WithTriggerType(opts.triggerType), executor.WithSkills(ir.SkillEntries(dag)))
	taskOpts = append(taskOpts, executor.WithBaseConfig(executor.ResolveBaseConfig(dag.BaseConfigData, a.config.Paths.BaseConfig), dag.BaseConfigWorkspace))
	if dag.SourceFile != "" {
		taskOpts = append(taskOpts, executor.WithSourceFile(dag.SourceFile, dag.IdentityFile))
	}
	task := executor.CreateTask(
		dag.Name,
		string(dag.YamlData),
		dispatch.DispatchOperationStart,
		opts.dagRunID,
		taskOpts...,
	)

	if err := a.coordinatorCli.Dispatch(ctx, dispatch.DispatchRequest{Task: task}); err != nil {
		if opts.boundWorker != "" {
			err = workerDispatchError(err)
		}
		return fmt.Errorf("error dispatching to coordinator: %w", err)
	}

	statusChanged, err := a.waitForDAGStatusChange(ctx, dag, opts.dagRunID, timeout)
	if err != nil {
		return dagStartWaitContextError(err)
	}
	if !statusChanged {
		return &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    "DAG did not start after coordinator dispatch",
		}
	}

	return nil
}

func (a *API) startDAGRunWithOptions(ctx context.Context, dag *ir.DAG, opts startDAGRunOptions) (*launcher.StartResult, error) {
	resolvedDAG, err := spec.ResolveRuntimeParams(ctx, dag, opts.params, spec.ResolveRuntimeParamsOptions{
		BaseConfig: a.config.Paths.BaseConfig,
		DAGsDir:    a.config.Paths.DAGsDir,
	})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	// Resolution rebuilt the DAG from its YAML; the request's selector goes on
	// the DAG the dispatch reads.
	if err := reapplyWorkerSelector(resolvedDAG, opts.workerSelector); err != nil {
		return nil, err
	}
	dag = resolvedDAG

	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}

	if err := spec.ValidateStartParams(dag.DefaultParams, spec.StartParamInput{
		RawParams: opts.params,
	}); err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}

	// The check reads the queue resolved from the run's params.
	if opts.singleton {
		if err := a.checkSingletonRunning(ctx, dag); err != nil {
			return nil, err
		}
	}

	return a.startPreparedDAGRunWithOptions(ctx, dag, opts, spec.StartParams(dag))
}

func (a *API) startPreparedDAGRunWithOptions(
	ctx context.Context,
	dag *ir.DAG,
	opts startDAGRunOptions,
	dispatchParams string,
) (*launcher.StartResult, error) {
	// A run bound to a worker node runs on that worker, whatever the default
	// execution mode.
	var err error
	if opts.boundWorker, err = a.boundWorker(ctx, dag, opts.targetNodes, "", false); err != nil {
		return nil, err
	}
	// Check if this DAG should be dispatched to the coordinator for distributed execution
	if opts.boundWorker != "" || dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		if inLibraryScope(ctx) {
			// The DAG as dispatched decides, whatever an earlier check saw.
			return nil, errLibraryOnWorker(dag.Name)
		}
		if dag.Type == ir.TypeBuild {
			return nil, buildRequiresLocalAPIError()
		}
		timeout := 10 * time.Second
		if osrt.GOOS == "windows" {
			timeout = 20 * time.Second
		}
		return nil, a.dispatchStartToCoordinator(ctx, dag, opts, dispatchParams, timeout)
	}

	// Only pass trigger type if it's a known value (not TriggerTypeUnknown)
	triggerTypeStr := ""
	if opts.triggerType != ir.TriggerTypeUnknown {
		triggerTypeStr = opts.triggerType.String()
	}
	if err := launchParamsError(dispatchParams); err != nil {
		return nil, err
	}
	target := opts.target
	fromRunID := opts.fromRunID
	if fromRunID != "" && dispatchParams != "" && len(dag.YamlData) > 0 {
		if dag.Location == "" || fileMissing(dag.Location) {
			tempPath, err := writeInlineRescheduleSpec(dag.Name, opts.dagRunID, dag.YamlData)
			if err != nil {
				return nil, fmt.Errorf("error preparing inline dag snapshot: %w", err)
			}
			dag.Location = tempPath
			target = tempPath
			fromRunID = ""
		}
	}
	spec := a.subCmdBuilder.Start(dag, launcher.StartOptions{
		Params:         dispatchParams,
		DAGRunID:       opts.dagRunID,
		Quiet:          true,
		NameOverride:   opts.nameOverride,
		FromRunID:      fromRunID,
		Target:         target,
		SourceFile:     &dag.SourceFile,
		TriggerType:    triggerTypeStr,
		TriggerActor:   opts.triggerActor,
		Labels:         opts.labels,
		ProfileName:    opts.profileName,
		NoReuse:        opts.noReuse,
		WorkerSelector: opts.workerSelector,
		TargetNodes:    opts.targetNodes,
		ScheduleTime:   opts.scheduleTime,
	})
	spec.Env = append(spec.Env, a.managedOpenCodeEnv(ctx, dag)...)
	started, err := launcher.StartProcess(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("error starting DAG: %w", err)
	}

	timeout := 10 * time.Second
	if osrt.GOOS == "windows" {
		timeout = 20 * time.Second
	}

	return started, a.waitForLocalDAGStart(ctx, dag, opts.dagRunID, started, timeout)
}

// launchParamsError refuses params larger than a launched run takes.
func launchParamsError(params string) error {
	if len(params) <= launcher.MaxParamsSize {
		return nil
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    fmt.Sprintf("params exceed the %d byte limit", launcher.MaxParamsSize),
	}
}

func buildRequiresLocalAPIError() *Error {
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    dispatch.ErrBuildRequiresLocal.Error(),
	}
}

func writeInlineRescheduleSpec(name, dagRunID string, data []byte) (string, error) {
	tmpDir := filepath.Join(os.TempDir(), name, dagRunID)
	if err := os.MkdirAll(tmpDir, 0o750); err != nil {
		return "", err
	}

	path := filepath.Join(tmpDir, fmt.Sprintf("%s.yaml", name))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}

	return path, nil
}

func fileMissing(path string) bool {
	if path == "" {
		return true
	}
	_, err := os.Stat(path) // #nosec G703 -- callers pass the location of a loaded DAG, not request input.
	return errors.Is(err, os.ErrNotExist)
}

func (a *API) EnqueueDAGDAGRun(ctx context.Context, request api.EnqueueDAGDAGRunRequestObject) (api.EnqueueDAGDAGRunResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}

	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.checkNamespaceDAGRun(ctx, request.FileName, dag); err != nil {
		return nil, err
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}

	if request.Body == nil {
		return nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "request body is required",
		}
	}

	nameOverride := strings.TrimSpace(valueOf(request.Body.DagName))
	if nameOverride != "" {
		if err := ir.ValidateDAGName(nameOverride); err != nil {
			return nil, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
			}
		}
		dag.Name = nameOverride
	}
	workerSelector, err := applyWorkerSelectorOverride(dag, request.Body.WorkerSelector)
	if err != nil {
		return nil, err
	}
	targetNodes, err := a.checkTargetNodes(ctx, dag, valueOf(request.Body.TargetNodes))
	if err != nil {
		return nil, err
	}

	dagRunId := valueOf(request.Body.DagRunId)
	if err := validateDAGRunID(dagRunId); err != nil {
		return nil, err
	}
	if dagRunId == "" {
		var err error
		dagRunId, err = ir.NewDAGRunID()
		if err != nil {
			return nil, fmt.Errorf("error generating dag-run ID: %w", err)
		}
	}

	singleton := valueOf(request.Body.Singleton)

	if err := a.checkNewRun(ctx, dag, dagRunId); err != nil {
		return nil, err
	}

	labels, err := extractLabelsParam(request.Body.Labels, request.Body.Tags)
	if err != nil {
		return nil, err
	}
	profileName, err := a.runProfileForDAG(ctx, request.FileName, dagWorkspaceName(dag), request.Body.Profile)
	if err != nil {
		return nil, err
	}
	slot, err := a.resolveRequestedSlot(dag, profileName, request.Body.ScheduleTime)
	if err != nil {
		return nil, err
	}
	if err := a.checkDates(dag, profileName, slot); err != nil {
		return nil, err
	}

	if err := a.enqueueDAGRun(ctx, dag, enqueueRequest{
		params:         valueOf(request.Body.Params),
		dagRunID:       dagRunId,
		nameOverride:   nameOverride,
		queueOverride:  valueOf(request.Body.Queue),
		singleton:      singleton,
		triggerType:    ir.TriggerTypeManual,
		labels:         labels,
		profileName:    profileName,
		noReuse:        valueOf(request.Body.NoReuse),
		definitionID:   request.FileName,
		workerSelector: workerSelector,
		targetNodes:    targetNodes,
		scheduleTime:   slot.scheduleTimeOrEmpty(),
	}); err != nil {
		return nil, fmt.Errorf("error enqueuing dag-run: %w", err)
	}

	enqueueDetails := map[string]any{
		"dag_name":   request.FileName,
		"dag_run_id": dagRunId,
	}
	if request.Body.Params != nil && *request.Body.Params != "" {
		enqueueDetails["params"] = *request.Body.Params
	}
	if len(workerSelector) > 0 {
		enqueueDetails["worker_selector"] = workerSelector
	}
	if len(targetNodes) > 0 {
		enqueueDetails["target_nodes"] = targetNodes
	}
	if slot != nil {
		enqueueDetails["schedule_time"] = slot.scheduleTime
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_enqueue", enqueueDetails)

	scheduleTime, warnings := slot.slotResponse()
	return api.EnqueueDAGDAGRun200JSONResponse{
		DagRunId:     dagRunId,
		ScheduleTime: scheduleTime,
		Warnings:     warnings,
	}, nil
}

// enqueueRequest is what an enqueue asks for one queued run.
type enqueueRequest struct {
	params        string
	dagRunID      string
	nameOverride  string
	queueOverride string
	singleton     bool
	triggerType   ir.TriggerType
	labels        string
	profileName   string
	noReuse       bool
	definitionID  string
	// workerSelector is the request's override, already applied to the DAG;
	// it travels to the enqueue subprocess, which reloads the DAG from its file.
	workerSelector map[string]string
	// targetNodes is the checked node list, which travels to the enqueue
	// subprocess.
	targetNodes []string
	// scheduleTime names the schedule slot the run is for.
	scheduleTime string
}

func (a *API) enqueueDAGRun(ctx context.Context, dag *ir.DAG, req enqueueRequest) error {
	params, dagRunID := req.params, req.dagRunID
	resolvedDAG, err := spec.ResolveRuntimeParams(ctx, dag, params, spec.ResolveRuntimeParamsOptions{
		BaseConfig:    a.config.Paths.BaseConfig,
		DAGsDir:       a.config.Paths.DAGsDir,
		QueueOverride: req.queueOverride,
	})
	if err != nil {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	if err := reapplyWorkerSelector(resolvedDAG, req.workerSelector); err != nil {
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

	startParams := spec.StartParams(dag)
	if err := launchParamsError(startParams); err != nil {
		return err
	}

	// The checks read the queue resolved from the run's params.
	if req.singleton {
		if err := a.checkSingletonRunning(ctx, dag); err != nil {
			return err
		}
		if err := a.checkSingletonQueued(ctx, dag); err != nil {
			return err
		}
	}

	// Only pass trigger type if it's a known value (not TriggerTypeUnknown)
	triggerTypeStr := ""
	if req.triggerType != ir.TriggerTypeUnknown {
		triggerTypeStr = req.triggerType.String()
	}
	opts := launcher.EnqueueOptions{
		Params:         startParams,
		DAGRunID:       dagRunID,
		NameOverride:   req.nameOverride,
		TriggerType:    triggerTypeStr,
		TriggerActor:   triggerActorFromContext(ctx),
		Labels:         req.labels,
		ProfileName:    req.profileName,
		DefinitionID:   req.definitionID,
		NoReuse:        req.noReuse,
		WorkerSelector: req.workerSelector,
		TargetNodes:    req.targetNodes,
		ScheduleTime:   req.scheduleTime,
	}
	if dag.Queue != "" {
		opts.Queue = dag.Queue
	}

	spec := a.subCmdBuilder.Enqueue(dag, opts)
	if err := launcher.Run(ctx, spec); err != nil {
		return fmt.Errorf("error enqueuing DAG: %w", err)
	}

	statusChanged, err := a.waitForDAGStatusChange(ctx, dag, dagRunID, 3*time.Second)
	if err != nil {
		return dagStartWaitContextError(err)
	}
	if !statusChanged {
		return &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    "Failed to enqueue dagRun execution",
		}
	}

	return nil
}

func (a *API) UpdateDAGSuspensionState(ctx context.Context, request api.UpdateDAGSuspensionStateRequestObject) (api.UpdateDAGSuspensionStateResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}

	dag, err := a.dagRepository.GetMetadata(ctx, request.FileName)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	if !request.Body.Suspend {
		if err := a.recordSuspension(ctx, request.FileName); err != nil {
			return nil, err
		}
	}
	if err := a.dagRepository.SetSuspended(ctx, request.FileName, request.Body.Suspend); err != nil {
		return nil, fmt.Errorf("error toggling suspend: %w", err)
	}

	action := "dag_suspend"
	if !request.Body.Suspend {
		action = "dag_resume"
	}
	a.logAudit(ctx, audit.CategoryDAG, action, map[string]any{
		"dag_name":  request.FileName,
		"suspended": request.Body.Suspend,
	})
	a.notifyDAGMutation(request.FileName)

	return api.UpdateDAGSuspensionState200Response{}, nil
}

func (a *API) SearchDAGs(ctx context.Context, request api.SearchDAGsRequestObject) (api.SearchDAGsResponseObject, error) {
	ret, errs, err := a.dagRepository.Grep(ctx, request.Params.Q)
	if err != nil {
		return nil, fmt.Errorf("error searching DAGs: %w", err)
	}

	var results []api.SearchResultItem
	for _, item := range ret {
		if !a.canAccessWorkspace(ctx, dagWorkspaceName(item.DAG)) {
			continue
		}
		var matches []api.SearchMatchItem
		for _, match := range item.Matches {
			matches = append(matches, api.SearchMatchItem{
				Line:       match.Line,
				LineNumber: match.LineNumber,
				StartLine:  match.StartLine,
			})
		}

		results = append(results, api.SearchResultItem{
			Name:    item.Name,
			Dag:     toDAG(item.DAG),
			Matches: matches,
		})
	}

	return &api.SearchDAGs200JSONResponse{
		Results: results,
		Errors:  errs,
	}, nil
}

func (a *API) StopAllDAGRuns(ctx context.Context, request api.StopAllDAGRunsRequestObject) (api.StopAllDAGRunsResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}

	// Get the DAG metadata to ensure it exists
	dag, err := a.dagRepository.GetMetadata(ctx, request.FileName)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}

	listOptions := persis.DAGRunListOptions{
		ExactName:  dag.Name,
		Statuses:   []ir.Status{ir.Running},
		AllHistory: true,
		Limit:      1000,
	}

	var stopErrors []string
	var stoppedRunIDs []string

stopRuns:
	for {
		if err := ctx.Err(); err != nil {
			stopErrors = append(stopErrors, fmt.Sprintf("context is cancelled: %s", err))
			break
		}

		page, err := a.dagRunRepository.ListStatusesPage(ctx, listOptions)
		if err != nil {
			return nil, fmt.Errorf("error listing running DAG-runs: %w", err)
		}
		for _, runningStatus := range page.Items {
			runID := runningStatus.DAGRunID
			if stopErr := a.dagRunMgr.Stop(ctx, dag, runID); stopErr != nil {
				stopErrors = append(stopErrors, fmt.Sprintf("failed to stop run %q: %s", runID, stopErr))
			} else {
				stoppedRunIDs = append(stoppedRunIDs, runID)
			}
			if err := ctx.Err(); err != nil {
				stopErrors = append(stopErrors, fmt.Sprintf("context is cancelled: %s", err))
				break stopRuns
			}
		}
		if page.NextCursor == "" {
			break
		}
		listOptions.Cursor = page.NextCursor
	}

	if len(stoppedRunIDs) > 0 {
		a.logAudit(ctx, audit.CategoryDAG, "dag_stop_all", map[string]any{
			"dag_name":        request.FileName,
			"stopped_run_ids": stoppedRunIDs,
			"count":           len(stoppedRunIDs),
		})
	}

	return &api.StopAllDAGRuns200JSONResponse{
		Errors: stopErrors,
	}, nil
}

// SSE Data Methods for DAGs

// GetDAGDetailsData returns DAG details for SSE.
// Identifier format: "fileName"
func (a *API) GetDAGDetailsData(ctx context.Context, fileName string) (any, error) {
	return a.getDAGDetailsData(ctx, fileName)
}

// GetDAGHistoryData returns DAG execution history for SSE.
// Identifier format: "fileName", or "fileName?includeBackfill=true" to list
// the DAG's backfill runs too.
func (a *API) GetDAGHistoryData(ctx context.Context, identifier string) (any, error) {
	fileName, query, _ := strings.Cut(identifier, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, fmt.Errorf("invalid DAG history query %q: %w", query, err)
	}
	includeBackfill := values.Get("includeBackfill") == "true"
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dags/{fileName}/dag-runs",
		dagName:  fileName,
	}, func(readCtx context.Context) (api.GetDAGDAGRunHistory200JSONResponse, error) {
		dag, err := a.dagRepository.GetDetails(readCtx, fileName, persis.DAGLoadOptions{AllowBuildErrors: true})
		if err != nil {
			return api.GetDAGDAGRunHistory200JSONResponse{}, err
		}
		if err := a.requireWorkspaceVisible(readCtx, dagWorkspaceName(dag)); err != nil {
			return api.GetDAGDAGRunHistory200JSONResponse{}, err
		}

		dagName := a.resolveDAGName(readCtx, fileName)
		// The live feed mirrors the first page, which leaves out backfill
		// runs unless asked.
		return a.buildDAGRunHistoryResponse(readCtx, dag, dagName, persis.RecentStatusesPageOptions{
			Limit:           defaultHistoryLimit,
			ExcludeBackfill: !includeBackfill,
		})
	})
}

// GetDAGsListData returns DAGs list for SSE, with pinned DAGs first.
// Identifier format: URL query string (e.g., "page=1&perPage=100&name=mydag")
func (a *API) GetDAGsListData(ctx context.Context, queryString string) (any, error) {
	return a.getDAGsListData(ctx, queryString, dagListSource{pinnedFirst: true})
}

// GetDAGsListDataIncludingAltDirs is like GetDAGsListData but the returned list
// also includes DAGs found under paths.alt_dags_dir. Query semantics are applied
// to the combined collection, and pins do not affect the order.
func (a *API) GetDAGsListDataIncludingAltDirs(ctx context.Context, queryString string) (any, error) {
	return a.getDAGsListData(ctx, queryString, dagListSource{includeSearchPaths: true})
}

// dagListSource selects which DAGs a list includes and whether pinned DAGs
// come first. Every list reports which DAGs are pinned.
type dagListSource struct {
	includeSearchPaths bool
	pinnedFirst        bool
}

func (a *API) getDAGsListData(ctx context.Context, queryString string, source dagListSource) (any, error) {
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "/dags",
	}, func(readCtx context.Context) (any, error) {
		listOpts, err := a.buildDAGListOptions(readCtx, queryString)
		if err != nil {
			return nil, err
		}
		return a.listDAGsDataWithSearchPaths(readCtx, listOpts, source)
	})
}

func (a *API) buildDAGListOptions(ctx context.Context, queryString string) (persis.DAGListOptions, error) {
	params, err := url.ParseQuery(queryString)
	if err != nil {
		logger.Warn(ctx, "Failed to parse query string for DAGs list",
			tag.Error(err),
			slog.String("queryString", queryString),
		)
	}

	page := parseIntParam(params.Get("page"), 1)
	perPage := parseIntParam(params.Get("perPage"), 100)

	sortField := a.config.UI.DAGs.SortField
	if sortField == "" {
		sortField = "name"
	}
	if rawSort := params.Get("sort"); rawSort != "" {
		sortField = rawSort
	}
	sortOrder := a.config.UI.DAGs.SortOrder
	if sortOrder == "" {
		sortOrder = "asc"
	}
	if rawOrder := params.Get("order"); rawOrder != "" {
		sortOrder = rawOrder
	}

	var labelsParam, deprecatedTagsParam *string
	if rawLabels := params.Get("labels"); rawLabels != "" {
		labelsParam = &rawLabels
	}
	if rawTags := params.Get("tags"); rawTags != "" {
		deprecatedTagsParam = &rawTags
	}
	labelQueryParam, labelErr := queryLabelsParam(labelsParam, deprecatedTagsParam)
	if labelErr != nil {
		return persis.DAGListOptions{}, labelErr
	}
	labels, labelErr := parseCommaSeparatedLabels(labelQueryParam)
	if labelErr != nil {
		return persis.DAGListOptions{}, labelErr
	}

	pg := pagination.NewPaginator(page, perPage)
	workspaceParam := workspaceParamFromValues(params)
	workspaceFilter, err := a.workspaceFilterForParams(ctx, workspaceParam)
	if err != nil {
		return persis.DAGListOptions{}, err
	}
	return persis.DAGListOptions{
		Paginator:       &pg,
		Name:            params.Get("name"),
		Labels:          labels,
		ActiveOnly:      params.Get("active") == "true",
		Sort:            sortField,
		Order:           sortOrder,
		WorkspaceFilter: workspaceFilter,
	}, nil
}

// listDAGsDataWithSearchPaths lists DAGs and, when source.includeSearchPaths
// is true, also includes DAGs found under the configured alternate directory
// (paths.alt_dags_dir). Query semantics are applied to the combined collection.
func (a *API) listDAGsDataWithSearchPaths(ctx context.Context, listOpts persis.DAGListOptions, source dagListSource) (api.ListDAGs200JSONResponse, error) {
	// Sorting by status or lastRun needs the latest run of every matching DAG,
	// which is only known after the catalog is loaded. Route those sorts to a
	// dedicated path that reads all matching DAGs, sorts, and then paginates.
	if listOpts.Sort == "status" || listOpts.Sort == "lastRun" {
		return a.listDAGsDataSortedByRun(ctx, listOpts, source)
	}

	projectionTime := time.Now()
	nextRunProjection := a.nextRunProjection(ctx)

	listOpts.Time = &projectionTime
	listOpts.NextRunProjection = nextRunProjection
	pinnedIDs := a.pinnedDAGIDs(ctx)
	if source.pinnedFirst {
		listOpts.PinnedIDs = pinnedIDs
	}

	var (
		result  pagination.PaginatedResult[persis.DAGListItem]
		errList []string
		err     error
	)
	if source.includeSearchPaths {
		result, errList, err = a.dagRepository.ListIncludingSearchPaths(ctx, listOpts)
	} else {
		result, errList, err = a.dagRepository.List(ctx, listOpts)
	}
	if err != nil {
		return api.ListDAGs200JSONResponse{}, fmt.Errorf("error listing DAGs: %w", err)
	}

	dagFiles := make([]api.DAGFile, 0, len(result.Items))
	for _, item := range result.Items {
		dagStatus, statusErr := a.dagRunMgr.GetLatestStatus(ctx, item.DAG)
		var nextRun time.Time
		if !item.Suspended {
			nextRun = nextRunProjection(item.DAG, projectionTime)
		}
		var nextRunAt *time.Time
		if !nextRun.IsZero() {
			nextRunAt = &nextRun
		}

		_, pinned := pinnedIDs[item.ID]
		dagFile := api.DAGFile{
			FileName:     item.ID,
			LatestDAGRun: toDAGRunSummary(dagStatus),
			Suspended:    item.Suspended,
			Pinned:       pinned,
			Dag:          toDAG(item.DAG),
			NextRun:      nextRunAt,
			Errors:       extractBuildErrors(item.BuildErrors),
		}
		if statusErr != nil {
			errList = append(errList, statusErr.Error())
		}
		dagFiles = append(dagFiles, dagFile)
	}

	errList = a.attachBackfills(ctx, dagFiles, errList)
	return api.ListDAGs200JSONResponse{
		Dags:       dagFiles,
		Errors:     errList,
		Pagination: toPagination(result),
	}, nil
}

// listDAGsDataSortedByRun lists DAGs and sorts them by the latest run of each
// DAG (status or lastRun). The sort key is only known after reading each DAG's
// latest run, so every matching DAG is loaded, keyed, sorted, and then
// paginated. The number of DAGs is capped by a.runSortDAGLimit; a larger match
// set is listed with the name sort instead, and errors[] says so.
func (a *API) listDAGsDataSortedByRun(ctx context.Context, listOpts persis.DAGListOptions, source dagListSource) (api.ListDAGs200JSONResponse, error) {
	projectionTime := time.Now()
	listOpts.Time = &projectionTime
	listOpts.NextRunProjection = a.nextRunProjection(ctx)
	nextRunProjection := listOpts.NextRunProjection
	pinnedIDs := a.pinnedDAGIDs(ctx)
	if source.pinnedFirst {
		listOpts.PinnedIDs = pinnedIDs
	}

	// Save the caller's paginator. It is replaced below with an unbounded one
	// so the repository returns every matching DAG for the sort, then restored
	// for the final pagination of the sorted result.
	callerPaginator := listOpts.Paginator
	all := pagination.NewPaginator(1, int(^uint(0)>>1))
	listOpts.Paginator = &all

	var (
		result  pagination.PaginatedResult[persis.DAGListItem]
		errList []string
		err     error
	)
	if source.includeSearchPaths {
		result, errList, err = a.dagRepository.ListIncludingSearchPaths(ctx, listOpts)
	} else {
		result, errList, err = a.dagRepository.List(ctx, listOpts)
	}
	if err != nil {
		return api.ListDAGs200JSONResponse{}, fmt.Errorf("error listing DAGs: %w", err)
	}
	limit := a.runSortDAGLimit
	if limit <= 0 {
		limit = maxRunSortDAGs
	}
	if result.TotalCount > limit {
		// Too many DAGs to read every latest run. List them by name in the
		// requested order instead of failing, so API clients, the SSE topic
		// and a ui.dags.sort_field default keep working on big installs.
		requested := listOpts.Sort
		listOpts.Sort = "name"
		listOpts.Paginator = callerPaginator
		resp, fallbackErr := a.listDAGsDataWithSearchPaths(ctx, listOpts, source)
		if fallbackErr != nil {
			return resp, fallbackErr
		}
		resp.Errors = append(resp.Errors, fmt.Sprintf(
			"sorting by %s is limited to %d matching DAGs (found %d); sorted by name instead",
			requested, limit, result.TotalCount,
		))
		return resp, nil
	}

	// Build the sort key (latest run status or start time) for each DAG. A
	// failed status read is reported below, only for the DAGs on the page,
	// as the other list paths do.
	type keyedItem struct {
		item      persis.DAGListItem
		dagStatus ir.DAGRunStatus
		statusErr error
		status    ir.Status
		lastRun   time.Time
	}
	keyed := make([]keyedItem, 0, len(result.Items))
	for _, item := range result.Items {
		dagStatus, statusErr := a.dagRunMgr.GetLatestStatus(ctx, item.DAG)
		// An empty or unparseable start time yields the zero time, which
		// sorts as "never ran".
		lastRun, _ := stringutil.ParseTime(dagStatus.StartedAt)
		keyed = append(keyed, keyedItem{
			item:      item,
			dagStatus: dagStatus,
			statusErr: statusErr,
			status:    dagStatus.Status,
			lastRun:   lastRun,
		})
	}

	// Sort pinned DAGs first when the list asks for it, then by the requested
	// key, then by name and ID so pages stay stable between requests.
	direction := 1
	if listOpts.Order == "desc" {
		direction = -1
	}
	slices.SortFunc(keyed, func(a, b keyedItem) int {
		if source.pinnedFirst {
			if c := comparePinned(pinnedIDs, a.item.ID, b.item.ID); c != 0 {
				return c
			}
		}
		var c int
		if listOpts.Sort == "status" {
			c = compareRunStatus(a.status, b.status, direction)
		} else {
			c = compareRunTime(a.lastRun, b.lastRun, direction)
		}
		if c != 0 {
			return c
		}
		if c = strings.Compare(strings.ToLower(a.item.Name), strings.ToLower(b.item.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.item.ID, b.item.ID)
	})

	// Paginate the sorted result with the caller's paginator.
	pg := callerPaginator
	totalCount := len(keyed)
	start := pg.Offset()
	end := min(start+pg.Limit(), totalCount)
	var pageKeyed []keyedItem
	if start < totalCount {
		pageKeyed = keyed[start:end]
	}
	items := make([]persis.DAGListItem, 0, len(pageKeyed))
	for _, k := range pageKeyed {
		items = append(items, k.item)
	}
	paged := pagination.NewPaginatedResult(items, totalCount, *pg)

	dagFiles := make([]api.DAGFile, 0, len(paged.Items))
	for _, k := range pageKeyed {
		item := k.item
		var nextRun time.Time
		if !item.Suspended {
			nextRun = nextRunProjection(item.DAG, projectionTime)
		}
		var nextRunAt *time.Time
		if !nextRun.IsZero() {
			nextRunAt = &nextRun
		}
		_, pinned := pinnedIDs[item.ID]
		dagFile := api.DAGFile{
			FileName:     item.ID,
			LatestDAGRun: toDAGRunSummary(k.dagStatus),
			Suspended:    item.Suspended,
			Pinned:       pinned,
			Dag:          toDAG(item.DAG),
			NextRun:      nextRunAt,
			Errors:       extractBuildErrors(item.BuildErrors),
		}
		if k.statusErr != nil {
			errList = append(errList, k.statusErr.Error())
		}
		dagFiles = append(dagFiles, dagFile)
	}

	errList = a.attachBackfills(ctx, dagFiles, errList)
	return api.ListDAGs200JSONResponse{
		Dags:       dagFiles,
		Errors:     errList,
		Pagination: toPagination(paged),
	}, nil
}

// attachBackfills gives each listed DAG the summary of the backfill it
// mentions: its newest open backfill, else its newest that ended failed and
// still needs attention. It reads the backfill summaries once, whatever the
// number of DAGs. A failed read is reported in errs.
func (a *API) attachBackfills(ctx context.Context, files []api.DAGFile, errs []string) []string {
	if a.backfillStore == nil || len(files) == 0 {
		return errs
	}
	summaries, err := a.backfillStore.Summaries(ctx)
	if err != nil {
		return append(errs, fmt.Sprintf("read backfill summaries: %v", err))
	}
	byDAG := make(map[string]backfill.Summary, len(summaries))
	for _, summary := range summaries {
		current, ok := byDAG[summary.DAGName]
		if !ok || mentionsBefore(summary, current) {
			byDAG[summary.DAGName] = summary
		}
	}
	for i := range files {
		summary, ok := byDAG[files[i].Dag.Name]
		if !ok {
			continue
		}
		status := api.BackfillStatusRunning
		if summary.Status == backfill.StatusFailed {
			status = api.BackfillStatusFailed
		}
		files[i].Backfill = &api.DAGBackfillSummary{
			Id: summary.ID, Status: status, Slots: summary.Slots, Done: summary.Done, Failed: summary.Failed,
		}
	}
	return errs
}

// mentionsBefore reports whether a DAG's list mentions backfill a rather
// than b: an open one before a failed one, then the newer.
func mentionsBefore(a, b backfill.Summary) bool {
	if (a.Status == "") != (b.Status == "") {
		return a.Status == ""
	}
	return a.CreatedAt.After(b.CreatedAt)
}

// runStatusRank is the ascending order of the status sort: live runs first,
// then runs that need attention, then finished runs from worst to best. The
// table is explicit so that adding a value to ir.Status does not silently
// reorder the API. Keep it in sync with the `status` sort in api.yaml.
var runStatusRank = map[ir.Status]int{
	ir.Running:            0,
	ir.Waiting:            1,
	ir.Queued:             2,
	ir.Failed:             3,
	ir.Rejected:           4,
	ir.Aborted:            5,
	ir.PartiallySucceeded: 6,
	ir.Succeeded:          7,
}

// rankRunStatus returns the sort rank of a status. A status missing from
// runStatusRank sorts after every listed one.
func rankRunStatus(s ir.Status) int {
	if rank, ok := runStatusRank[s]; ok {
		return rank
	}
	return len(runStatusRank)
}

// compareRunStatus compares two run statuses in the requested direction using
// runStatusRank. A zero (not started) status sorts after any real status in
// both ascending and descending order.
func compareRunStatus(a, b ir.Status, direction int) int {
	if a == ir.NotStarted && b == ir.NotStarted {
		return 0
	}
	if a == ir.NotStarted {
		return 1
	}
	if b == ir.NotStarted {
		return -1
	}
	return direction * cmp.Compare(rankRunStatus(a), rankRunStatus(b))
}

// compareRunTime compares two run start times in the requested direction. A
// zero time sorts after any real time in both ascending and descending order.
func compareRunTime(a, b time.Time, direction int) int {
	if a.IsZero() && b.IsZero() {
		return 0
	}
	if a.IsZero() {
		return 1
	}
	if b.IsZero() {
		return -1
	}
	return direction * a.Compare(b)
}

// comparePinned orders pinned DAGs before unpinned ones. It returns a negative
// value when a is pinned and b is not, a positive value when b is pinned and a
// is not, and zero when both are pinned or both are unpinned. It matches
// persis.comparePinned, which is not exported.
func comparePinned(pinned map[string]struct{}, a, b string) int {
	_, aPinned := pinned[a]
	_, bPinned := pinned[b]
	switch {
	case aPinned == bPinned:
		return 0
	case aPinned:
		return -1
	default:
		return 1
	}
}

func (a *API) projectNextRun(ctx context.Context, dag *ir.DAG) *time.Time {
	nextRun := a.nextRunProjection(ctx)(dag, time.Now())
	if nextRun.IsZero() {
		return nil
	}
	return &nextRun
}

// scheduleFires lists the next fire times of a DAG's start schedules, each
// labeled with the zone its schedule is evaluated in, and the schedules that
// another one due at the same time keeps from starting under the DAG's
// default runtime profile. dagName names the stored DAG whose profile applies.
func (a *API) scheduleFires(ctx context.Context, dagName string, dag *ir.DAG) (*[]api.UpcomingRun, *[]api.ScheduleCoincidence) {
	// Library DAGs are not scheduled, whatever their schedule says.
	if dag == nil || len(dag.Schedule) == 0 || inLibraryScope(ctx) {
		return nil, nil
	}
	location := time.Local
	if a.config != nil && a.config.Core.Location != nil {
		location = a.config.Core.Location
	}

	scan := len(dag.Schedule) > 1
	var profile string
	if scan && slices.ContainsFunc(dag.Schedule, func(schedule ir.Schedule) bool { return schedule.Profile != "" }) {
		var err error
		profile, err = a.defaultRunProfileName(ctx, dagName, dagWorkspaceName(dag))
		if err != nil {
			// The scheduler starts no run of a DAG whose profile does not resolve.
			logger.Debug(ctx, "Failed to resolve the default profile of a DAG", slog.String("dag", dagName), tag.Error(err))
			scan = false
		}
	}
	limit := upcomingRunsLimit
	if scan {
		limit = coincidenceScanLimit
	}
	fires := dag.UpcomingFires(time.Now().In(location), limit, profile)
	var coincidences *[]api.ScheduleCoincidence
	if scan {
		coincidences = scheduleCoincidences(dag.Schedule, fires, location)
	}
	fires = fires[:min(len(fires), upcomingRunsLimit)]
	runs := make([]api.UpcomingRun, 0, len(fires))
	for _, fire := range fires {
		run := api.UpcomingRun{
			Time:          fire.Time,
			ScheduleIndex: fire.ScheduleIndex,
			Timezone:      fireZoneLabel(fire.Time),
		}
		if len(fire.SkippedHolidays) > 0 {
			holidays := make([]api.Holiday, 0, len(fire.SkippedHolidays))
			for _, holiday := range fire.SkippedHolidays {
				entry := api.Holiday{Date: toAPIDate(holiday.Date)}
				if holiday.Name != "" {
					entry.Name = ptrOf(holiday.Name)
				}
				holidays = append(holidays, entry)
			}
			run.SkippedHolidays = &holidays
		}
		if fire.BusinessDay != 0 {
			run.BusinessDay = ptrOf(fire.BusinessDay)
		}
		if fire.ExtraBusinessDay {
			run.ExtraBusinessDay = ptrOf(true)
		}
		run.Dates = a.fireDates(dag, fire, location)
		runs = append(runs, run)
	}
	return &runs, coincidences
}

// scheduleCoincidences reports each schedule that another one takes
// precedence over, at its first such fire in the zone of the preceding
// schedule, or nil when none does. location is the zone that unzoned
// schedules use.
func scheduleCoincidences(schedules []ir.Schedule, fires []ir.ScheduleFire, location *time.Location) *[]api.ScheduleCoincidence {
	var coincidences []api.ScheduleCoincidence
	reported := make(map[int]bool)
	for _, fire := range fires {
		for _, coincidence := range fire.Coinciding {
			if reported[coincidence.Index] {
				continue
			}
			reported[coincidence.Index] = true
			zone := schedules[coincidence.PrecedingIndex].Location()
			if zone == nil {
				zone = location
			}
			at := fire.Time.In(zone)
			coincidences = append(coincidences, api.ScheduleCoincidence{
				ScheduleIndex:          coincidence.Index,
				PrecedingScheduleIndex: coincidence.PrecedingIndex,
				Time:                   at,
				Timezone:               fireZoneLabel(at),
			})
		}
	}
	if len(coincidences) == 0 {
		return nil
	}
	return &coincidences
}

// fireDates resolves the dates the run of a fire gets, or returns nil when
// the DAG has no dates or they do not resolve.
func (a *API) fireDates(dag *ir.DAG, fire ir.ScheduleFire, location *time.Location) *[]api.RunDateValue {
	if len(dag.Dates) == 0 {
		return nil
	}
	// The run of a profile's schedule is created with that profile, so its
	// window and calendar come from that profile's schedules.
	profile := dag.Schedule[fire.ScheduleIndex].Profile
	window := ir.ScheduleWindowAt(dag.Schedule, profile, location, fire.Time)
	dates, err := a.runDates(dag, profile, stringutil.FormatTime(fire.Time), window)
	if err != nil {
		return nil
	}
	return toAPIRunDates(dates)
}

// upcomingRunsHold reports why listed upcoming runs of dag will not start:
// the DAG is disabled, the scheduler is paused, or the DAG is suspended.
// fileName may name a DAG that is not saved yet, which is never suspended.
func (a *API) upcomingRunsHold(ctx context.Context, fileName string, dag *ir.DAG, runs *[]api.UpcomingRun) *api.UpcomingRunsHold {
	if runs == nil || len(*runs) == 0 {
		return nil
	}
	if dag != nil && dag.Disabled {
		return ptrOf(api.UpcomingRunsHoldDisabled)
	}
	if a.schedulerPauseStore != nil {
		if paused, err := a.schedulerPauseStore.IsPaused(ctx); err == nil && paused {
			return ptrOf(api.UpcomingRunsHoldSchedulerPaused)
		}
	}
	if fileName != "" {
		if suspended, err := a.dagRepository.IsSuspended(ctx, fileName); err == nil && suspended {
			return ptrOf(api.UpcomingRunsHoldSuspended)
		}
	}
	return nil
}

// fireZoneLabel names the zone of a fire time: its time zone name, or its
// UTC offset when the zone has none, as with the host's local zone.
func fireZoneLabel(fire time.Time) string {
	if name := fire.Location().String(); name != "" && name != "Local" {
		return name
	}
	return "UTC" + fire.Format("-07:00")
}

func (a *API) nextRunProjection(ctx context.Context) func(*ir.DAG, time.Time) time.Time {
	if inLibraryScope(ctx) {
		// Library DAGs are not scheduled, whatever their schedule says.
		return func(*ir.DAG, time.Time) time.Time { return time.Time{} }
	}
	location := time.Local
	if a.config != nil && a.config.Core.Location != nil {
		location = a.config.Core.Location
	}

	var schedulerState *schedulerstate.State
	if a.schedulerStateStore != nil {
		state, loadErr := a.schedulerStateStore.Load(ctx)
		if loadErr != nil {
			logger.Warn(ctx, "Failed to load scheduler state for DAG next-run projection", tag.Error(loadErr))
		} else {
			schedulerState = state
		}
	}

	projection := scheduler.NewNextRunProjection(location, schedulerState)
	if a.schedulerPauseStore == nil {
		return projection
	}
	// A pause only reaches the persisted projection on the scheduler's next
	// tick. Suppress it here so listings stop advertising a next run the moment
	// the pause is recorded.
	paused, err := a.schedulerPauseStore.IsPaused(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read scheduler pause state for DAG next-run projection", tag.Error(err))
		return projection
	}
	if paused {
		return func(*ir.DAG, time.Time) time.Time { return time.Time{} }
	}
	return projection
}

// parseIntParam parses an integer string, returning defaultVal if parsing fails or value is <= 0.
func parseIntParam(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	if v, err := strconv.Atoi(s); err == nil && v > 0 {
		return v
	}
	return defaultVal
}
