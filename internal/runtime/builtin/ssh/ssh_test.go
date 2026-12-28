// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/sshconn"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSSHExecutor(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Name: "ssh-exec",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "ssh",
			Config: map[string]any{
				"User":            "testuser",
				"IP":              "testip",
				"Port":            25,
				"Password":        "testpassword",
				"strict_host_key": false,
			},
		},
	}
	ctx := context.Background()
	_, err := NewSSHExecutor(ctx, step)
	require.NoError(t, err)
}

func TestNewSSHExecutor_WithShellConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		config          map[string]any
		expectedCommand string
	}{
		{
			name: "ShellFromConfig",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"port":            22,
				"password":        "testpassword",
				"strict_host_key": false,
				"shell":           "/bin/bash",
			},
			expectedCommand: "/bin/bash",
		},
		{
			name: "ShellFromConfigWithArgs",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"port":            22,
				"password":        "testpassword",
				"strict_host_key": false,
				"shell":           "/bin/bash -e",
			},
			expectedCommand: "/bin/bash -e",
		},
		{
			// The remote shell reads shell as written; each shell_args item
			// reaches it as one argument.
			name: "ShellAsWrittenWithShellArgs",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"port":            22,
				"password":        "testpassword",
				"strict_host_key": false,
				"shell":           `~/bin/bash --rcfile '/opt/my rc'`,
				"shell_args":      []any{"-o", "two words"},
			},
			expectedCommand: `~/bin/bash --rcfile '/opt/my rc' -o 'two words'`,
		},
		{
			name: "NoShellInConfig",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"port":            22,
				"password":        "testpassword",
				"strict_host_key": false,
			},
			expectedCommand: "/bin/sh", // Fallback to POSIX shell when no shell configured
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := ir.Step{
				Name: "ssh-exec",
				ExecutorConfig: ir.ExecutorConfig{
					Type:   "ssh",
					Config: tt.config,
				},
			}
			ctx := context.Background()
			exec, err := NewSSHExecutor(ctx, step)
			require.NoError(t, err)

			sshExec, ok := exec.(*sshExecutor)
			require.True(t, ok)
			assert.Equal(t, tt.expectedCommand, sshExec.buildShellCommand())
		})
	}
}

func TestSSHExecutor_ShellPriority(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		client          *sshconn.Client
		step            ir.Step
		expectedCommand string
	}{
		{
			name: "DAGLevelShell",
			client: &sshconn.Client{
				Shell:     "/bin/bash",
				ShellArgs: []string{"-e"},
			},
			step: ir.Step{
				Name:           "ssh-step",
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh", Config: nil},
			},
			expectedCommand: "/bin/bash -e",
		},
		{
			name: "StepLevelShellOverridesDAGLevel",
			client: &sshconn.Client{
				Shell:     "/bin/sh",
				ShellArgs: []string{"-e"},
			},
			step: ir.Step{
				Name: "ssh-step",
				ExecutorConfig: ir.ExecutorConfig{
					Type: "ssh",
					Config: map[string]any{
						"user":            "testuser",
						"ip":              "testip",
						"port":            22,
						"password":        "testpassword",
						"strict_host_key": false,
						"shell":           "/bin/zsh -o pipefail",
					},
				},
			},
			expectedCommand: "/bin/zsh -o pipefail",
		},
		{
			name: "StepShellFallbackWhenNoSSHConfigShell",
			client: &sshconn.Client{
				Shell: "",
			},
			step: ir.Step{
				Name:           "ssh-step",
				Shell:          "/bin/bash",
				ShellArgs:      []string{"-e"},
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh", Config: nil},
			},
			expectedCommand: "/bin/bash -e",
		},
		{
			// The step's shell reaches the executor split into words, which
			// keep their shell syntax for the server's shell to read.
			name:   "StepShellWordsAsWritten",
			client: &sshconn.Client{},
			step: ir.Step{
				Name:           "ssh-step",
				Shell:          "bash",
				ShellArgs:      []string{"--rcfile", "~/.rc", "--opt='a b'", "HOME=$HOME"},
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh", Config: nil},
			},
			expectedCommand: "bash --rcfile ~/.rc --opt='a b' HOME=$HOME",
		},
		{
			name: "SSHConfigShellTakesPriorityOverStepShell",
			client: &sshconn.Client{
				Shell:     "/bin/zsh",
				ShellArgs: []string{"-e"},
			},
			step: ir.Step{
				Name:           "ssh-step",
				Shell:          "/bin/bash",
				ShellArgs:      []string{"-o", "pipefail"},
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh", Config: nil},
			},
			expectedCommand: "/bin/zsh -e",
		},
		{
			name: "StepSSHConfigWithoutShellIgnoresDAGShell",
			client: &sshconn.Client{
				Shell: "/bin/zsh",
			},
			step: ir.Step{
				Name: "ssh-step",
				ExecutorConfig: ir.ExecutorConfig{
					Type: "ssh",
					Config: map[string]any{
						"user":            "stepuser",
						"ip":              "step-host",
						"port":            22,
						"password":        "steppassword",
						"strict_host_key": false,
					},
				},
			},
			expectedCommand: "/bin/sh",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := WithSSHClient(context.Background(), tt.client)
			exec, err := NewSSHExecutor(ctx, tt.step)
			require.NoError(t, err)

			sshExec, ok := exec.(*sshExecutor)
			require.True(t, ok)
			assert.Equal(t, tt.expectedCommand, sshExec.buildShellCommand())
		})
	}
}

func TestSSHExecutorCommandResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		step            ir.Step
		dagShell        string
		expectSkipShell bool
	}{
		{
			name: "StepShellSet",
			step: ir.Step{
				Shell:          "/bin/bash",
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh"},
			},
			expectSkipShell: false,
		},
		{
			name: "StepConfigShellSet",
			step: ir.Step{
				ExecutorConfig: ir.ExecutorConfig{
					Type:   "ssh",
					Config: map[string]any{"shell": "/bin/bash"},
				},
			},
			expectSkipShell: false,
		},
		{
			name: "StepConfigNoShell",
			step: ir.Step{
				ExecutorConfig: ir.ExecutorConfig{
					Type:   "ssh",
					Config: map[string]any{"user": "test"},
				},
			},
			expectSkipShell: true,
		},
		{
			name: "DAGShellSet",
			step: ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh"},
			},
			dagShell:        "/bin/bash",
			expectSkipShell: false,
		},
		{
			name: "NoShellAnywhere",
			step: ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "ssh"},
			},
			expectSkipShell: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.dagShell != "" {
				ctx = WithSSHClient(ctx, &sshconn.Client{Shell: tt.dagShell})
			}

			command := registry.CommandResolution(ctx, tt.step)
			require.Equal(t, cmnvalue.CommandTargetSSH, command.Target)
			require.Equal(t, !tt.expectSkipShell, command.ShellConfigured)
		})
	}
}

func TestSSHStepShellResolution(t *testing.T) {
	t.Parallel()

	t.Run("StepShellWithConfig", func(t *testing.T) {
		step := ir.Step{
			Shell: "/bin/bash",
			ExecutorConfig: ir.ExecutorConfig{
				Type:   "ssh",
				Config: map[string]any{"host": "prod", "user": "deploy"},
			},
		}
		require.True(t, registry.CommandResolution(context.Background(), step).ShellConfigured)
		require.True(t, registry.ScriptResolution(context.Background(), step).ShellConfigured)
	})

	t.Run("NodeClearedByEmptyWithShell", func(t *testing.T) {
		ctx, err := WithNodeConnection(context.Background(), sshconn.Config{
			Host: "prod", User: "deploy", Password: "pw", Shell: "/bin/bash",
		})
		require.NoError(t, err)

		cleared := ir.Step{
			ExecutorConfig: ir.ExecutorConfig{
				Type:   "ssh",
				Config: map[string]any{"shell": ""},
			},
		}
		require.False(t, registry.CommandResolution(ctx, cleared).ShellConfigured)
		require.False(t, registry.ScriptResolution(ctx, cleared).ShellConfigured)

		withStepShell := ir.Step{
			Shell: "/bin/zsh",
			ExecutorConfig: ir.ExecutorConfig{
				Type:   "ssh",
				Config: map[string]any{"shell": ""},
			},
		}
		require.True(t, registry.CommandResolution(ctx, withStepShell).ShellConfigured)
	})
}

func TestSSHExecutor_BuildScript_WithWorkingDir(t *testing.T) {
	t.Parallel()

	exec := &sshExecutor{
		step: ir.Step{
			Dir: "/app/src", // Working directory is taken from step.Dir
			Commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}},
			},
		},
		shell: "/bin/sh",
	}

	script := exec.buildScript("")

	// Verify the script contains cd command (path may or may not be quoted)
	assert.Contains(t, script, "cd ")
	assert.Contains(t, script, "/app/src")
	assert.Contains(t, script, "|| return 1")
	assert.Contains(t, script, "set -e")
	assert.Contains(t, script, "echo hello")
	assert.Contains(t, script, "__dagu_exec(){")
	assert.Contains(t, script, "__dagu_exec")
}

func TestSSHExecutor_BuildScript_WithScript(t *testing.T) {
	t.Parallel()

	exec := &sshExecutor{
		step: ir.Step{
			Script: "echo 'line1'\necho 'line2'",
		},
		shell: "/bin/bash",
	}

	script := exec.buildScript("")

	// Verify script content is included
	assert.Contains(t, script, "echo 'line1'")
	assert.Contains(t, script, "echo 'line2'")
	assert.Contains(t, script, "set -e")
	assert.Contains(t, script, "__dagu_exec(){")
}

func TestSSHExecutor_BuildScript_WithCommands(t *testing.T) {
	t.Parallel()

	exec := &sshExecutor{
		step: ir.Step{
			Commands: []ir.CommandEntry{
				{Command: "git", Args: []string{"pull"}},
				{Command: "make", Args: []string{"build"}},
				{Command: "./deploy.sh"},
			},
		},
		shell: "/bin/sh",
	}

	script := exec.buildScript("")

	// Verify all commands are included
	assert.Contains(t, script, "git pull")
	assert.Contains(t, script, "make build")
	assert.Contains(t, script, "./deploy.sh")
	assert.Contains(t, script, "set -e")
}

func TestSSHExecutor_BuildScript_FunctionWrapper(t *testing.T) {
	t.Parallel()

	exec := &sshExecutor{
		step: ir.Step{
			Commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"test"}},
			},
		},
		shell: "/bin/sh",
	}

	script := exec.buildScript("")

	// Verify function wrapper format
	assert.True(t, strings.HasPrefix(script, "__dagu_exec(){"))
	assert.True(t, strings.HasSuffix(script, "__dagu_exec\n"))
	assert.Contains(t, script, "}\n__dagu_exec")
}

func TestSSHExecutor_ResolveShell_Fallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		step            ir.Step
		client          *sshconn.Client
		expectedCommand string
	}{
		{
			name:            "FallbackToSh",
			step:            ir.Step{},
			client:          &sshconn.Client{},
			expectedCommand: "/bin/sh",
		},
		{
			name: "ClientShellTakesPriority",
			step: ir.Step{Shell: "/bin/zsh"},
			client: &sshconn.Client{
				Shell:     "/bin/bash",
				ShellArgs: []string{"-e"},
			},
			expectedCommand: "/bin/bash -e",
		},
		{
			name:            "StepShellWhenNoClient",
			step:            ir.Step{Shell: "/bin/zsh", ShellArgs: []string{"-x"}},
			client:          &sshconn.Client{},
			expectedCommand: "/bin/zsh -x",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expectedCommand, sshconn.ShellCommand(resolveShell(tt.step, tt.client)))
		})
	}
}

func TestSSHExecutor_BuildCommandString(t *testing.T) {
	t.Parallel()

	exec := &sshExecutor{}

	tests := []struct {
		name     string
		cmd      ir.CommandEntry
		expected string
	}{
		{
			name:     "CommandOnly",
			cmd:      ir.CommandEntry{Command: "ls"},
			expected: "ls",
		},
		{
			name:     "CommandWithArgs",
			cmd:      ir.CommandEntry{Command: "ls", Args: []string{"-la", "/tmp"}},
			expected: "ls -la /tmp",
		},
		{
			name:     "CommandWithSpacesInArgs",
			cmd:      ir.CommandEntry{Command: "echo", Args: []string{"hello world"}},
			expected: "echo 'hello world'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := exec.buildCommandString(tt.cmd)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSSHExecutor_BuildShellCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		shell     string
		shellArgs []string
		expected  string
	}{
		{
			name:     "ShellOnly",
			shell:    "/bin/sh",
			expected: "/bin/sh",
		},
		{
			name:      "ShellWithSingleArg",
			shell:     "/bin/bash",
			shellArgs: []string{"-e"},
			expected:  "/bin/bash -e",
		},
		{
			name:      "ShellWithMultipleArgs",
			shell:     "/bin/bash",
			shellArgs: []string{"-e", "-o", "pipefail"},
			expected:  "/bin/bash -e -o pipefail",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec := &sshExecutor{
				shell:     tt.shell,
				shellArgs: tt.shellArgs,
			}
			result := exec.buildShellCommand()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSSHExecutor_TimeoutConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		config          map[string]any
		expectedTimeout time.Duration
		expectError     bool
	}{
		{
			name: "DefaultTimeout",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"password":        "testpassword",
				"strict_host_key": false,
			},
			expectedTimeout: 30 * time.Second, // Default timeout
		},
		{
			name: "CustomTimeout",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"password":        "testpassword",
				"strict_host_key": false,
				"timeout":         "1m",
			},
			expectedTimeout: 1 * time.Minute,
		},
		{
			name: "ShortTimeout",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"password":        "testpassword",
				"strict_host_key": false,
				"timeout":         "5s",
			},
			expectedTimeout: 5 * time.Second,
		},
		{
			name: "InvalidTimeout",
			config: map[string]any{
				"user":            "testuser",
				"ip":              "testip",
				"password":        "testpassword",
				"strict_host_key": false,
				"timeout":         "invalid",
			},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := configFromMap(tt.config)

			if tt.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid timeout duration")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expectedTimeout, cfg.Timeout)
		})
	}
}

func TestFromMapConfigKeys(t *testing.T) {
	t.Parallel()

	t.Run("HostKey", func(t *testing.T) {
		knownHostFile := filepath.Join(t.TempDir(), "known_hosts")
		_, err := FromMapConfig(context.Background(), map[string]any{
			"user":            "testuser",
			"host":            "testhost",
			"password":        "testpass",
			"strict_host_key": true,
			"known_host_file": knownHostFile,
		})
		require.ErrorContains(t, err, knownHostFile)
	})

	t.Run("DefaultHostKey", func(t *testing.T) {
		knownHostFile := filepath.Join(t.TempDir(), "known_hosts")
		_, err := FromMapConfig(context.Background(), map[string]any{
			"user":            "testuser",
			"host":            "testhost",
			"password":        "testpass",
			"known_host_file": knownHostFile,
		})
		require.ErrorContains(t, err, knownHostFile)
	})

	t.Run("ShellArgs", func(t *testing.T) {
		client, err := FromMapConfig(context.Background(), map[string]any{
			"user":            "testuser",
			"host":            "testhost",
			"password":        "testpass",
			"strict_host_key": false,
			"shell":           "/bin/bash",
			"shell_args":      []any{"-x"},
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"-x"}, client.ShellArgs)
	})
}

func TestSSHExecutor_Run_NoCommands(t *testing.T) {
	t.Parallel()

	// Create executor with no commands or script
	exec := &sshExecutor{
		step: ir.Step{
			Commands: nil,
			Script:   "",
		},
		shell: "/bin/sh",
	}

	// Run should return nil immediately when there are no commands
	err := exec.Run(context.Background())
	require.NoError(t, err)
}

func TestSSHExecutor_SetStdout_SetStderr(t *testing.T) {
	t.Parallel()

	exec := &sshExecutor{}

	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	exec.SetStdout(stdout)
	exec.SetStderr(stderr)

	assert.Equal(t, stdout, exec.stdout)
	assert.Equal(t, stderr, exec.stderr)
}

func TestNewSSHExecutor_NoConfig(t *testing.T) {
	t.Parallel()

	// Create step without SSH config and without DAG-level SSH client
	step := ir.Step{
		Name: "ssh-exec",
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "ssh",
			Config: nil,
		},
	}

	ctx := context.Background()
	_, err := NewSSHExecutor(ctx, step)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ssh configuration is not found")
}

func TestFromMapConfig_WithBastion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		bastion          map[string]any
		expectedHostPort string
		expectedUser     string
	}{
		{
			name: "ExplicitPort",
			bastion: map[string]any{
				"host":     "bastion.example.com",
				"port":     "2222",
				"user":     "bastionuser",
				"password": "bastionpass",
			},
			expectedHostPort: "bastion.example.com:2222",
			expectedUser:     "bastionuser",
		},
		{
			name: "NumericPort",
			bastion: map[string]any{
				"host":     "bastion.example.com",
				"port":     2222,
				"user":     "bastionuser",
				"password": "bastionpass",
			},
			expectedHostPort: "bastion.example.com:2222",
			expectedUser:     "bastionuser",
		},
		{
			name: "DefaultPort",
			bastion: map[string]any{
				"host":     "bastion.example.com",
				"user":     "bastionuser",
				"password": "bastionpass",
			},
			expectedHostPort: "bastion.example.com:22",
			expectedUser:     "bastionuser",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]any{
				"user":            "testuser",
				"host":            "target.example.com",
				"password":        "targetpass",
				"strict_host_key": false,
				"bastion":         tt.bastion,
			}

			cfg, err := configFromMap(config)
			require.NoError(t, err)
			require.NotNil(t, cfg.Bastion)
			assert.Equal(t, tt.expectedHostPort, net.JoinHostPort(cfg.Bastion.Host, cfg.Bastion.Port))
			assert.Equal(t, tt.expectedUser, cfg.Bastion.User)
		})
	}
}

func TestNewSFTPExecutor(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Name: "sftp-transfer",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sftp",
			Config: map[string]any{
				"user":            "testuser",
				"host":            "testhost",
				"password":        "testpass",
				"strict_host_key": false,
				"direction":       "upload",
				"source":          "/local/path",
				"destination":     "/remote/path",
			},
		},
	}

	ctx := context.Background()
	exec, err := NewSFTPExecutor(ctx, step)
	require.NoError(t, err)
	require.NotNil(t, exec)

	sftpExec, ok := exec.(*sftpExecutor)
	require.True(t, ok)
	assert.Equal(t, "upload", sftpExec.direction)
	assert.Equal(t, "/local/path", sftpExec.source)
	assert.Equal(t, "/remote/path", sftpExec.destination)
}

func TestSFTPClientInheritance(t *testing.T) {
	t.Parallel()

	dagClient := &sshconn.Client{}
	for _, direction := range []string{"upload", "download"} {
		t.Run(direction, func(t *testing.T) {
			t.Parallel()
			config := map[string]any{
				"direction":   direction,
				"source":      "/source",
				"destination": "/destination",
			}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "sftp", Config: config}}
			ctx := WithSSHClient(context.Background(), dagClient)

			exec, err := NewSFTPExecutor(ctx, step)
			require.NoError(t, err)
			sftpExec := exec.(*sftpExecutor)
			assert.Same(t, dagClient, sftpExec.client)
			assert.Equal(t, direction, sftpExec.direction)
			assert.Equal(t, "/source", sftpExec.source)
			assert.Equal(t, "/destination", sftpExec.destination)
			assert.Len(t, config, 3, "executor construction must preserve the step config")

			_, err = NewSFTPExecutor(context.Background(), step)
			require.ErrorContains(t, err, "ssh configuration is not found for sftp step")
		})
	}
}

func TestSFTPResolvesRelativeLocalPathAgainstWorkingDir(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	absLocal := filepath.Join(t.TempDir(), "abs.bin")
	dagClient := &sshconn.Client{}

	for _, tc := range []struct {
		name      string
		direction string
		source    string
		dest      string
		wantSrc   string
		wantDst   string
	}{
		{
			name:      "UploadResolvesRelativeSourceOnly",
			direction: "upload",
			source:    filepath.Join("dist", "app.bin"),
			dest:      "releases/app.bin",
			wantSrc:   filepath.Join(workDir, "dist", "app.bin"),
			wantDst:   "releases/app.bin",
		},
		{
			name:      "DownloadResolvesRelativeDestinationOnly",
			direction: "download",
			source:    "remote/out.csv",
			dest:      filepath.Join("out", "data.csv"),
			wantSrc:   "remote/out.csv",
			wantDst:   filepath.Join(workDir, "out", "data.csv"),
		},
		{
			name:      "UploadPreservesAbsoluteSource",
			direction: "upload",
			source:    absLocal,
			dest:      "releases/abs.bin",
			wantSrc:   absLocal,
			wantDst:   "releases/abs.bin",
		},
		{
			name:      "DownloadPreservesAbsoluteDestination",
			direction: "download",
			source:    "remote/abs.bin",
			dest:      absLocal,
			wantSrc:   "remote/abs.bin",
			wantDst:   absLocal,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			step := ir.Step{
				Name: "sftp-workdir",
				ExecutorConfig: ir.ExecutorConfig{
					Type: "sftp",
					Config: map[string]any{
						"direction":   tc.direction,
						"source":      tc.source,
						"destination": tc.dest,
					},
				},
			}
			dag := &ir.DAG{
				WorkingDir:         workDir,
				WorkingDirExplicit: true,
			}
			ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
			ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
			ctx = WithSSHClient(ctx, dagClient)

			exec, err := NewSFTPExecutor(ctx, step)
			require.NoError(t, err)
			sftpExec := exec.(*sftpExecutor)
			assert.Equal(t, tc.wantSrc, sftpExec.source)
			assert.Equal(t, tc.wantDst, sftpExec.destination)
		})
	}
}

func TestSFTPClientOverride(t *testing.T) {
	t.Parallel()

	dagClient := &sshconn.Client{}
	ctx := WithSSHClient(context.Background(), dagClient)
	config := map[string]any{
		"host":            "step-host",
		"port":            "2200",
		"user":            "step-user",
		"password":        "testpass",
		"strict_host_key": false,
		"source":          "/source",
		"destination":     "/destination",
	}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "sftp", Config: config}}
	exec, err := NewSFTPExecutor(ctx, step)
	require.NoError(t, err)
	sftpExec := exec.(*sftpExecutor)
	require.NotNil(t, sftpExec.client)
	assert.NotSame(t, dagClient, sftpExec.client, "the step's connection replaces the DAG's")

	// Invalid explicit connection settings must not fall back to the DAG client.
	config["timeout"] = "invalid"
	_, err = NewSFTPExecutor(ctx, step)
	require.ErrorContains(t, err, "invalid timeout duration")
}

func TestNewSFTPExecutor_ValidationErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		config      map[string]any
		expectedErr string
	}{
		{
			name: "MissingSource",
			config: map[string]any{
				"user":            "testuser",
				"host":            "testhost",
				"password":        "testpass",
				"strict_host_key": false,
				"direction":       "upload",
				"destination":     "/remote/path",
			},
			expectedErr: "source path is required",
		},
		{
			name: "MissingDestination",
			config: map[string]any{
				"user":            "testuser",
				"host":            "testhost",
				"password":        "testpass",
				"strict_host_key": false,
				"direction":       "download",
				"source":          "/remote/path",
			},
			expectedErr: "destination path is required",
		},
		{
			name: "InvalidDirection",
			config: map[string]any{
				"user":            "testuser",
				"host":            "testhost",
				"password":        "testpass",
				"strict_host_key": false,
				"direction":       "invalid",
				"source":          "/local/path",
				"destination":     "/remote/path",
			},
			expectedErr: "invalid direction",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := ir.Step{
				Name:           "sftp-transfer",
				ExecutorConfig: ir.ExecutorConfig{Type: "sftp", Config: tt.config},
			}
			_, err := NewSFTPExecutor(context.Background(), step)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.expectedErr)
		})
	}
}

func TestNewSFTPExecutor_DefaultDirection(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Name: "sftp-transfer",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sftp",
			Config: map[string]any{
				"user":            "testuser",
				"host":            "testhost",
				"password":        "testpass",
				"strict_host_key": false,
				"source":          "/local/path",
				"destination":     "/remote/path",
				// direction not specified - should default to upload
			},
		},
	}

	ctx := context.Background()
	exec, err := NewSFTPExecutor(ctx, step)
	require.NoError(t, err)

	sftpExec, ok := exec.(*sftpExecutor)
	require.True(t, ok)
	assert.Equal(t, "upload", sftpExec.direction) // Default to upload
}

func TestSFTPExecutor_SetStdout_SetStderr(t *testing.T) {
	t.Parallel()

	exec := &sftpExecutor{}

	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}

	exec.SetStdout(stdout)
	exec.SetStderr(stderr)

	assert.Equal(t, stdout, exec.stdout)
	assert.Equal(t, stderr, exec.stderr)
}

func TestExecutorCancellationInterruptsSSHHandshake(t *testing.T) {
	tests := []struct {
		name    string
		newExec func(*sshconn.Client) runtimeexec.Executor
	}{
		{
			name: "SSH",
			newExec: func(client *sshconn.Client) runtimeexec.Executor {
				return &sshExecutor{
					step:   ir.Step{Commands: []ir.CommandEntry{{Command: "true", CmdWithArgs: "true"}}},
					client: client,
					shell:  "/bin/sh",
					stdout: io.Discard,
					stderr: io.Discard,
				}
			},
		},
		{
			name: "SFTP",
			newExec: func(client *sshconn.Client) runtimeexec.Executor {
				return &sftpExecutor{
					client:      client,
					direction:   "download",
					source:      "/remote/file",
					destination: "/local/file",
					stdout:      io.Discard,
					stderr:      io.Discard,
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("ContextCancellation", func(t *testing.T) {
				addr, accepted := startBlackholeSSHServer(t)
				exec := tt.newExec(newBlackholeSSHClient(t, addr))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				errCh := make(chan error, 1)
				go func() { errCh <- exec.Run(ctx) }()
				conn := receiveAcceptedConnection(t, accepted)
				cancel()
				assertConnectionCloses(t, conn)

				select {
				case err := <-errCh:
					require.ErrorIs(t, err, context.Canceled)
				case <-time.After(2 * time.Second):
					t.Fatal("executor did not return after context cancellation")
				}
			})

			t.Run("Kill", func(t *testing.T) {
				addr, accepted := startBlackholeSSHServer(t)
				exec := tt.newExec(newBlackholeSSHClient(t, addr))
				errCh := make(chan error, 1)
				go func() { errCh <- exec.Run(context.Background()) }()
				conn := receiveAcceptedConnection(t, accepted)

				require.NoError(t, exec.Kill(nil))
				require.NoError(t, exec.Kill(nil))
				assertConnectionCloses(t, conn)

				select {
				case err := <-errCh:
					require.ErrorIs(t, err, context.Canceled)
				case <-time.After(2 * time.Second):
					t.Fatal("executor did not return after Kill")
				}
			})
		})
	}
}

type closerFunc func() error

func (f closerFunc) Close() error {
	return f()
}

func TestExecutorLifecycleForcedShutdown(t *testing.T) {
	t.Parallel()

	var events []string
	unexpectedErr := errors.New("unexpected close error")
	lifecycle := executorLifecycle{
		cancel: func() { events = append(events, "cancel") },
		transport: closerFunc(func() error {
			events = append(events, "transport")
			return errors.Join(net.ErrClosed, unexpectedErr)
		}),
		resource: closerFunc(func() error {
			events = append(events, "resource")
			return io.EOF
		}),
	}

	err := lifecycle.shutdown(true)
	assert.Equal(t, []string{"cancel", "transport", "resource"}, events)
	require.ErrorIs(t, err, unexpectedErr)
	require.NotErrorIs(t, err, net.ErrClosed)
	require.NotErrorIs(t, err, io.EOF)
}

func startBlackholeSSHServer(t *testing.T) (string, <-chan net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()
	return listener.Addr().String(), accepted
}

func newBlackholeSSHClient(t *testing.T, addr string) *sshconn.Client {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	client, err := sshconn.NewClient(context.Background(), &sshconn.Config{
		User:    "test",
		Host:    host,
		Port:    port,
		SSHAuth: ir.SSHAuth{Password: "test"},
		Timeout: time.Second,
	})
	require.NoError(t, err)
	return client
}

func receiveAcceptedConnection(t *testing.T, accepted <-chan net.Conn) net.Conn {
	t.Helper()
	select {
	case conn := <-accepted:
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	case <-time.After(2 * time.Second):
		t.Fatal("executor did not connect to test server")
		return nil
	}
}

func assertConnectionCloses(t *testing.T, conn net.Conn) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("executor did not close the underlying connection")
	}
}

func TestGetStringConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		config     map[string]any
		key        string
		defaultVal string
		expected   string
	}{
		{
			name:       "KeyExists",
			config:     map[string]any{"key1": "value1"},
			key:        "key1",
			defaultVal: "default",
			expected:   "value1",
		},
		{
			name:       "KeyNotExists",
			config:     map[string]any{"other": "value"},
			key:        "key1",
			defaultVal: "default",
			expected:   "default",
		},
		{
			name:       "EmptyValue",
			config:     map[string]any{"key1": ""},
			key:        "key1",
			defaultVal: "default",
			expected:   "default",
		},
		{
			name:       "NilConfig",
			config:     nil,
			key:        "key1",
			defaultVal: "default",
			expected:   "default",
		},
		{
			name:       "WrongType",
			config:     map[string]any{"key1": 123},
			key:        "key1",
			defaultVal: "default",
			expected:   "default",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getStringConfig(tt.config, tt.key, tt.defaultVal)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// Unknown keys fail validation for both executors, at the top level of the
// config and inside the bastion block.
func TestSSHRejectsUnknownKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		config map[string]any
		want   []string
	}{
		{
			name:   "suggests closest key",
			config: map[string]any{"host": "example.com", "stricht_host_key": true},
			want:   []string{`did you mean "strict_host_key" instead of "stricht_host_key"?`},
		},
		{
			name:   "reports every unknown key",
			config: map[string]any{"stricht_host_key": true, "prot": 22},
			want:   []string{"stricht_host_key", "prot"},
		},
		{
			name: "bastion",
			config: map[string]any{
				"host":    "example.com",
				"bastion": map[string]any{"host": "jump.example.com", "prot": 2222},
			},
			want: []string{"prot"},
		},
	}

	for _, executorType := range []string{"ssh", "sftp"} {
		for _, tt := range tests {
			t.Run(executorType+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				err := registry.ValidateExecutorConfig(executorType, tt.config)
				require.Error(t, err)
				for _, want := range tt.want {
					require.Contains(t, err.Error(), want)
				}
			})
		}
	}
}

func TestSSHAcceptsDeclaredKeys(t *testing.T) {
	t.Parallel()

	config := map[string]any{
		"host":       "example.com",
		"user":       "me",
		"port":       22,
		"key":        map[string]any{"secret": "ssh/key"},
		"password":   map[string]any{"secret": "ssh/password"},
		"passphrase": "literal",
		"bastion": map[string]any{
			"host":       "jump.example.com",
			"port":       22,
			"user":       "ops",
			"key":        "/path/to/key",
			"password":   "secret",
			"passphrase": map[string]any{"secret": "ssh/jump-passphrase"},
		},
	}

	for _, executorType := range []string{"ssh", "sftp"} {
		t.Run(executorType, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, registry.ValidateExecutorConfig(executorType, config))
		})
	}
}

// Credentials given as secret refs under with are read from the values
// resolved at run start, for the target and for its bastion, and a malformed
// ref names its field.
func TestFromMapConfigReadsSecretCredentials(t *testing.T) {
	t.Parallel()

	ctx := sshconn.WithSecretValues(context.Background(), map[string]string{
		"ssh/password": "app-password",
		"ssh/jump-pw":  "jump-password",
	})

	_, err := FromMapConfig(ctx, map[string]any{
		"host":            "app.example.com",
		"user":            "deploy",
		"strict_host_key": false,
		"password":        map[string]any{"secret": "ssh/password"},
		"bastion": map[string]any{
			"host":     "jump.example.com",
			"user":     "ops",
			"password": map[string]any{"secret": "ssh/jump-pw"},
		},
	})
	require.NoError(t, err)

	_, err = FromMapConfig(context.Background(), map[string]any{
		"host":            "app.example.com",
		"strict_host_key": false,
		"password":        map[string]any{"secret": "ssh/password"},
	})
	require.EqualError(t, err, `password: secret "ssh/password" was not resolved at run start`)

	_, err = FromMapConfig(ctx, map[string]any{
		"host":            "app.example.com",
		"strict_host_key": false,
		"bastion":         map[string]any{"host": "jump", "key": map[string]any{"secret": "Bad"}},
	})
	require.ErrorContains(t, err, "field 'with.bastion.key.secret'")
}

func TestFromMapConfigResolvesRelativePaths(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	ctx := runtime.WithEnv(context.Background(), runtime.Env{WorkingDir: workDir})

	tests := []struct {
		name           string
		cfg            map[string]any
		wantContains   string
		wantNotContain string
	}{
		{
			name: "Key",
			cfg: map[string]any{
				"host":            "app.example.com",
				"user":            "deploy",
				"strict_host_key": false,
				"key":             filepath.Join("keys", "id_ed25519"),
			},
			wantContains: filepath.Join(workDir, "keys", "id_ed25519"),
		},
		{
			name: "BastionKey",
			cfg: map[string]any{
				"host":            "app.example.com",
				"user":            "deploy",
				"password":        "pass",
				"strict_host_key": false,
				"bastion": map[string]any{
					"host": "jump.example.com",
					"user": "ops",
					"key":  filepath.Join("keys", "bastion_key"),
				},
			},
			wantContains: filepath.Join(workDir, "keys", "bastion_key"),
		},
		{
			name: "KnownHostFile",
			cfg: map[string]any{
				"host":            "app.example.com",
				"user":            "deploy",
				"password":        "pass",
				"strict_host_key": true,
				"known_host_file": filepath.Join("ssh", "known_hosts"),
			},
			wantContains: filepath.Join(workDir, "ssh", "known_hosts"),
		},
		{
			name: "TildeKeyPreserved",
			cfg: map[string]any{
				"host":            "app.example.com",
				"user":            "deploy",
				"strict_host_key": false,
				"key":             "~/.ssh/dagu-missing-test-key",
			},
			wantContains:   "dagu-missing-test-key",
			wantNotContain: workDir,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := FromMapConfig(ctx, tt.cfg)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantContains)
			if tt.wantNotContain != "" {
				assert.NotContains(t, err.Error(), tt.wantNotContain)
			}
		})
	}
}

// A key or known_hosts path names the file sshconn opens after expanding
// environment variables once. Only a path that is relative after expansion
// is joined under the working directory.
func TestResolveSSHPathExpandsEnv(t *testing.T) {
	workDir := t.TempDir()
	keyDir := t.TempDir()
	home, err := os.UserHomeDir()
	require.NoError(t, err)

	tests := []struct {
		name   string
		keyDir string
		path   string
		want   string
	}{
		{"BracedAbsolute", keyDir, "${SSH_KEY_DIR}/id_rsa", filepath.Join(keyDir, "id_rsa")},
		{"BareAbsolute", keyDir, "$SSH_KEY_DIR/id_rsa", filepath.Join(keyDir, "id_rsa")},
		{"DollarInValue", filepath.Join(keyDir, "team$stage"), "${SSH_KEY_DIR}/id_rsa", filepath.Join(keyDir, "team$stage", "id_rsa")},
		{"ExpandsToRelative", "keys", "${SSH_KEY_DIR}/id_rsa", filepath.Join(workDir, "keys", "id_rsa")},
		{"RelativeWithVariable", "keys", "ssh/${SSH_KEY_DIR}/id_rsa", filepath.Join(workDir, "ssh", "keys", "id_rsa")},
		{"ExpandsToHome", "~/.ssh", "${SSH_KEY_DIR}/id_rsa", filepath.Join(home, ".ssh", "id_rsa")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SSH_KEY_DIR", tt.keyDir)
			opened, err := fileutil.ResolvePath(resolveSSHPath(workDir, tt.path))
			require.NoError(t, err)
			assert.Equal(t, tt.want, opened)
		})
	}
}

// A path set to an unset variable stays set, so the connection fails to load
// it rather than falling back to a password or default credentials.
func TestFromMapConfigUnsetPathVariable(t *testing.T) {
	ctx := runtime.WithEnv(context.Background(), runtime.Env{WorkingDir: t.TempDir()})
	const unset = "${DAGU_TEST_UNSET_SSH_PATH}"

	tests := []struct {
		name string
		cfg  map[string]any
	}{
		{"Key", map[string]any{"key": unset}},
		{"KnownHostFile", map[string]any{"strict_host_key": true, "known_host_file": unset}},
		{"BastionKey", map[string]any{"bastion": map[string]any{
			"host": "jump.example.com", "user": "ops", "password": "pass", "key": unset,
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := map[string]any{
				"host":            "app.example.com",
				"user":            "deploy",
				"password":        "pass",
				"strict_host_key": false,
			}
			maps.Copy(cfg, tt.cfg)
			_, err := FromMapConfig(ctx, cfg)
			require.Error(t, err)
		})
	}
}
