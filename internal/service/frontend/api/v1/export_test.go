// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/getkin/kin-openapi/openapi3"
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
