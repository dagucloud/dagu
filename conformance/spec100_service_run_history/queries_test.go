// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec100_service_run_history_test

import (
	"net/http"
	"net/url"
	"testing"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/stretchr/testify/assert"
)

var routes = []string{"samples", "events", "availability"}

// The three routes of the run history answer from the server alone:
//   - A DAG that is not a service DAG and has no run history gets 404 with
//     the name of the DAG, and a DAG that does not exist gets 404.
//   - A service DAG that never ran has an empty history: 200 with no bucket,
//     no event and counts of 0.
//   - A query parameter out of its range, or from after to, gets 400.
func TestRunHistoryQueries(t *testing.T) {
	t.Parallel()
	p := newProject(t, "plain")
	p.startServer()

	for _, route := range routes {
		e := getJSON[api.Error](p, http.StatusNotFound, "/dags/plain/run-history/"+route, nil)
		assert.Equal(t, api.ErrorCodeNotFound, e.Code, route)
		assert.Equal(t, "DAG plain has no run history", e.Message, route)

		code, _ := p.get("/dags/missing/run-history/"+route, nil)
		assert.Equal(t, http.StatusNotFound, code, route)
	}

	assert.Empty(t, p.samples("service_idle", nil).Buckets, "a service DAG that never ran has no bucket")
	assert.Empty(t, p.events("service_idle", nil).Events, "a service DAG that never ran has no event")
	a := p.availability("service_idle")
	assert.Zero(t, a.TotalCount)
	assert.Zero(t, a.Streak)
	assert.Nil(t, a.LastFailureAt)
	for _, w := range a.Windows {
		assert.Zero(t, w.Count, "window %s", w.Window)
		assert.Nil(t, w.Availability, "window %s", w.Window)
	}

	bad := []struct {
		route string
		query url.Values
	}{
		{"samples", url.Values{"points": {"9"}}},
		{"samples", url.Values{"points": {"2001"}}},
		{"samples", url.Values{"points": {"many"}}},
		{"samples", url.Values{"from": {"yesterday"}}},
		{"samples", url.Values{"from": {"2026-02-01T00:00:00Z"}, "to": {"2026-01-01T00:00:00Z"}}},
		{"events", url.Values{"limit": {"0"}}},
		{"events", url.Values{"limit": {"501"}}},
		{"events", url.Values{"from": {"2026-02-01T00:00:00Z"}, "to": {"2026-01-01T00:00:00Z"}}},
		{"events", url.Values{"before": {"bad"}}},
	}
	for _, tt := range bad {
		code, body := p.get("/dags/service_idle/run-history/"+tt.route, tt.query)
		assert.Equal(t, http.StatusBadRequest, code, "%s?%s: %s", tt.route, tt.query.Encode(), body)
	}
}
