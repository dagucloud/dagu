// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentsession

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/computerhost"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A waiting browser step can be answered only while its browser is open,
// unexpired, and reachable. A browser that answers with an error is neither
// open nor known to be gone.
func TestBrowserWaits(t *testing.T) {
	t.Parallel()

	devtools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"webSocketDebuggerUrl":"ws://127.0.0.1/devtools/browser/x"}`)
	}))
	t.Cleanup(devtools.Close)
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
				record.ID = browserhost.RecordID("run-1", "", "login")
				require.NoError(t, browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName)).Save(record))
			}
			session := ir.AgentSessionResource{Provider: browserhost.AgentProvider, StepName: "login"}
			waits, err := Waits(t.Context(), session, "run-1", dataDir, nil)
			assert.Equal(t, test.want, waits)
			assert.Equal(t, test.wantErr, err != nil, "error: %v", err)
		})
	}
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
				record := computerhost.Record{DAGRunID: "run-1", StepName: "post", Deadline: *test.deadline}
				require.NoError(t, computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName)).Save(record))
			}
			session := ir.AgentSessionResource{Provider: computerhost.AgentProvider, StepName: "post"}
			waits, err := Waits(t.Context(), session, "run-1", dataDir, nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, waits)
		})
	}
}
