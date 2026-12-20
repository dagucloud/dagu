// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dagSearchHits returns each result of every page of a DAG search from
// path, as namespace/fileName, and the number of pages.
func dagSearchHits(t *testing.T, server test.Server, token, path string) ([]string, int) {
	t.Helper()
	var hits []string
	cursor := ""
	for pages := 1; ; pages++ {
		next := path
		if cursor != "" {
			next += "&cursor=" + url.QueryEscape(cursor)
		}
		var body api.DAGSearchFeedResponse
		server.Client().Get(next).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
		for _, item := range body.Results {
			require.NotNil(t, item.Project, item.FileName)
			hits = append(hits, *item.Project+"/"+item.FileName)
		}
		if !body.HasMore {
			return hits, pages
		}
		require.NotNil(t, body.NextCursor)
		cursor = *body.NextCursor
	}
}

// A DAG search that names no namespace reads every namespace the caller can
// see and pages through them in namespace order. A page may end inside a
// namespace, and the next one resumes there (Spec 102 "Search").
func TestNamespaceParam_SearchAcrossNamespaces(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)

	hits, pages := dagSearchHits(t, server, adminToken, "/api/v1/search/dags?q=hello&limit=2")
	assert.Equal(t, []string{"default/cleanup", "infra/etl", "infra/report", "payments/etl"}, hits)
	assert.Equal(t, 2, pages)

	// A cursor resumes only the search that made it.
	var first api.DAGSearchFeedResponse
	server.Client().Get("/api/v1/search/dags?q=hello&limit=1").WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &first)
	require.NotNil(t, first.NextCursor)
	resp := namespaceGet(t, server, adminToken, "/api/v1/search/wiki?q=hello&cursor="+url.QueryEscape(*first.NextCursor))
	assert.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	var infraFirst api.DAGSearchFeedResponse
	server.Client().Get("/api/v1/search/dags?q=hello&limit=1&project=infra").WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &infraFirst)
	require.NotNil(t, infraFirst.NextCursor)
	resp = namespaceGet(t, server, adminToken, "/api/v1/search/dags?q=hello&limit=1&project=payments&cursor="+url.QueryEscape(*infraFirst.NextCursor))
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "continues a search of project infra")
	// The snippets of a result resume only in its namespace.
	require.NotEmpty(t, infraFirst.Results)
	matches := infraFirst.Results[0].NextMatchesCursor
	require.NotNil(t, matches)
	path := "/api/v1/search/dags/" + infraFirst.Results[0].FileName + "/matches?q=hello&cursor=" + url.QueryEscape(*matches)
	server.Client().Get(path + "&project=infra").WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
	resp = namespaceGet(t, server, adminToken, path+"&project=payments")
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "a result of project infra")

	resp = namespaceGet(t, server, adminToken, "/api/v1/search/dags?q=hello&limit=1&cursor="+url.QueryEscape(*infraFirst.NextCursor))
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "search of project infra alone")
	resp = namespaceGet(t, server, adminToken, "/api/v1/search/dags?q=hello&limit=1&project=default&cursor="+url.QueryEscape(*first.NextCursor))
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "every project you can see")

	hits, _ = dagSearchHits(t, server, adminToken, "/api/v1/search/dags?q=hello&project=infra")
	assert.Equal(t, []string{"infra/etl", "infra/report"}, hits)

	viewer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-viewer",
		api.ProjectGrant{Project: "payments", Role: api.UserRoleViewer}))
	hits, _ = dagSearchHits(t, server, viewer.Key, "/api/v1/search/dags?q=hello")
	assert.Equal(t, []string{"payments/etl"}, hits)
}

// A Wiki search that names no namespace reads the wiki of every namespace the
// caller can see.
func TestNamespaceParam_WikiSearchAcrossNamespaces(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	for _, path := range []string{"/api/v1/wiki", "/api/v1/wiki?project=infra"} {
		server.Client().Post(path, api.CreateWikiPageJSONRequestBody{Id: "runbook", Content: "# Runbook\nrestart steps\n"}).
			WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	}

	var body api.WikiPageSearchFeedResponse
	server.Client().Get("/api/v1/search/wiki?q=restart").WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	var hits []string
	for _, item := range body.Results {
		require.NotNil(t, item.Project)
		hits = append(hits, *item.Project+"/"+item.Id)
	}
	assert.Equal(t, []string{"default/runbook", "infra/runbook"}, hits)
}
