// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestConfigQueueAdmitsAcrossNamespaces proves Spec 102 "Queues": the runs of
// every namespace that use a queue defined in config.yaml wait in one store
// in <data_dir>/server/, and the queue's one limit holds across namespaces,
// so with a limit of one the two namespaces' runs never overlap.
func TestConfigQueueAdmitsAcrossNamespaces(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "config.yaml"),
		[]byte("queues:\n  enabled: true\n  config:\n    - name: shared\n      max_active_runs: 1\n"), 0o600))
	marks := t.TempDir()
	for _, p := range []string{"intraday", "day-ahead"} {
		path := filepath.Join(in.home, "namespaces", p, "batch.yaml")
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, "queue: shared\nsteps:\n"+
			"  - run: |\n"+
			"      if [ -e '%[1]s/running' ]; then touch '%[1]s/overlap'; fi\n"+
			"      touch '%[1]s/running'\n"+
			"      sleep 2\n"+
			"      rm '%[1]s/running'\n"+
			"      touch '%[1]s/done-'\"$DAGU_NAMESPACE\"\n",
			filepath.ToSlash(marks)), 0o600))
		in.run(t, "enqueue", "--namespace", p, "batch").ExpectExitCode(0)
	}
	items, err := filepath.Glob(filepath.Join(in.home, "data", "server", "queues", "shared", "item_*.json"))
	require.NoError(t, err)
	require.Len(t, items, 2, "both namespaces' runs wait in the server-wide store")

	env := append(slices.Clone(in.env), fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t)))
	scheduler := in.dagu.StartWithEnv(env, "scheduler")
	t.Cleanup(func() {
		if t.Failed() {
			scheduler.Stop()
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})
	require.Eventually(t, func() bool {
		_, errA := os.Stat(filepath.Join(marks, "done-intraday"))
		_, errB := os.Stat(filepath.Join(marks, "done-day-ahead"))
		return errA == nil && errB == nil
	}, harness.WaitTimeout(t), 100*time.Millisecond, "both queued runs did not finish")
	require.NoFileExists(t, filepath.Join(marks, "overlap"), "the two namespaces' runs ran at once")
}

// TestConfigQueuePageAcrossNamespaces proves Spec 102 "Queues": the page of a
// queue defined in config.yaml lists the waiting runs of every namespace the
// caller can see, each with its namespace, and counts the waiting runs of the
// other namespaces without naming them, the same on every page and on the
// queue list.
func TestConfigQueuePageAcrossNamespaces(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "config.yaml"),
		[]byte("queues:\n  enabled: true\n  config:\n    - name: shared\n      max_active_runs: 1\n"), 0o600))
	queued := "queue: shared\nsteps:\n  - run: echo queued\n"
	for _, rel := range []string{"namespaces/intraday/forecast.yaml", "namespaces/day-ahead/auction.yaml", "dags/cleanup.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(in.home, filepath.FromSlash(rel)), []byte(queued), 0o600))
	}
	for _, run := range [][]string{
		{"intraday", "forecast", "seen-1"},
		{"day-ahead", "auction", "other-1"},
		{"default", "cleanup", "other-2"},
		{"intraday", "forecast", "seen-2"},
	} {
		in.run(t, "enqueue", "--namespace", run[0], "--run-id="+run[2], run[1]).ExpectExitCode(0)
	}

	env := append(slices.Clone(in.env),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	)
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	session := login(t, base)
	require.Eventually(t, func() bool {
		code, _ := authorized(t, http.MethodGet, base+"/dags?namespace=intraday", session, "")
		return code == http.StatusOK
	}, harness.WaitTimeout(t), 50*time.Millisecond)
	code, body := post(t, base+"/api-keys", session, `{"name":"intraday-viewer","role":"viewer",`+
		`"allowedSurfaces":["rest_api"],"attributionClass":"service_account",`+
		`"workspaceAccess":{"all":false,"grants":[]},"namespaceGrants":[{"namespace":"intraday","role":"viewer"}]}`)
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	type page struct {
		Items []struct {
			DagRunID  string `json:"dagRunId"`
			Namespace string `json:"namespace"`
		} `json:"items"`
		NextCursor        string `json:"nextCursor"`
		HiddenQueuedCount int    `json:"hiddenQueuedCount"`
	}
	read := func(path string) (page, string) {
		t.Helper()
		code, body := authorized(t, http.MethodGet, base+path, created.Key, "")
		require.Equal(t, http.StatusOK, code, body)
		var p page
		require.NoError(t, json.Unmarshal([]byte(body), &p))
		return p, body
	}
	first, body1 := read("/queues/shared/items?namespace=intraday&limit=1")
	require.Len(t, first.Items, 1)
	require.Equal(t, "seen-1", first.Items[0].DagRunID)
	require.Equal(t, "intraday", first.Items[0].Namespace)
	require.Equal(t, 2, first.HiddenQueuedCount)
	require.NotEmpty(t, first.NextCursor)
	second, body2 := read("/queues/shared/items?namespace=intraday&limit=1&cursor=" + url.QueryEscape(first.NextCursor))
	require.Len(t, second.Items, 1)
	require.Equal(t, "seen-2", second.Items[0].DagRunID)
	require.Equal(t, 2, second.HiddenQueuedCount, "every page counts the whole queue")
	for _, hidden := range []string{"other-1", "other-2", "auction", "cleanup", "day-ahead"} {
		require.NotContains(t, body1+body2, hidden)
	}

	code, body = authorized(t, http.MethodGet, base+"/queues?namespace=intraday", created.Key, "")
	require.Equal(t, http.StatusOK, code, body)
	var list struct {
		Queues []struct {
			Name              string `json:"name"`
			QueuedCount       int    `json:"queuedCount"`
			HiddenQueuedCount int    `json:"hiddenQueuedCount"`
		} `json:"queues"`
		Summary struct {
			TotalHiddenQueued int `json:"totalHiddenQueued"`
		} `json:"summary"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Queues, 1)
	require.Equal(t, "shared", list.Queues[0].Name)
	require.Equal(t, 2, list.Queues[0].QueuedCount)
	require.Equal(t, 2, list.Queues[0].HiddenQueuedCount)
	require.Equal(t, 2, list.Summary.TotalHiddenQueued)
	require.NotContains(t, body, "other-")
}
