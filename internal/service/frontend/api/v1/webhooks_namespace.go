// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// WebhookNamespace is a namespace that webhook requests reach: its webhooks and
// the stores a run they start reads and writes.
type WebhookNamespace struct {
	// Name is the namespace's name as the registry stores it.
	Name string
	// Webhooks holds the namespace's webhooks. Nil means the auth service's
	// own store.
	Webhooks         auth.WebhookStore
	DAGRepository    *persis.DAGRepository
	DAGRunRepository *persis.DAGRunRepository
	DAGRunManager    runtime.Manager
	QueueStore       queue.QueueStore
	ProfileStore     profilepkg.Store
	DAGSettingsStore dagsettings.Store
	// LogDir and ArtifactDir hold the logs and artifacts of the namespace's
	// runs.
	LogDir      string
	ArtifactDir string
	// BaseConfig is the namespace's base config file, or "" when none
	// applies.
	BaseConfig string
	// DAGsDir is the namespace's DAGs directory, which holds its skills.
	DAGsDir string
}

// WebhookNamespaces finds the namespaces other than the default one that webhook
// requests reach while namespaces are on. Implementations are safe for
// concurrent use.
type WebhookNamespaces interface {
	// Get returns the registered namespace called name, given in any case. It
	// returns an error wrapping namespace.ErrNotFound when no such namespace is
	// registered, and another error when the namespace's stores are not open.
	Get(ctx context.Context, name string) (*WebhookNamespace, error)
	// Migrated returns the namespace that migration placed the DAG called
	// dagName in, under that name, while that DAG exists there. It returns
	// nil when there is none.
	Migrated(ctx context.Context, dagName string) (*WebhookNamespace, error)
	// Library reports whether the DAG file at path is a library DAG.
	Library(ctx context.Context, path string) (bool, error)
}

// WithWebhookNamespaces returns an APIOption that lets webhook requests reach
// the namespaces other than the default one.
func WithWebhookNamespaces(namespaces WebhookNamespaces) APIOption {
	return func(a *API) {
		a.webhookNamespaces = namespaces
	}
}

// TriggerNamespaceWebhook triggers a run of the named namespace's DAG via its
// webhook. It is not found while namespaces are off.
func (a *API) TriggerNamespaceWebhook(ctx context.Context, request api.TriggerNamespaceWebhookRequestObject) (api.TriggerNamespaceWebhookResponseObject, error) {
	if !a.config.NamespacesEnabled {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    "not found",
		}
	}
	if err := a.requireWebhookTriggering(); err != nil {
		return nil, err
	}
	target, err := a.namedWebhookNamespace(ctx, request.Namespace)
	if err != nil {
		return nil, err
	}
	resp, err := a.triggerWebhook(ctx, target, api.TriggerWebhookRequestObject{
		FileName: request.FileName,
		Params:   api.TriggerWebhookParams(request.Params),
		Body:     request.Body,
	})
	switch resp := resp.(type) {
	case api.TriggerWebhook200JSONResponse:
		return api.TriggerNamespaceWebhook200JSONResponse(resp), err
	case api.TriggerWebhook204Response:
		return api.TriggerNamespaceWebhook204Response{}, err
	case api.TriggerWebhook422JSONResponse:
		return api.TriggerNamespaceWebhook422JSONResponse(resp), err
	case api.TriggerWebhook409JSONResponse:
		return api.TriggerNamespaceWebhook409JSONResponse(resp), err
	case nil:
		return nil, err
	default:
		return nil, fmt.Errorf("unexpected webhook response %T", resp)
	}
}

// namedWebhookNamespace returns the namespace a per-namespace webhook URL names.
func (a *API) namedWebhookNamespace(ctx context.Context, name string) (*WebhookNamespace, error) {
	if strings.EqualFold(name, namespace.DefaultName) {
		return a.defaultWebhookNamespace(), nil
	}
	var (
		target *WebhookNamespace
		err    = namespace.ErrNotFound
	)
	if a.webhookNamespaces != nil {
		target, err = a.webhookNamespaces.Get(ctx, name)
	}
	switch {
	case errors.Is(err, namespace.ErrNotFound):
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("namespace %s not found", name),
		}
	case err != nil:
		// A sender retries a request the server cannot serve yet, but not
		// one for a URL that is not found.
		logger.Warn(ctx, "Webhook: namespace is not open", tag.Name(name), tag.Error(err))
		return nil, &Error{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("namespace %s is not available yet", name),
		}
	}
	return target, nil
}

// legacyWebhookNamespace returns the namespace a webhook URL without a namespace
// reaches: the one migration placed the DAG in while that DAG exists, and
// otherwise the default namespace.
func (a *API) legacyWebhookNamespace(ctx context.Context, dagName string) (*WebhookNamespace, error) {
	if !a.config.NamespacesEnabled || a.webhookNamespaces == nil {
		return a.defaultWebhookNamespace(), nil
	}
	target, err := a.webhookNamespaces.Migrated(ctx, dagName)
	if err != nil {
		// As for a named namespace, a sender retries a request the server
		// cannot serve yet.
		logger.Warn(ctx, "Webhook: the namespace of a migrated DAG is not open", tag.Name(dagName), tag.Error(err))
		return nil, &Error{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("the namespace of DAG %s is not available yet", dagName),
		}
	}
	if target == nil {
		return a.defaultWebhookNamespace(), nil
	}
	return target, nil
}

// refuseLibraryDAG reports a library DAG as not found while namespaces are
// on, since no webhook URL addresses a library DAG's runs in a namespace.
func (a *API) refuseLibraryDAG(ctx context.Context, dag *ir.DAG) error {
	if !a.config.NamespacesEnabled || a.webhookNamespaces == nil {
		return nil
	}
	library, err := a.webhookNamespaces.Library(ctx, dag.Location)
	if err != nil {
		return err
	}
	if library {
		return fmt.Errorf("%w: %s is a library DAG", persis.ErrDAGNotFound, dag.Location)
	}
	return nil
}

// defaultWebhookNamespace returns the default namespace, whose stores are the
// API's own.
func (a *API) defaultWebhookNamespace() *WebhookNamespace {
	logDir, artifactDir := a.runDirs()
	return &WebhookNamespace{
		Name:             namespace.DefaultName,
		DAGRepository:    a.dagRepository,
		DAGRunRepository: a.dagRunRepository,
		DAGRunManager:    a.dagRunMgr,
		QueueStore:       a.queueStore,
		ProfileStore:     a.profileStore,
		DAGSettingsStore: a.dagSettingsStore,
		LogDir:           logDir,
		ArtifactDir:      artifactDir,
		BaseConfig:       a.config.Paths.BaseConfig,
		DAGsDir:          a.config.Paths.DAGsDir,
	}
}

func (p *WebhookNamespace) runQueue() runQueue {
	return runQueue{
		runs:        p.DAGRunRepository,
		queue:       p.QueueStore,
		logDir:      p.LogDir,
		artifactDir: p.ArtifactDir,
		baseConfig:  p.BaseConfig,
		dagsDir:     p.DAGsDir,
	}
}
