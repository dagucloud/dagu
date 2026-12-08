// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestPreviewChangesNothing proves Spec 102 "Preview". On v2, workspace
// billing has the DAG invoices, which has run, and the DAG typo has a label
// that names no workspace. While the v2 server still serves the install,
// dagu migrate workspaces with projects on names project billing, its file
// that runs in place, the run directory that moves, and typo, which stops
// loading, and exits 0. It changes no file of the install. The first start
// then makes the project it named. With projects off, the command does not
// exist.
func TestPreviewChangesNothing(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	// The preview names each file with its symbolic links resolved.
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(tmp, "dagu")
	v2 := []string{"DAGU_HOME=" + home}
	v3 := append([]string{"DAGU_EXPERIMENTAL_PROJECTS=true"}, v2...)
	invoices := writeDAGFile(t, filepath.Join(home, "dags", "invoices.yaml"),
		"labels:\n  - workspace: billing\nsteps:\n  - run: echo invoices\n")
	typo := writeDAGFile(t, filepath.Join(home, "dags", "typo.yaml"),
		"labels:\n  - workspace: nowhere\nsteps:\n  - run: echo typo\n")
	dagu.RunWithEnv(v2, "start", invoices).ExpectExitCode(0)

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
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(v2, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	send(t, "POST", base+"/workspaces", `{"name":"billing"}`)
	requirePreview()
	server.Stop()

	before := fileTree(t, home)
	requirePreview()
	require.Equal(t, before, fileTree(t, home), "the preview changed the install")

	remote := dagu.RunWithEnv(v3, "--context", "prod", "migrate", "workspaces")
	require.NotEqual(t, 0, remote.ExitCode())
	requireOutput(t, remote, "only supports the local context")

	off := dagu.RunWithEnv(v2, "migrate", "workspaces")
	require.NotEqual(t, 0, off.ExitCode())
	requireOutput(t, off, `unknown command "migrate"`)

	list := dagu.RunWithEnv(v3, "project", "list")
	list.ExpectExitCode(0)
	require.Contains(t, list.Stdout(), "billing")
	done := dagu.RunWithEnv(v3, "migrate", "workspaces")
	done.ExpectExitCode(0)
	require.Contains(t, done.Stdout(), "already migrated")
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
