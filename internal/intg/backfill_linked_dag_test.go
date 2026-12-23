// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	filebackfill "github.com/dagucloud/dagu/v2/internal/persis/file/backfill"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// A backfill of a DAG behind links records the DAG's entry in the DAG
// directory, and keeps it when the command line resumes it.
func TestBackfillOfLinkedDAG(t *testing.T) {
	server := test.SetupServer(t, test.WithCaptureLoggingOutput(), test.WithConfigMutator(func(cfg *config.Config) {
		cfg.WorkloadIdentityEnabled = true
		cfg.Identity.PublicURL = "https://dagu.example.com/ops"
	}))
	dags := server.Config.Paths.DAGsDir
	entry := filepath.Join(dags, "etl.yaml")
	require.NoError(t, os.MkdirAll(filepath.Join(dags, "..data-v1"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dags, "..data-v1", "etl.yaml"),
		[]byte("schedule: \"0 2 * * *\"\nsteps:\n  - run: echo ok\n"), 0o600))
	if err := os.Symlink(filepath.Join("..data-v1", "etl.yaml"), entry); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}

	var submitted api.BackfillSubmitResponse
	server.Client().Post("/api/v1/dags/etl/backfills", api.BackfillRequest{From: new("2025-10-01"), To: new("2025-10-02")}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &submitted)
	require.NotNil(t, submitted.Backfill)
	id := submitted.Backfill.Id
	store := filebackfill.New(filebackfill.Dir(server.Config.Paths.DataDir))
	check := func(generation int) {
		t.Helper()
		record, err := store.Get(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, generation, record.Generation)
		assert.Equal(t, entry, record.SourceFile)
		assert.Equal(t, entry, record.DAGFile)
	}
	check(0)

	server.Client().Post("/api/v1/backfills/"+id+"/cancel", map[string]any{}).ExpectStatus(http.StatusOK).Send(t)
	test.Command{Helper: server.Helper}.RunCommand(t, cmd.Backfill(), test.CmdTest{Args: []string{"backfill", "resume", "--yes", id}})
	check(1)
}
