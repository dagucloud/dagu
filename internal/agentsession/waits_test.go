// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentsession

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/test/nettest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func browserServer(t *testing.T) *httptest.Server {
	t.Helper()
	devtools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"webSocketDebuggerUrl":"ws://127.0.0.1/devtools/browser/x"}`)
	}))
	t.Cleanup(devtools.Close)
	return devtools
}

// A waiting browser step can be answered only while its browser is open,
// unexpired, and reachable. A browser that answers with an error is neither
// open nor known to be gone.
func TestBrowserWaits(t *testing.T) {
	t.Parallel()

	devtools := browserServer(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(failing.Close)
	const unreachable = "http://" + nettest.RefusedAddr

	now := time.Now()
	for _, test := range []struct {
		name    string
		record  *browserhost.Record
		want    bool
		wantErr bool
	}{
		{name: "open", record: &browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(time.Hour), CDPURL: devtools.URL}, want: true},
		{name: "no record"},
		{name: "expired", record: &browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(-time.Minute), CDPURL: devtools.URL}},
		{name: "unreachable", record: &browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(time.Hour), CDPURL: unreachable}},
		{name: "running", record: &browserhost.Record{State: browserhost.StateRunning, Deadline: now.Add(time.Hour), CDPURL: devtools.URL}},
		{name: "unknown", record: &browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(time.Hour), CDPURL: failing.URL}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			if test.record != nil {
				record := *test.record
				record.DAGName, record.DAGRunID, record.StepName = "orders", "run-1", "login"
				record.ID = browserhost.StepKey(host.Run{DAGName: "orders", DAGRunID: "run-1"}, "", "login").ID
				require.NoError(t, browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName)).Save(record))
			}
			session := &ir.AgentSession{Provider: browserhost.AgentProvider}
			waits, err := Waits(t.Context(), session, host.Run{DAGName: "orders", DAGRunID: "run-1"}, "login", dataDir, nil)
			assert.Equal(t, test.want, waits)
			assert.Equal(t, test.wantErr, err != nil, "error: %v", err)
		})
	}
}

// Write the old filenames independently of the current stores. An answer
// after an upgrade must still reach only the run that asked.
func TestLegacyWaits(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	devtools := browserServer(t)
	deadline := time.Now().Add(time.Hour)
	browserID := fmt.Sprintf("%x", sha256.Sum256([]byte("run-1\x00\x00login")))[:32]
	browsers := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
	dir := filepath.Join(dataDir, computerhost.DataDirName, "sessions")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	computerID := fmt.Sprintf("%x", sha256.Sum256([]byte("run-1\x00login")))[:32]
	for _, tc := range []struct {
		dag, run, step, namespace string
		library, want             bool
	}{
		{"orders", "run-1", "login", "", false, true},
		{"returns", "run-1", "login", "", false, false},
		{"orders", "other", "login", "", false, false},
		{"orders", "run-1", "other", "", false, false},
		{"orders", "run-1", "login", "ops", false, false},
		{"orders", "run-1", "login", "default", true, false},
	} {
		require.NoError(t, browsers.Save(browserhost.Record{
			ID: browserID, DAGName: tc.dag, DAGRunID: tc.run, StepName: tc.step, Namespace: tc.namespace, Library: tc.library,
			State: browserhost.StateDetached, Deadline: deadline, CDPURL: devtools.URL,
		}))
		record := map[string]any{"dagName": tc.dag, "dagRunId": tc.run, "stepName": tc.step, "deadline": deadline}
		if tc.namespace != "" {
			record["namespace"], record["library"] = tc.namespace, tc.library
		}
		require.NoError(t, fileutil.WriteJSONAtomic(filepath.Join(dir, computerID+".json"), record, 0o600))
		for _, provider := range []string{browserhost.AgentProvider, computerhost.AgentProvider} {
			session := &ir.AgentSession{Provider: provider}
			waits, err := Waits(t.Context(), session, host.Run{DAGName: "orders", DAGRunID: "run-1", Namespace: "DeFaUlT"}, "login", dataDir, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.want, waits, "%s: %+v", provider, tc)
		}
	}
}

func TestLegacyWorker(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	store := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
	deadline := time.Now().Add(time.Hour).UTC()
	record := browserhost.Record{
		ID: host.RecordID("run-1", "", "login"), DAGName: "orders", DAGRunID: "run-1", StepName: "login",
		State: browserhost.StateDetached, Deadline: deadline, CDPURL: browserServer(t).URL,
	}
	require.NoError(t, store.Save(record))
	run := host.Run{Namespace: "ops", Library: true, DAGName: "orders", DAGRunID: "run-1"}
	check := func(expiry string, want bool) {
		t.Helper()
		session := &ir.AgentSession{Provider: browserhost.AgentProvider, Interactions: []ir.AgentInteraction{{ExpiresAt: expiry}}}
		waits, err := Waits(t.Context(), session, run, "login", dataDir, nil)
		require.NoError(t, err)
		assert.Equal(t, want, waits, expiry)
	}
	check("", false)
	check(deadline.Add(time.Nanosecond).Format(time.RFC3339Nano), false)
	check(deadline.Format(time.RFC3339Nano), true)
	record.Namespace = "billing"
	require.NoError(t, store.Save(record))
	check(deadline.Format(time.RFC3339Nano), false)
}

func TestWaitingChild(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	root := host.Run{Namespace: "ops", DAGName: "batch", DAGRunID: "root"}
	child := host.Run{Namespace: "ops", DAGName: "orders", DAGRunID: "child"}
	deadline := time.Now().Add(time.Hour)
	browsers := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
	record := browserhost.Record{
		ID: browserhost.StepKey(child, "", "login").ID, Namespace: child.Namespace, DAGName: child.DAGName, DAGRunID: child.DAGRunID,
		RootDAGName: root.DAGName, RootDAGRunID: root.DAGRunID, StepName: "login",
		State: browserhost.StateDetached, Deadline: deadline, CDPURL: browserServer(t).URL,
	}
	require.NoError(t, browsers.Save(record))
	computers := computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName))
	require.NoError(t, computers.Save(computerhost.Record{
		Run: child, StepName: "login", Deadline: deadline, RootDAGName: root.DAGName, RootDAGRunID: root.DAGRunID,
	}))
	for _, provider := range []string{browserhost.AgentProvider, computerhost.AgentProvider} {
		session := &ir.AgentSession{Provider: provider}
		for _, name := range []string{"orders", "returns"} {
			target := child
			target.DAGName = name
			waits, err := Waits(t.Context(), session, target, "login", dataDir, nil)
			require.NoError(t, err)
			assert.Equal(t, name == child.DAGName, waits, provider)
		}
		check := func(owner host.Run, want bool) {
			t.Helper()
			waits, err := WaitsChild(t.Context(), session, owner, child.DAGRunID, "login", dataDir, nil)
			require.NoError(t, err)
			assert.Equal(t, want, waits, "%s: %+v", provider, owner)
		}
		check(root, true)
		other := root
		other.DAGRunID = "other"
		check(other, false)
		other = root
		other.Library = true
		check(other, false)
		other = root
		other.Namespace = "billing"
		check(other, false)
	}
	record.CDPURL = "http://" + nettest.RefusedAddr
	require.NoError(t, browsers.Save(record))
	waits, err := WaitsChild(t.Context(), &ir.AgentSession{Provider: browserhost.AgentProvider}, root, child.DAGRunID, "login", dataDir, nil)
	require.NoError(t, err)
	assert.False(t, waits)
}

// Before records named their namespace, the pause and its question
// already shared the same deadline, down to the nanosecond.
func TestLegacyDeadline(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, computerhost.DataDirName, "sessions")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	id := fmt.Sprintf("%x", sha256.Sum256([]byte("run-1\x00post")))[:32]
	deadline := time.Now().Add(time.Hour).UTC()
	path := filepath.Join(dir, id+".json")
	record := map[string]any{"dagName": "orders", "dagRunId": "run-1", "stepName": "post", "deadline": deadline}
	require.NoError(t, fileutil.WriteJSONAtomic(path, record, 0o600))
	check := func(expires time.Time, want bool) {
		t.Helper()
		session := &ir.AgentSession{Provider: computerhost.AgentProvider, Interactions: []ir.AgentInteraction{
			{ExpiresAt: expires.Format(time.RFC3339Nano)},
		}}
		waits, err := Waits(t.Context(), session, host.Run{DAGName: "orders", DAGRunID: "run-1", Namespace: "ops", Library: true}, "post", dataDir, nil)
		require.NoError(t, err)
		assert.Equal(t, want, waits)
	}
	check(deadline, true)
	check(deadline.Add(time.Nanosecond), false)
	record["namespace"], record["library"] = "", false
	require.NoError(t, fileutil.WriteJSONAtomic(path, record, 0o600))
	check(deadline, false)
	record["namespace"], record["library"] = "other", true
	require.NoError(t, fileutil.WriteJSONAtomic(path, record, 0o600))
	check(deadline, false)
}

// A paused computer step can be answered until its ask deadline.
func TestComputerWaits(t *testing.T) {
	t.Parallel()

	now := time.Now()
	for _, test := range []struct {
		name     string
		deadline *time.Time
		want     bool
	}{
		{name: "waiting", deadline: new(now.Add(time.Hour)), want: true},
		{name: "no record"},
		{name: "expired", deadline: new(now.Add(-time.Minute))},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			if test.deadline != nil {
				record := computerhost.Record{DAGName: "orders", DAGRunID: "run-1", StepName: "post", Deadline: *test.deadline}
				require.NoError(t, computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName)).Save(record))
			}
			session := &ir.AgentSession{Provider: computerhost.AgentProvider}
			waits, err := Waits(t.Context(), session, host.Run{DAGName: "orders", DAGRunID: "run-1"}, "post", dataDir, nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, waits)
		})
	}
}
