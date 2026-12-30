// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/test"
)

// A request to the API with a query parameter that cannot be decoded gets
// 400 instead of running without the parameter.
func TestMalformedQuery(t *testing.T) {
	server := test.SetupServer(t)
	for _, tc := range []struct {
		name, target string
		wantStatus   int
	}{
		{name: "BadEscape", target: "/api/v1/dags?remoteNode=prod%zz", wantStatus: http.StatusBadRequest},
		{name: "CutEscape", target: "/api/v1/dags?remoteNode=100%", wantStatus: http.StatusBadRequest},
		{name: "Semicolon", target: "/api/v1/dags?remoteNode=a;b", wantStatus: http.StatusBadRequest},
		// The rewrite of project to namespace must not drop the other parameter.
		{name: "LegacyNamespace", target: "/api/v1/dags?project=default&remoteNode=prod%zz", wantStatus: http.StatusBadRequest},
		{name: "Stream", target: "/api/v1/events/stream?remoteNode=prod%zz", wantStatus: http.StatusBadRequest},
		{name: "Escaped", target: "/api/v1/dags?name=100%25%3Bb", wantStatus: http.StatusOK},
		{name: "OutsideAPI", target: "/dags?name=100%", wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tcpURL(server)+tc.target, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
		})
	}
}
