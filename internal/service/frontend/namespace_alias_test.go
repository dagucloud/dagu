// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Requests of releases with projects reach the namespace they name: project
// in the query stands for namespace and /projects for /namespaces. A request
// that names two different namespaces is refused.
func TestNamespaceAliases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target, wantURI string
		wantStatus            int
	}{
		{name: "LegacyParam", target: "/api/v1/dags?project=ops&limit=5", wantURI: "/api/v1/dags?limit=5&namespace=ops", wantStatus: http.StatusOK},
		{name: "SameValues", target: "/api/v1/dags?project=ops&namespace=ops", wantURI: "/api/v1/dags?namespace=ops", wantStatus: http.StatusOK},
		{name: "DifferentValues", target: "/api/v1/dags?project=ops&namespace=web", wantStatus: http.StatusBadRequest},
		{name: "LegacyPath", target: "/api/v1/projects/ops", wantURI: "/api/v1/namespaces/ops", wantStatus: http.StatusOK},
		{name: "LegacyStream", target: "/api/v1/events/stream?project=ops", wantURI: "/api/v1/events/stream?namespace=ops", wantStatus: http.StatusOK},
		{name: "OutsideAPI", target: "/dags?project=ops", wantURI: "/dags?project=ops", wantStatus: http.StatusOK},
		{name: "NewParam", target: "/api/v1/dags?namespace=ops", wantURI: "/api/v1/dags?namespace=ops", wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got string
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.URL.RequestURI() })
			rec := httptest.NewRecorder()
			namespaceAliases("/api/v1")(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.target, nil))
			assert.Equal(t, tc.wantStatus, rec.Code)
			assert.Equal(t, tc.wantURI, got)
		})
	}
}
