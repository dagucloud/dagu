// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package command

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepprocess"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest/guesttest"
)

// A program of a sandbox, as of an earlier step, can replace the stdin file
// of a sandboxed step, or a folder above its working directory, with a
// symbolic link to another place on the host, in a folder that Dagu shared
// with the sandbox. A link of the host itself is followed.
func TestSandboxedStepLinks(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	dir, outside, project := tempDir(t), tempDir(t), tempDir(t)
	file, err := runtime.SandboxFolders(ctx).Share(dir)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	key := filepath.Join(outside, "id_ed25519")
	require.NoError(t, os.WriteFile(key, []byte("key"), 0o600))
	stdin := filepath.Join(dir, "input.txt")
	require.NoError(t, os.Symlink(key, stdin))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))
	workDir := filepath.Join(dir, "web", "app")

	sandboxed := &commandConfig{Ctx: ctx, Sandboxed: true, Dir: workDir}
	_, err = sandboxed.openStdin(stdin)
	require.ErrorContains(t, err, stdin+" is a symbolic link in "+dir+", which Dagu shared with a sandbox")
	require.ErrorContains(t, sandboxed.makeDir(), filepath.Join(dir, "web")+" is a symbolic link in "+dir)
	_, err = os.Stat(filepath.Join(outside, "app"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	home := tempDir(t)
	require.NoError(t, os.Symlink(project, filepath.Join(home, "shop")))
	sandboxed = &commandConfig{Ctx: ctx, Sandboxed: true, Dir: filepath.Join(home, "shop", "app")}
	require.NoError(t, sandboxed.makeDir())
	assert.DirExists(t, filepath.Join(project, "app"))

	// A step on the host follows links as before.
	host := &commandConfig{Dir: workDir}
	file, err = host.openStdin(stdin)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.NoError(t, host.makeDir())
}

// A stop, a kill, or a timeout ends a sandboxed command whose start init
// never answers, and neither a stop nor a kill waits for that start. A step
// that stopped so ran no command, and keeps its exit code.
func TestSandboxedStartUnanswered(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(*commandExecutor) error
		want error
	}{
		"stop": {
			end:  func(e *commandExecutor) error { return e.Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM)) },
			want: stepprocess.ErrStoppedBeforeStart,
		},
		"kill": {
			end:  func(e *commandExecutor) error { return e.Kill(syscall.SIGKILL) },
			want: stepprocess.ErrStoppedBeforeStart,
		},
		"timeout": {want: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setupTestContext(t, nil, ir.Step{})
			if tc.end == nil {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
			}
			cmd, init := guesttest.Unanswered(t, ctx)
			e := &commandExecutor{config: &commandConfig{}, stderrTail: executor.NewTailWriter(io.Discard, 0)}
			ran := make(chan error, 1)
			go func() {
				ran <- e.startAndWait(ctx, func() (stepprocess.Process, error) { return stepprocess.StartSandboxed(ctx, cmd), nil })
			}()
			if tc.end != nil {
				<-init.Started
				ended := make(chan error, 1)
				go func() { ended <- tc.end(e) }()
				select {
				case err := <-ended:
					require.NoError(t, err)
				case <-time.After(5 * time.Second):
					t.Fatal("the stop waited for the start")
				}
			}
			require.ErrorIs(t, <-ran, tc.want)
			<-init.Closed
			if tc.end != nil {
				assert.Zero(t, e.ExitCode())
			}
		})
	}
}

// tempDir returns a new folder with no symbolic link in its path, as /tmp
// is one on macOS.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
