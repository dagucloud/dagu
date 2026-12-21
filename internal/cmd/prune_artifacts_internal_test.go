// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPruneArtifactsSharedRoot proves that a sweep keeps the artifacts of the
// runs of every namespace and of their library DAGs, ephemeral runs included,
// whichever namespace the command addresses, on an explicit root and on the
// addressed namespace's own.
// It sets the environment, so it does not run in parallel.
func TestPruneArtifactsSharedRoot(t *testing.T) {
	t.Setenv(runenv.EnvKeyNamespace, "")

	for _, tc := range []struct {
		name     string
		explicit bool
	}{
		{name: "ExplicitRoot", explicit: true},
		{name: "NamespaceRoot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newNamespacesHome(t, true)
			args := []string{"prune-artifacts", "--namespace", "default", "--yes"}
			root := t.TempDir()
			if tc.explicit {
				args = append(args, "--root", root)
			} else {
				c, err := NewContext(h.command(t, "prune-artifacts", "default"), nil)
				require.NoError(t, err)
				root = c.namespacePaths().ArtifactDir
			}

			record := func(namespaceName string, library bool, dagName, dagRunID string, opts persis.DAGRunCreateAttemptOptions) string {
				t.Helper()
				c, err := NewContext(h.command(t, "prune-artifacts", namespaceName), nil)
				require.NoError(t, err)
				repo := c.namespaceStores.DAGRunRepository
				if library {
					repo, _ = c.namespaceStores.LibraryRuns()
				}
				dag := &ir.DAG{Name: dagName}
				attempt, err := repo.CreateAttempt(context.Background(), dag, time.Now(), dagRunID, opts)
				require.NoError(t, err)
				require.NoError(t, attempt.Open(context.Background()))
				require.NoError(t, attempt.Write(context.Background(), ir.DAGRunStatus{
					Name: dagName, DAGRunID: dagRunID, Status: ir.Succeeded,
				}))
				require.NoError(t, attempt.Close(context.Background()))
				return pruneTestArtifactDir(t, root, dagName, dagRunID)
			}
			weather := record("weather", false, "forecast", "forecast-run", persis.DAGRunCreateAttemptOptions{})
			ephemeral := record("weather", false, "probe", "probe-run", persis.DAGRunCreateAttemptOptions{Ephemeral: true})
			library := record("intraday", true, "score", "score-run", persis.DAGRunCreateAttemptOptions{})
			gone := pruneTestArtifactDir(t, root, "gone", "gone-run")

			_, _, err := h.runDagu(t, []*cobra.Command{PruneArtifacts()}, args...)
			require.NoError(t, err)

			assert.DirExists(t, weather)
			assert.DirExists(t, ephemeral)
			assert.DirExists(t, library)
			assert.NoDirExists(t, gone)
		})
	}
}

// pruneTestArtifactDir creates an artifact directory under root the way a run
// does, old enough to clear every cutoff the command uses.
func pruneTestArtifactDir(t *testing.T, root, dagName, dagRunID string) string {
	t.Helper()
	dir, err := artifactpath.NewRunDir(
		context.Background(), root, "", dagName, dagRunID, time.Now().UTC().Add(-72*time.Hour))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "out.txt"), []byte("x"), 0o600))
	return dir
}
