// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/stretchr/testify/require"
)

func TestMCPAuditSeedMiddlewareDefaultsWorkspace(t *testing.T) {
	t.Parallel()

	srv := &Server{}
	handler := srv.mcpAuditSeedMiddleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		source, ok := audit.SourceContextFromContext(r.Context())
		require.True(t, ok)
		require.Equal(t, "default", source.RequestedWorkspace)
		require.Equal(t, "default", source.ResolvedWorkspace)
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mcp", nil))
}

func TestCredentialTypeFromRequestUsesDocumentedValues(t *testing.T) {
	t.Parallel()

	basicReq := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	basicReq.SetBasicAuth("admin", "secret")
	require.Equal(t, "basic", credentialTypeFromRequest(basicReq))

	apiKeyReq := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	apiKeyReq.Header.Set("Authorization", "Bearer dagu_invalid")
	require.Equal(t, "api_key", credentialTypeFromRequest(apiKeyReq))

	// The authentication scheme is case-insensitive.
	lowerReq := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	lowerReq.Header.Set("Authorization", "bearer dagu_invalid")
	require.Equal(t, "api_key", credentialTypeFromRequest(lowerReq))

	jwtReq := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	jwtReq.Header.Set("Authorization", "Bearer jwt-token")
	require.Equal(t, "jwt", credentialTypeFromRequest(jwtReq))

	require.Equal(t, "none", credentialTypeFromRequest(httptest.NewRequest(http.MethodGet, "/mcp", nil)))
}
