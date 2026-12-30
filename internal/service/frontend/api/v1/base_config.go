// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

var (
	// ErrBaseConfigNotAvailable is returned when base config management is not configured.
	ErrBaseConfigNotAvailable = &Error{
		Code:       api.ErrorCodeForbidden,
		Message:    "Base configuration management is not available",
		HTTPStatus: http.StatusForbidden,
	}

	// ErrFailedToLoadBaseConfig is returned when reading the base config fails.
	ErrFailedToLoadBaseConfig = &Error{
		Code:       api.ErrorCodeInternalError,
		Message:    "Failed to load base configuration",
		HTTPStatus: http.StatusInternalServerError,
	}

	// ErrFailedToSaveBaseConfig is returned when writing the base config fails.
	ErrFailedToSaveBaseConfig = &Error{
		Code:       api.ErrorCodeInternalError,
		Message:    "Failed to save base configuration",
		HTTPStatus: http.StatusInternalServerError,
	}
)

// GetBaseConfig returns the current base DAG configuration YAML. Requires developer role or above.
func (a *API) GetBaseConfig(ctx context.Context, _ api.GetBaseConfigRequestObject) (api.GetBaseConfigResponseObject, error) {
	if err := a.requireBaseConfigManagement(); err != nil {
		return nil, err
	}
	if err := a.requireDeveloperInScope(ctx); err != nil {
		return nil, err
	}

	yamlSpec, err := a.baseConfigStore.GetSpec(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to load base config", tag.Error(err))
		return nil, ErrFailedToLoadBaseConfig
	}

	errs := a.validateBaseConfig(ctx, yamlSpec)
	if errs == nil {
		errs = []string{}
	}

	return api.GetBaseConfig200JSONResponse{
		Spec:   yamlSpec,
		Errors: errs,
	}, nil
}

// UpdateBaseConfig validates and saves the base DAG configuration YAML.
// Requires the write_dags permission and the developer role or above.
func (a *API) UpdateBaseConfig(ctx context.Context, request api.UpdateBaseConfigRequestObject) (api.UpdateBaseConfigResponseObject, error) {
	if err := a.requireBaseConfigManagement(); err != nil {
		return nil, err
	}
	if err := a.isAllowed(config.PermissionWriteDAGs); err != nil {
		return nil, err
	}
	if err := a.requireDeveloperInScope(ctx); err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, ErrInvalidRequestBody
	}

	// Validate before saving — reject on validation error.
	if errs := a.validateBaseConfig(ctx, request.Body.Spec); len(errs) > 0 {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    strings.Join(errs, "; "),
			HTTPStatus: http.StatusBadRequest,
		}
	}

	if err := a.baseConfigStore.UpdateSpec(ctx, []byte(request.Body.Spec)); err != nil {
		if refusal, ok := errors.AsType[*Error](err); ok {
			return nil, refusal
		}
		logger.Error(ctx, "Failed to save base config", tag.Error(err))
		return nil, ErrFailedToSaveBaseConfig
	}

	a.logAudit(ctx, audit.CategorySystem, "base_config_update", nil)

	return api.UpdateBaseConfig200JSONResponse{
		Errors: []string{},
	}, nil
}

func (a *API) requireBaseConfigManagement() error {
	if a.baseConfigStore == nil {
		return ErrBaseConfigNotAvailable
	}
	return nil
}

// validateBaseConfig parses the YAML spec and returns any validation errors.
// Returns nil when the spec is empty or valid.
func (a *API) validateBaseConfig(ctx context.Context, yamlSpec string) []string {
	if yamlSpec == "" {
		return nil
	}

	// The DAGs directory lets an llm block of the base config find its skills.
	opts := append([]spec.LoadOption{spec.WithoutEval()}, a.dagsDirLoadOptions()...)
	// The server's calendars let a schedule that names an unknown calendar fail
	// here instead of failing the DAGs that inherit the schedule.
	opts = append(opts, spec.WithCalendars(a.calendarSource()))
	_, err := spec.LoadYAML(ctx, []byte(yamlSpec), opts...)

	if loadErrs, ok := errors.AsType[ir.ErrorList](err); ok {
		return loadErrs.ToStringList()
	}
	if err != nil {
		return []string{err.Error()}
	}

	return nil
}
