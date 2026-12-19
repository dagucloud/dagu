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

func TestDockerExecutor_ConcurrentRunAndKillRaceFree(t *testing.T) {
	t.Parallel()

	started := make(chan struct{}, 1)
	var execCreates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/containers/cid-race/json"):
			writeDockerJSON(w, `{"Id":"cid-race","State":{"Running":true},"Config":{"Env":[]}}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/containers/cid-race/exec"):
			if execCreates.Add(1) == 1 {
				writeDockerJSON(w, `{"Id":"exec-race"}`)
			} else {
				writeDockerJSON(w, `{"Id":"exec-signal"}`)
			}
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/exec/exec-race/start"):
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("test Docker server does not support hijacking")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijack attach connection: %v", err)
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = conn.Write([]byte("HTTP/1.1 101 UPGRADED\r\n" +
				"Content-Type: application/vnd.docker.multiplexed-stream\r\n" +
				"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n"))
			select {
			case started <- struct{}{}:
			default:
			}
			buf := make([]byte, 1)
			_, _ = conn.Read(buf)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/exec/exec-signal/start"):
			writeDockerJSON(w, `{}`)
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/exec/exec-race/json"):
			writeDockerJSON(w, `{"ID":"exec-race","ContainerID":"cid-race","Running":false,"ExitCode":137}`)
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/exec/exec-signal/json"):
			writeDockerJSON(w, `{"ID":"exec-signal","ContainerID":"cid-race","Running":false,"ExitCode":0}`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	step := ir.Step{Name: "race-step", Commands: []ir.CommandEntry{{Command: "sleep", Args: []string{"10"}}}}
	ctx := runtime.WithEnv(context.Background(), runtime.NewEnv(context.Background(), step))
	cli := &Client{cfg: &Config{Container: &container.Config{}}, cli: newFakeDaemonSDK(t, server), containerID: "cid-race"}
	cli.started.Store(true)
	ctx = WithContainerClient(ctx, cli)

	exec := &docker{step: step, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	done := make(chan error, 1)
	go func() {
		done <- exec.Run(ctx)
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for exec start")
	}

	require.NoError(t, exec.Kill(syscall.SIGTERM))
	require.NoError(t, exec.Kill(syscall.SIGTERM))

	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit after Kill")
	}
}

func TestDockerExecutor_KillWithNilDAGDoesNotPanic(t *testing.T) {
	t.Parallel()

	var stopCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/containers/cid-nildag/json") {
			writeDockerJSON(w, `{"Id":"cid-nildag","State":{"Running":true}}`)
			return
		}
		stopCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	done := make(chan struct{})
	defer close(done)

	cli := &Client{cfg: &Config{Container: &container.Config{}}, cli: newFakeDaemonSDK(t, server), containerID: "cid-nildag"}
	cli.started.Store(true)
	exec := &docker{
		step:      ir.Step{Name: "nil-dag"},
		context:   context.Background(),
		container: cli,
		done:      done,
	}

	require.NotPanics(t, func() {
		_ = exec.Kill(syscall.SIGTERM)
	})
	assert.GreaterOrEqual(t, stopCalls.Load(), int32(1))
}
