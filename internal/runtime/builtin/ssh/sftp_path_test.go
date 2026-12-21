// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/sshconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An entry of a downloaded directory lands under the destination at its path
// below the source. An entry that a server names outside the source, as a
// parent path or a sibling that shares a prefix, is refused instead of
// written outside the destination.
func TestDownloadPath(t *testing.T) {
	t.Parallel()

	dest := filepath.Join(t.TempDir(), "dest")
	for _, tc := range []struct {
		name, remoteDir, remotePath, want string
	}{
		{name: "Root", remoteDir: "/data", remotePath: "/data", want: dest},
		{name: "File", remoteDir: "/data", remotePath: "/data/a/b.txt", want: filepath.Join(dest, "a", "b.txt")},
		{name: "TrailingSlash", remoteDir: "/data/", remotePath: "/data/b.txt", want: filepath.Join(dest, "b.txt")},
		{name: "Relative", remoteDir: "data", remotePath: "data/b.txt", want: filepath.Join(dest, "b.txt")},
		{name: "ParentOfRelative", remoteDir: "data", remotePath: "../tmp/evil"},
		{name: "ParentOfAbsolute", remoteDir: "/data", remotePath: "/tmp/evil"},
		{name: "SiblingWithPrefix", remoteDir: "/data", remotePath: "/database/x"},
		{name: "DotDotInside", remoteDir: "data", remotePath: "data/../../x"},
		{name: "CurrentDir", remoteDir: ".", remotePath: "a/b.txt", want: filepath.Join(dest, "a", "b.txt")},
		{name: "ParentOfCurrentDir", remoteDir: ".", remotePath: "../x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := downloadPath(tc.remoteDir, tc.remotePath, dest)
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSFTPExecutor_RelativeLocalPath(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	absLocal := filepath.Join(t.TempDir(), "abs.txt")
	dagClient := &sshconn.Client{}

	for _, tc := range []struct {
		name       string
		workDir    string
		config     map[string]any
		wantSource string
		wantDest   string
	}{
		{
			name:    "UploadRelativeSource",
			workDir: workDir,
			config: map[string]any{
				"direction":   "upload",
				"source":      "dist/app.tar.gz",
				"destination": "releases/app.tar.gz",
			},
			wantSource: filepath.Join(workDir, "dist/app.tar.gz"),
			wantDest:   "releases/app.tar.gz",
		},
		{
			name:    "UploadDefaultDirection",
			workDir: workDir,
			config: map[string]any{
				"source":      "local.txt",
				"destination": "remote.txt",
			},
			wantSource: filepath.Join(workDir, "local.txt"),
			wantDest:   "remote.txt",
		},
		{
			name:    "UploadAbsoluteSource",
			workDir: workDir,
			config: map[string]any{
				"direction":   "upload",
				"source":      absLocal,
				"destination": "releases/app.tar.gz",
			},
			wantSource: absLocal,
			wantDest:   "releases/app.tar.gz",
		},
		{
			name:    "DownloadRelativeDestination",
			workDir: workDir,
			config: map[string]any{
				"direction":   "download",
				"source":      "releases/app.tar.gz",
				"destination": "downloads/app.tar.gz",
			},
			wantSource: "releases/app.tar.gz",
			wantDest:   filepath.Join(workDir, "downloads/app.tar.gz"),
		},
		{
			name:    "DownloadAbsoluteDestination",
			workDir: workDir,
			config: map[string]any{
				"direction":   "download",
				"source":      "releases/app.tar.gz",
				"destination": absLocal,
			},
			wantSource: "releases/app.tar.gz",
			wantDest:   absLocal,
		},
		{
			name:    "EmptyWorkingDir",
			workDir: "",
			config: map[string]any{
				"direction":   "upload",
				"source":      "dist/app.tar.gz",
				"destination": "releases/app.tar.gz",
			},
			wantSource: "dist/app.tar.gz",
			wantDest:   "releases/app.tar.gz",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "sftp", Config: tc.config}}
			ctx := WithSSHClient(context.Background(), dagClient)
			if tc.workDir != "" {
				dag := &ir.DAG{Name: "sftp-test", WorkingDir: tc.workDir, WorkingDirExplicit: true}
				ctx = runtime.NewContext(ctx, dag, "run-1", "")
				ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
			} else {
				ctx = runtime.WithEnv(ctx, runtime.Env{})
			}

			exec, err := NewSFTPExecutor(ctx, step)
			require.NoError(t, err)
			sftpExec := exec.(*sftpExecutor)
			assert.Equal(t, tc.wantSource, sftpExec.source)
			assert.Equal(t, tc.wantDest, sftpExec.destination)
		})
	}
}
