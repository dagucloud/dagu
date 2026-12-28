// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package ssh

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

// The output file on the server comes back to the host and leaves the server
// however the command ends. A file that cannot be copied fails the step. The
// server runs on this host, so the test sees the file of the server.
func TestSSHExecutorOutputFile(t *testing.T) {
	t.Parallel()

	server := harness.StartSSHServer(t, harness.SSHServerOptions{User: "tester", Password: "secret"})
	// A login shell prints what .profile prints, here a last line without a
	// line end, before anything of its own.
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".profile"), []byte("echo Welcome; printf 'Last login'\n"), 0o600))

	tests := []struct {
		name     string
		shell    string
		command  string
		wantErr  string
		wantHost string
	}{
		{
			name: "Copied",
			// The command fails unless the file is its owner's alone.
			command:  `test "$(ls -l "$DAGU_OUTPUT_FILE" | cut -c1-10)" = -rw------- && printf 'version=1.2.3\n' > "$DAGU_OUTPUT_FILE"`,
			wantHost: "version=1.2.3\n",
		},
		{
			name:     "LoginShellPrints",
			shell:    "HOME=" + cmdutil.ShellQuote(home) + " sh -l",
			command:  `printf 'version=1.2.3\n' > "$DAGU_OUTPUT_FILE"`,
			wantHost: "version=1.2.3\n",
		},
		{
			name:    "CommandFailed",
			command: `printf 'version=1.2.3\n' > "$DAGU_OUTPUT_FILE"; exit 3`,
			wantErr: "ssh execution failed",
		},
		{
			name:    "Missing",
			command: `rm "$DAGU_OUTPUT_FILE"`,
			wantErr: "failed to copy DAGU_OUTPUT_FILE from the server",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			hostFile := filepath.Join(dir, "host.output")
			require.NoError(t, os.WriteFile(hostFile, nil, 0o600))
			serverFile := filepath.Join(dir, "server.output")
			ctx := runtime.WithEnv(context.Background(), runtime.Env{OutputFile: hostFile, ProgramOutputFile: serverFile})

			exec, err := NewSSHExecutor(ctx, ir.Step{
				Commands: []ir.CommandEntry{{CmdWithArgs: tt.command}},
				Outputs:  []ir.StepOutputDeclaration{{Name: "version"}},
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh", Config: map[string]any{
					"host":            "127.0.0.1",
					"port":            server.Port,
					"user":            "tester",
					"password":        "secret",
					"strict_host_key": false,
					"shell":           tt.shell,
				}},
			})
			require.NoError(t, err)
			exec.SetStdout(io.Discard)
			exec.SetStderr(io.Discard)

			err = exec.Run(ctx)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			assert.NoFileExists(t, serverFile)
			got, err := os.ReadFile(hostFile)
			require.NoError(t, err)
			assert.Equal(t, tt.wantHost, string(got))
		})
	}
}
