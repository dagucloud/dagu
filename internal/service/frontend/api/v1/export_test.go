// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/extauthz"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
)

// Test exports expose internal helpers to external-package tests.
var (
	ExtractWebhookToken         = extractWebhookToken
	MarshalWebhookPayload       = marshalWebhookPayload
	MarshalWebhookHeaders       = marshalWebhookHeaders
	RequestedWebhookProfile     = requestedWebhookProfile
	IsWebhookTriggerPath        = isWebhookTriggerPath
	WithRawBody                 = withRawBody
	WithRequestHeaders          = withRequestHeaders
	BuildArtifactPreviewForTest = buildArtifactPreview
	ToDAGRunSummaryForTest      = toDAGRunSummary
)

// ArtifactTextPreviewMaxBytesForTest exposes the artifact preview size limit to external-package tests.
const ArtifactTextPreviewMaxBytesForTest = artifactTextPreviewMaxBytes

// NextRunProjectionForTest returns the API next-run projector for external-package tests.
func NextRunProjectionForTest(ctx context.Context, a *API) func(*ir.DAG, time.Time) time.Time {
	return a.nextRunProjection(ctx)
}

// WithSandboxEndWaitForTest sets how long a stop or a deletion of a
// sandbox waits for its end before it answers that the end goes on.
func WithSandboxEndWaitForTest(wait time.Duration) APIOption {
	return func(a *API) { a.sandboxEndWait = wait }
}

// WithServiceDAGsClockForTest sets the clock that decides when the service
// DAG list reads the DAG directory again.
func WithServiceDAGsClockForTest(now func() time.Time) APIOption {
	return func(a *API) {
		a.serviceDAGReads.now = now
	}
}

// WithConnectionAttentionClockForTest sets the clock that the attention
// count compares refresh token expiries with.
func WithConnectionAttentionClockForTest(now func() time.Time) APIOption {
	return func(a *API) {
		a.attention.now = now
	}
}

// WithRunSortDAGLimitForTest sets how many matching DAGs the status and
// lastRun sorts read before they fall back to the name sort.
func WithRunSortDAGLimitForTest(limit int) APIOption {
	return func(a *API) {
		a.runSortDAGLimit = limit
	}
}

// WithLocalhostOrigin returns ctx as the API's middleware leaves it for a
// request from this host that reached the server directly at origin.
func WithLocalhostOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(context.WithValue(ctx, localhostOriginKey{}, origin), sameHostKey{}, true)
}

// WithNamespacesForTest gives an API the namespace collaborators that a server
// always wires: a registry that holds the default namespace alone, served by
// the API itself, and webhook namespaces that hold no other namespace.
func WithNamespacesForTest(t *testing.T) APIOption {
	t.Helper()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	return func(a *API) {
		self := func(namespace.Namespace) (*API, bool) { return a, true }
		dags := func(namespace.Namespace) (*persis.DAGRepository, bool) { return a.dagRepository, true }
		noLibrary := func(namespace.Namespace) (*API, bool) { return nil, false }
		WithNamespaceAPIs(registry, self, dags, noLibrary)(a)
		WithWebhookNamespaces(noWebhookNamespaces{})(a)
	}
}

// noWebhookNamespaces holds no namespace other than the default one.
type noWebhookNamespaces struct{}

func (noWebhookNamespaces) Get(_ context.Context, name string) (*WebhookNamespace, error) {
	return nil, fmt.Errorf("%w: %q", namespace.ErrNotFound, name)
}

func (noWebhookNamespaces) Migrated(context.Context, string) (*WebhookNamespace, error) {
	return nil, nil
}

func (noWebhookNamespaces) Library(context.Context, string) (bool, error) {
	return false, nil
}

// ExternalActionsForTest returns the actions that the external authorization
// policy is asked for operation, which swagger describes.
func ExternalActionsForTest(swagger *openapi3.T, operation string) []extauthz.Action {
	checks, listed := externalOperations[operation]
	if !listed {
		checks = derivedExternalChecks(swagger)[operation]
	}
	actions := make([]extauthz.Action, 0, len(checks))
	for _, check := range checks {
		actions = append(actions, check.action)
	}
	return actions
}
