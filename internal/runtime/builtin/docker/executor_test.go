// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewDocker_SelectsDaemonHostFromServiceEnv proves that NATIVE container jobs
// (step-level container: blocks and the legacy executor.config map) honor the
// service-level DAGU_CONTAINER_RUNTIME setting, the same selector used by the
// harness and DAG-level container paths. Runtime selection comes from the engine
// process env (ServiceRuntimeEnv), so these tests set it with t.Setenv.
func TestNewDocker_SelectsDaemonHostFromServiceEnv(t *testing.T) {
	withEnv := func(ctx context.Context) context.Context {
		return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "test"}))
	}
	daemonHostOf := func(t *testing.T, e any) string {
		t.Helper()
		d, ok := e.(*docker)
		require.True(t, ok, "executor is *docker")
		require.NotNil(t, d.cfg, "native container job should build a Config")
		return d.cfg.DaemonHost
	}

	t.Run("step_container_image_mode_podman", func(t *testing.T) {
		t.Setenv(ContainerRuntimeEnv, "podman")
		ctx := withEnv(context.Background())
		step := ir.Step{Name: "job", Container: &ir.Container{Image: "alpine:latest"}}
		exec, err := newDocker(ctx, step)
		require.NoError(t, err)
		assert.Equal(t, PodmanDaemonHostDefault, daemonHostOf(t, exec))
	})

	t.Run("step_container_exec_mode_podman", func(t *testing.T) {
		t.Setenv(ContainerRuntimeEnv, "podman")
		ctx := withEnv(context.Background())
		step := ir.Step{Name: "job", Container: &ir.Container{Exec: "existing"}}
		exec, err := newDocker(ctx, step)
		require.NoError(t, err)
		assert.Equal(t, PodmanDaemonHostDefault, daemonHostOf(t, exec))
	})

	t.Run("legacy_map_config_podman", func(t *testing.T) {
		t.Setenv(ContainerRuntimeEnv, "podman")
		ctx := withEnv(context.Background())
		step := ir.Step{
			Name: "job",
			ExecutorConfig: ir.ExecutorConfig{
				Type:   "docker",
				Config: map[string]any{"image": "alpine:latest"},
			},
		}
		exec, err := newDocker(ctx, step)
		require.NoError(t, err)
		assert.Equal(t, PodmanDaemonHostDefault, daemonHostOf(t, exec))
	})

	t.Run("docker_and_unset_leave_daemon_host_empty", func(t *testing.T) {
		// Unset -> docker default; explicit docker -> docker default. Either way
		// DaemonHost stays empty so the client keeps upstream client.FromEnv.
		for _, val := range []string{"", "docker"} {
			if val == "" {
				osUnsetForTest(t, ContainerRuntimeEnv)
			} else {
				t.Setenv(ContainerRuntimeEnv, val)
			}
			ctx := withEnv(context.Background())
			step := ir.Step{Name: "job", Container: &ir.Container{Image: "alpine:latest"}}
			exec, err := newDocker(ctx, step)
			require.NoError(t, err)
			assert.Equal(t, "", daemonHostOf(t, exec), "runtime %q must leave DaemonHost empty", val)
		}
	})

	t.Run("invalid_runtime_fails_the_step", func(t *testing.T) {
		t.Setenv(ContainerRuntimeEnv, "nerdctl")
		ctx := withEnv(context.Background())
		step := ir.Step{Name: "job", Container: &ir.Container{Image: "alpine:latest"}}
		_, err := newDocker(ctx, step)
		require.Error(t, err)
		assert.Contains(t, err.Error(), ContainerRuntimeEnv)
	})
}

func TestDockerExecutor_KillBeforeRunCancelsImmediately(t *testing.T) {
	t.Parallel()

	var dialed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dialed.Store(true)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	step := ir.Step{Name: "early-kill", Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"hi"}}}}
	ctx := runtime.WithEnv(context.Background(), runtime.NewEnv(context.Background(), step))
	cli := &Client{cfg: &Config{Container: &container.Config{}}, cli: newFakeDaemonSDK(t, server), containerID: "cid-1"}
	ctx = WithContainerClient(ctx, cli)

	exec := &docker{step: step, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	require.NoError(t, exec.Kill(syscall.SIGTERM))

	err := exec.Run(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, dialed.Load(), "Run must not dial daemon after early Kill")
}

// Kill runs on another goroutine and may land at any point of Run. Each one
// must end Run with context.Canceled, and the race detector checks the state
// Kill shares with Run.
func TestDockerExecutor_KillDuringRun(t *testing.T) {
	t.Parallel()

	// The daemon answers no request, so only Kill can end Run.
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		select {
		case <-req.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)

	cfg, err := LoadConfigFromMap(map[string]any{"image": "alpine", "platform": "linux/amd64", "pull": "never"}, nil)
	require.NoError(t, err)
	cfg.DaemonHost = "tcp://" + strings.TrimPrefix(server.URL, "http://")

	step := ir.Step{Name: "kill-during-run", Commands: []ir.CommandEntry{{Command: "true"}}}
	ctx := runtime.NewContextForTest(context.Background(), &ir.DAG{Name: "dag", MaxCleanUpTime: time.Minute}, "run-1", "test.log")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	exec := &docker{cfg: cfg, step: step, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}

	runErr := make(chan error, 1)
	go func() { runErr <- exec.Run(ctx) }()
	require.NoError(t, exec.Kill(syscall.SIGTERM))

	select {
	case err := <-runErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Kill")
	}
}
