// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPreviewChangesNothing proves Spec 102 "Preview". On v2, workspace
// billing has the DAG invoices, which has run, and the DAG typo has a label
// that names no workspace. dagu migrate workspaces names namespace billing,
// its file that runs in place, the run directory that moves, and typo,
// which stops loading, and exits 0. It changes no file of the install. The
// first start then makes the namespace it named, and the command and the API
// then serve the report the first start recorded. The command also says until
// when dagu migrate undo gives the data back to v2.
func TestPreviewChangesNothing(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	// The preview names each file with its symbolic links resolved.
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(tmp, "dagu")
	v3 := []string{"DAGU_HOME=" + home}
	invoices := writeDAGFile(t, filepath.Join(home, "dags", "invoices.yaml"),
		"labels:\n  - workspace: billing\nsteps:\n  - run: echo invoices\n")
	typo := writeDAGFile(t, filepath.Join(home, "dags", "typo.yaml"),
		"labels:\n  - workspace: nowhere\nsteps:\n  - run: echo typo\n")
	v2 := newV2Install(t, home)
	v2.workspace(t, "billing")
	v2.run(t, invoices)

	requirePreview := func() {
		t.Helper()
		preview := dagu.RunWithEnv(v3, "migrate", "workspaces")
		preview.ExpectExitCode(0)
		// The text wraps long lines between words, so each path is read
		// whole from the words of the output.
		words := strings.Fields(preview.Stdout())
		for _, want := range []string{"billing", invoices, typo, filepath.Join(home, "data", "dag-runs")} {
			require.Contains(t, words, want, preview.Stdout())
		}
	}
	before := fileTree(t, home)
	requirePreview()
	require.Equal(t, before, fileTree(t, home), "the preview changed the install")

	remote := dagu.RunWithEnv(v3, "--context", "prod", "migrate", "workspaces")
	require.NotEqual(t, 0, remote.ExitCode())
	requireOutput(t, remote, "only supports the local context")

	list := dagu.RunWithEnv(v3, "namespace", "list")
	list.ExpectExitCode(0)
	require.Contains(t, list.Stdout(), "billing")
	done := dagu.RunWithEnv(v3, "migrate", "workspaces")
	done.ExpectExitCode(0)
	require.Contains(t, done.Stdout(), "already migrated")
	require.Contains(t, done.Stdout(), "dagu migrate undo gives the data back to Dagu v2.")
	words := strings.Fields(done.Stdout())
	for _, want := range []string{"billing", invoices, typo} {
		require.Contains(t, words, want, done.Stdout())
	}

	port := harness.FreePort(t)
	server := dagu.StartWithEnv(v3, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	code, body := get(t, base+"/namespaces/migration-report")
	require.Equal(t, http.StatusOK, code, body)
	var report migrationReport
	require.NoError(t, json.Unmarshal([]byte(body), &report))
	require.Len(t, report.Namespaces, 1)
	assert.Equal(t, "billing", report.Namespaces[0].Name)
	assert.True(t, report.lists("unsettled-label", typo), body)
}

// TestMigrationWritesBaseConfig proves Spec 102 "Base Config of Migrated
// Namespaces". On v2, workspace billing had a base config of its own over the
// global one. The preview names the base.yaml that namespace billing gets,
// and the first start writes it. A run of billing then has the settings of
// both v2 files, and a later change to either does not reach it.
func TestMigrationWritesBaseConfig(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(tmp, "dagu")
	v3 := []string{"DAGU_HOME=" + home}
	out := filepath.Join(tmp, "out")
	writeDAGFile(t, filepath.Join(home, "dags", "invoices.yaml"), fmt.Sprintf(
		"labels:\n  - workspace: billing\nsteps:\n  - run: printf '%%s' \"${REGION:-}/${TIER:-}\" > '%s'\n", filepath.ToSlash(out)))
	global := writeDAGFile(t, filepath.Join(home, "base.yaml"), "env:\n  - REGION: eu\n  - TIER: shared\n")
	own := writeDAGFile(t, filepath.Join(home, "dags", "workspaces", "billing", "base.yaml"), "env:\n  - TIER: billing\n")
	newV2Install(t, home).workspace(t, "billing")
	base := filepath.Join(home, "namespaces", "billing", "base.yaml")
	requireRecorded := func(want string) {
		t.Helper()
		dagu.RunWithEnv(v3, "start", "--namespace", "billing", "invoices").ExpectExitCode(0)
		data, err := os.ReadFile(out)
		require.NoError(t, err)
		require.Equal(t, want, string(data))
	}

	preview := dagu.RunWithEnv(v3, "migrate", "workspaces")
	preview.ExpectExitCode(0)
	require.Contains(t, strings.Fields(preview.Stdout()), base, preview.Stdout())
	require.NoFileExists(t, base)

	requireRecorded("eu/billing")
	require.FileExists(t, base)

	for _, path := range []string{global, own} {
		require.NoError(t, os.WriteFile(path, []byte("env:\n  - REGION: us\n  - TIER: changed\n"), 0o600))
	}
	requireRecorded("eu/billing")
}

// migrationReport is the part of the migration report the API returns that
// the tests read.
type migrationReport struct {
	Namespaces []struct {
		Name string `json:"name"`
	} `json:"namespaces"`
	Attention []struct {
		Kind  string   `json:"kind"`
		Items []string `json:"items"`
	} `json:"attention"`
}

// lists reports whether the group of kind has an item about path.
func (r migrationReport) lists(kind, path string) bool {
	for _, group := range r.Attention {
		if group.Kind != kind {
			continue
		}
		for _, item := range group.Items {
			if strings.HasPrefix(item, path) {
				return true
			}
		}
	}
	return false
}

// fileTree returns the size and modification time of each file and
// directory below root, by path.
func fileTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// A directory listing on Windows reports the times NTFS keeps in the
		// parent directory, which it updates some time after a change;
		// Lstat reads the file's own.
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		tree[path] = fmt.Sprintf("%v %d %s", info.Mode(), info.Size(), info.ModTime().Format(time.RFC3339Nano))
		return nil
	}))
	return tree
}
