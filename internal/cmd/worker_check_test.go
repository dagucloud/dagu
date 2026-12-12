// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/worker"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// dagu worker --check prints the start line and what each coordinator
// showed, and fails when one does not pass.
func TestWorkerCheck(t *testing.T) {
	t.Parallel()

	reachable := startCheckCoordinator(t)
	unreachable := unusedAddress(t)
	for _, tc := range []struct {
		name         string
		coordinators string
		want         []string
		wantErr      string
	}{
		{
			name:         "Passes",
			coordinators: reachable,
			want: []string{
				"Peer transport: h2c (from no TLS source)\nCoordinator " + reachable + "\n  Transport: h2c (from no TLS source)\n  Reachable: yes\n",
				"  Coordinator answered: serving, and it accepted the call\n",
				"Every coordinator passed the check\n",
			},
		},
		{
			name:         "Unreachable",
			coordinators: reachable + "," + unreachable,
			want: []string{
				"Coordinator " + reachable + "\n  Transport: h2c (from no TLS source)\n  Reachable: yes\n",
				"  Cannot reach coordinator at " + unreachable + "\n",
			},
			wantErr: "1 of 2 coordinators did not pass the check",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			out, err := runWorkerCheck(t, "--worker.coordinators="+tc.coordinators)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantErr)
			}
			for _, want := range tc.want {
				assert.Contains(t, out, want)
			}
		})
	}
}

// With sandbox.mode: user, the check also runs the check of a worker at
// start, whatever the link check gives, and fails with it when the process
// cannot switch to the restricted user (Spec 092, "Start").
func TestWorkerCheckSandbox(t *testing.T) {
	t.Parallel()

	home := sandboxHome(t)
	startErr := workerSandboxCheck(t, home)
	if startErr == nil {
		t.Skip("the process can switch to the restricted user")
	}

	out, err := runWorkerCheckIn(t, home, "--worker.coordinators="+startCheckCoordinator(t))
	require.ErrorContains(t, err, startErr.Error())
	assert.Contains(t, out, "Sandbox: user, check failed ("+startErr.Error()+")\n")
	assert.Contains(t, out, "Every coordinator passed the check\n")

	// A link check that ends early still leaves the sandbox
	// check, and both errors.
	out, err = runWorkerCheckIn(t, home)
	require.ErrorContains(t, err, startErr.Error())
	require.ErrorIs(t, err, worker.ErrNoCoordinators)
	assert.Contains(t, out, "Sandbox: user, check failed ("+startErr.Error()+")\n")
}

// Without worker.coordinators, the check dials the coordinators in the
// service registry, then fails since the worker does not start without
// worker.coordinators. With an empty registry it fails as the worker does.
func TestWorkerCheckWithoutCoordinators(t *testing.T) {
	t.Parallel()

	t.Run("Registry", func(t *testing.T) {
		t.Parallel()

		home := checkHome(t)
		addr := startCheckCoordinator(t)
		registerCoordinator(t, home, addr)

		out, err := runWorkerCheckIn(t, home)

		require.EqualError(t, err, "worker.coordinators is required: set it to the address of a coordinator above that passed")
		assert.Contains(t, out, "Coordinator "+addr+"\n  Transport: h2c (from no TLS source)\n  Reachable: yes\n")
		assert.Contains(t, out, "  Coordinator answered: serving, and it accepted the call\n")
	})

	t.Run("RegistryNonePassed", func(t *testing.T) {
		t.Parallel()

		home := checkHome(t)
		addr := unusedAddress(t)
		registerCoordinator(t, home, addr)

		out, err := runWorkerCheckIn(t, home)

		require.EqualError(t, err, "worker.coordinators is required, and no coordinator in the service registry passed the check")
		assert.Contains(t, out, "  Cannot reach coordinator at "+addr+"\n")
	})

	t.Run("EmptyRegistry", func(t *testing.T) {
		t.Parallel()

		out, err := runWorkerCheck(t)

		require.EqualError(t, err, "worker.coordinators is required")
		assert.Equal(t, "Peer transport: h2c (from no TLS source)\n", out)
	})
}

// dagu worker --check launches no runs, so it starts no login shell, also
// when login_shell_path asks for the login shell PATH.
func TestWorkerCheckStartsNoLoginShell(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "shell-started")
	shell := filepath.Join(t.TempDir(), "shell")
	require.NoError(t, os.WriteFile(shell, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700))
	t.Setenv("SHELL", shell)
	t.Setenv("DAGU_LOGIN_SHELL_PATH", "always")

	_, err := runWorkerCheck(t)

	require.EqualError(t, err, "worker.coordinators is required")
	require.NoFileExists(t, marker)
}

func runWorkerCheck(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runWorkerCheckIn(t, checkHome(t), args...)
}

// runWorkerCheckIn runs dagu worker --check with home as DAGU_HOME and
// returns its standard output.
func runWorkerCheckIn(t *testing.T, home string, args ...string) (string, error) {
	t.Helper()
	command := cmd.CmdWorker()
	var out bytes.Buffer
	command.SetOut(&out)
	command.SetErr(io.Discard)
	command.SetArgs(append(checkArgs(home), args...))
	err := command.ExecuteContext(t.Context())
	return out.String(), err
}

// sandboxHome returns a DAGU_HOME whose config file sets sandbox.mode: user
// with a range of 100 IDs that holds no ID of the test process, so that only
// the host decides whether the check passes.
func sandboxHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	content := fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", freeSandboxUID(t, 100))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600))
	return home
}

// freeSandboxUID returns the first ID of a range of size IDs from 64011 on
// that holds no real, effective or supplementary ID of the test process.
func freeSandboxUID(t *testing.T, size int) int {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil && goruntime.GOOS != "windows" {
		require.NoError(t, err)
	}
	taken := append([]int{os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()}, groups...)
	first := 64011
	for moved := true; moved; {
		moved = false
		for _, id := range taken {
			if id >= first && id < first+size {
				first, moved = id+1, true
			}
		}
	}
	return first
}

// workerSandboxCheck returns the result of the check of a worker at start
// for the config file of home, with the config that dagu worker loads.
func workerSandboxCheck(t *testing.T, home string) error {
	t.Helper()
	command := cmd.CmdWorker()
	command.SetContext(t.Context())
	require.NoError(t, command.ParseFlags([]string{"--dagu-home", home, "--config", filepath.Join(home, "config.yaml")}))
	ctx, err := cmd.NewContext(command, cmd.WorkerFlagsForTest)
	require.NoError(t, err)
	return untrusted.CheckSandbox(ctx.Config.Sandbox, ctx.Config.Worker.MaxActiveRuns)
}

// checkHome returns a DAGU_HOME with an empty config file.
func checkHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte("# empty\n"), 0o600))
	return home
}

func checkArgs(home string) []string {
	return []string{"--dagu-home", home, "--config", filepath.Join(home, "config.yaml"), "--check"}
}

// registerCoordinator lists the coordinator at addr in the service registry
// of home until the test ends. Each address gets its own entry.
func registerCoordinator(t *testing.T, home, addr string) {
	t.Helper()
	command := cmd.CmdWorker()
	command.SetContext(t.Context())
	require.NoError(t, command.ParseFlags(checkArgs(home)))
	ctx, err := cmd.NewContext(command, cmd.WorkerFlagsForTest)
	require.NoError(t, err)

	host, portText, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	registry := file.NewServiceRegistry(ctx.Config)
	require.NoError(t, registry.Register(t.Context(), serviceregistry.ServiceNameCoordinator, serviceregistry.HostInfo{
		ID: "coordinator-" + portText, Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
	}))
	t.Cleanup(func() { registry.Unregister(context.Background()) })
}

// noOtherProjects is the project source of a coordinator whose registry
// holds only the default project. A worker takes tasks only from a
// coordinator that serves projects.
type noOtherProjects struct{}

func (noOtherProjects) Stores(context.Context, dispatch.ProjectScope) (*coordinator.ProjectStores, error) {
	return nil, errors.New("no project other than the default one is registered")
}

func (noOtherProjects) Projects() []dispatch.ProjectScope { return nil }

// startCheckCoordinator starts a coordinator on h2c that serves the health
// service and the worker list, and returns its address.
func startCheckCoordinator(t *testing.T) string {
	t.Helper()
	server := grpc.NewServer()
	coordinatorv1.RegisterCoordinatorServiceServer(server, coordinator.NewHandler(coordinator.HandlerConfig{Projects: noOtherProjects{}}))
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(server, healthServer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

func unusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	return addr
}
