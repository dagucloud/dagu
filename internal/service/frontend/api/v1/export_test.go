// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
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

// WithProjectsForTest gives an API the project collaborators that a server
// always wires: a registry that holds the default project alone, served by
// the API itself, and webhook projects that hold no other project.
func WithProjectsForTest(t *testing.T) APIOption {
	t.Helper()
	registry := projectregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	return func(a *API) {
		self := func(project.Project) (*API, bool) { return a, true }
		dags := func(project.Project) (*persis.DAGRepository, bool) { return a.dagRepository, true }
		noLibrary := func(project.Project) (*API, bool) { return nil, false }
		WithProjectAPIs(registry, self, dags, noLibrary)(a)
		WithWebhookProjects(noWebhookProjects{})(a)
	}
}

// noWebhookProjects holds no project other than the default one.
type noWebhookProjects struct{}

func (noWebhookProjects) Get(_ context.Context, name string) (*WebhookProject, error) {
	return nil, fmt.Errorf("%w: %q", project.ErrNotFound, name)
}

func (noWebhookProjects) Migrated(context.Context, string) (*WebhookProject, error) {
	return nil, nil
}

func (noWebhookProjects) Library(context.Context, string) (bool, error) {
	return false, nil
}
