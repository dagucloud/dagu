// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

const (
	// namespaceQueryParam is the query parameter that names the namespace of
	// an API request or an event stream.
	namespaceQueryParam = "namespace"
	// legacyNamespaceQueryParam named it in releases with projects.
	legacyNamespaceQueryParam = "project"
)

// namespaceAliases serves the requests under apiBasePath that releases with
// projects made as their new form: project in the query stands for
// namespace, and /projects in the path for /namespaces. A request that gives
// project and namespace with different values gets 400, so that it never
// reaches another namespace than the one it means.
func namespaceAliases(apiBasePath string) func(http.Handler) http.Handler {
	base := strings.TrimRight(apiBasePath, "/")
	legacyPath, newPath := base+"/projects", base+"/namespaces"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			legacyRequest := r.URL.Path == legacyPath || strings.HasPrefix(r.URL.Path, legacyPath+"/")
			query := r.URL.Query()
			legacy, named := query[legacyNamespaceQueryParam]
			if !named && !legacyRequest || !strings.HasPrefix(r.URL.Path, base+"/") {
				next.ServeHTTP(w, r)
				return
			}
			u := *r.URL
			if named {
				if current, ok := query[namespaceQueryParam]; ok && !slices.Equal(current, legacy) {
					writeBadRequest(w, "project and namespace name different namespaces; send namespace alone")
					return
				}
				query[namespaceQueryParam] = legacy
				delete(query, legacyNamespaceQueryParam)
				u.RawQuery = query.Encode()
			}
			if legacyRequest {
				u.Path = newPath + strings.TrimPrefix(r.URL.Path, legacyPath)
				u.RawPath = ""
			}
			aliased := r.Clone(r.Context())
			aliased.URL = &u
			aliased.RequestURI = u.RequestURI()
			next.ServeHTTP(w, aliased)
		})
	}
}

// writeBadRequest answers 400 with message in the body of an API error.
func writeBadRequest(w http.ResponseWriter, message string) {
	body, _ := json.Marshal(map[string]string{"code": "bad_request", "message": message})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write(body)
}
