// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/sandbox/wire"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v3/internal/service/worker"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// The server reaches the sandboxes of the host of a worker through the
// coordinator: two workers that share the folder of the sandboxes are one
// host, named by the first of them, and a worker that manages no sandboxes
// is no host. A list keeps what the host says of each sandbox, of each
// sign-in, of its settings, and of each image and agent CLI that it keeps,
// and a stop, a deletion, a sign-out, a check, or a change of the settings
// that the host refuses fails as it does on the host. A stop returns once
// the sandbox agreed, and its end, which can come much later, tells how it
// went. A deletion of each unused image and agent CLI that deleted some and
// then failed returns both.
func TestWorkerSandboxes(t *testing.T) {
	t.Parallel()
	coord := startCoordinator(t)
	lastUsed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	listed := []storage.Info{
		{
			Namespace: storage.Namespace{ID: "ns-1", Name: "payments", Remote: true}, Name: "dev", State: storage.StateRunning,
			Image: "alpine", Digest: "sha256:abc", Size: 2048, LastUsed: lastUsed, CPUs: 2, Memory: 4 << 30, Disk: 20 << 30,
			Uses: []storage.Use{{DAG: "etl", Run: ir.DAGRunRef{Name: "etl", ID: "run-1"}, Step: "build"}},
		},
		{Namespace: storage.Namespace{Name: "default"}, Name: "busy", State: storage.StateStopped, Image: "ubuntu", Digest: "sha256:def"},
	}
	host := newWorkerHost(listed...)
	startWorker(t, coord, "gpu-1@101", host, nil)
	startWorker(t, coord, "gpu-1@100", host, nil)
	startWorker(t, coord, "cpu-1", nil, nil)
	workers := frontend.WorkerSandboxesForTest(coord.client(t))
	ctx := t.Context()

	var hosts []apiv1.WorkerSandboxHost
	require.Eventually(t, func() bool {
		var err error
		hosts, err = workers.Hosts(ctx)
		return err == nil && len(hosts) == 1 && len(hosts[0].Workers) == 2
	}, 10*time.Second, 50*time.Millisecond)
	assert.Equal(t, []apiv1.WorkerSandboxHost{{
		ID: "host-a", Name: "gpu-1@100", Ready: true, Connected: true, Workers: []string{"gpu-1@100", "gpu-1@101"},
	}}, hosts)

	sandboxes, worker, err := workers.Host(ctx, "host-a")
	require.NoError(t, err)
	assert.Contains(t, []string{"gpu-1@100", "gpu-1@101"}, worker)
	got, err := sandboxes.List(ctx)
	require.NoError(t, err)
	assert.Equal(t, listed, got)

	_, err = sandboxes.Stop(ctx, storage.Namespace{Name: "default"}, "busy")
	require.ErrorIs(t, err, client.ErrInUse)
	assert.Equal(t, "the sandbox is in use: the step build of etl runs in it", err.Error())
	_, err = sandboxes.Delete(ctx, storage.Namespace{Name: "default"}, "gone")
	require.ErrorIs(t, err, storage.ErrNotFound)
	ending, err := sandboxes.Delete(ctx, storage.Namespace{ID: "ns-1", Name: "payments"}, "dev")
	require.NoError(t, err)
	require.NoError(t, ending.Wait(ctx))

	ending, err = sandboxes.Stop(ctx, storage.Namespace{Name: "default"}, "slow")
	require.NoError(t, err)
	moment, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, ending.Wait(moment), context.DeadlineExceeded)
	host.slow.end(errors.New("the sandbox stopped, but Dagu could not save its files"))
	require.EqualError(t, ending.Wait(ctx), "the sandbox stopped, but Dagu could not save its files")

	payments := storage.Namespace{ID: "ns-1", Name: "payments"}
	signIns, err := sandboxes.SignIns(ctx, payments)
	require.NoError(t, err)
	assert.Equal(t, []storage.SignIn{{CLI: "claude", SignedIn: true}, {CLI: "codex"}}, signIns)
	require.ErrorIs(t, sandboxes.SignOut(ctx, payments, "codex"), storage.ErrNotFound)
	require.ErrorIs(t, sandboxes.SignOut(ctx, payments, "goose"), storage.ErrNotFound, "a CLI that no person signs in")
	require.NoError(t, sandboxes.SignOut(ctx, payments, "claude"))
	assert.Equal(t, []string{"delete payments@ns-1/dev", "stop default@/slow", "sign out payments@ns-1/claude"}, host.done())

	settings, err := sandboxes.Settings(ctx)
	require.NoError(t, err)
	assert.Equal(t, hostSettings(), settings)
	set := storage.HostSettings{MaxCPUs: new(0), KeepUnused: new(14 * 24 * time.Hour), DefaultImage: new("python:3.13")}
	settings, err = sandboxes.SetSettings(ctx, set)
	require.NoError(t, err)
	assert.Equal(t, storage.SettingSource{Kind: storage.SourceUI}, settings.KeepUnused.Source)
	assert.Equal(t, 14*24*time.Hour, settings.KeepUnused.Value)
	assert.Equal(t, []storage.HostSettings{set}, host.sets)
	_, err = sandboxes.SetSettings(ctx, storage.HostSettings{MaxMemory: new(int64(8 << 30))})
	require.ErrorIs(t, err, storage.ErrSetByConfiguration)
	_, err = sandboxes.SetSettings(ctx, storage.HostSettings{DefaultCPUs: new(0)})
	require.ErrorIs(t, err, storage.ErrInvalidSetting)
	assert.Equal(t, "invalid setting: sandbox.default_cpus must be 1 or more", err.Error())

	cache, err := sandboxes.ListCache(ctx)
	require.NoError(t, err)
	assert.Equal(t, workerCache(), cache)
	_, err = sandboxes.DeleteCache(ctx, "sha256:aaa")
	require.ErrorIs(t, err, storage.ErrCacheInUse)
	assert.Equal(t, "in use by the sandbox dev of namespace payments", err.Error())
	_, err = sandboxes.DeleteCache(ctx, "sha256:fff")
	require.ErrorIs(t, err, storage.ErrNotFound)
	deleted, err := sandboxes.DeleteCache(ctx, "sha256:bbb")
	require.NoError(t, err)
	assert.Equal(t, workerCache()[1], deleted)
	unused, err := sandboxes.DeleteUnusedCache(ctx)
	require.EqualError(t, err, "delete the agent CLI codex: permission denied")
	assert.Equal(t, workerCache()[1:2], unused)

	var lacks *sandbox.HostError
	require.ErrorAs(t, sandboxes.Check(ctx), &lacks)
	assert.Equal(t, []sandbox.Need{{What: "KVM", Fix: "sudo modprobe kvm"}}, lacks.Missing)

	_, _, err = workers.Host(ctx, "host-b")
	require.ErrorIs(t, err, apiv1.ErrSandboxHostNotFound)

	// While no coordinator runs, no worker reports a host. A coordinator
	// that does not list its workers leaves out theirs alone, and a host
	// that the others do not report may be one of its. The error names
	// neither the coordinator nor why it failed, since any viewer of a
	// namespace reads it.
	hosts, err = frontend.WorkerSandboxesForTest((&testCoordinator{}).client(t)).Hosts(ctx)
	require.NoError(t, err)
	assert.Empty(t, hosts)
	partial := frontend.WorkerSandboxesForTest((&testCoordinator{
		members: append(slices.Clone(coord.members), closedCoordinator(t)),
	}).client(t))
	hosts, err = partial.Hosts(ctx)
	require.EqualError(t, err, "a coordinator did not list its workers")
	assert.Len(t, hosts, 1)
	_, _, err = partial.Host(ctx, "host-a")
	require.NoError(t, err)
	_, _, err = partial.Host(ctx, "host-b")
	require.ErrorIs(t, err, apiv1.ErrSandboxCallFailed)
}

// A worker of an older release than the server does not know a call that
// the server makes. It answers with a text and no kind, as released workers
// do, and the server says to upgrade the worker.
func TestWorkerSandboxesOutdated(t *testing.T) {
	t.Parallel()
	coord := startCoordinator(t)
	startWorker(t, coord, "gpu-1", newWorkerHost(), nil)
	workers := frontend.WorkerSandboxesForTest(newerServer{coord.client(t)})
	ctx := t.Context()

	var sandboxes apiv1.SandboxHost
	require.Eventually(t, func() bool {
		var err error
		sandboxes, _, err = workers.Host(ctx, "host-a")
		return err == nil
	}, 10*time.Second, 50*time.Millisecond)
	_, err := sandboxes.ListCache(ctx)
	require.ErrorIs(t, err, apiv1.ErrSandboxWorkerOutdated)
	assert.EqualError(t, err, "upgrade the worker gpu-1, which is of an older release than the server")
}

// newerServer is a client of the coordinators that calls the sandboxes of
// workers as a server of a newer release does: each action asks for the
// operation that comes after the last that this release knows.
type newerServer struct{ coordinator.Client }

func (c newerServer) CallSandbox(ctx context.Context, call *coordinatorv1.SandboxCall) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	stream, err := c.Client.CallSandbox(ctx, call)
	if err != nil {
		return nil, err
	}
	return newerCall{stream}, nil
}

type newerCall struct {
	coordinatorv1.CoordinatorService_CallSandboxClient
}

func (c newerCall) Send(request *coordinatorv1.SandboxRequest) error {
	if action := request.GetAction(); action != nil {
		action.Operation = coordinatorv1.SandboxOperation(len(coordinatorv1.SandboxOperation_name))
	}
	return c.CoordinatorService_CallSandboxClient.Send(request)
}

// A deletion goes on once the server no longer waits for its end, and the
// worker logs the error of an end that fails, which no caller hears then.
func TestWorkerSandboxEndAfterServerLeft(t *testing.T) {
	t.Parallel()
	coord := startCoordinator(t)
	host := newWorkerHost()
	var log logBuffer
	startWorker(t, coord, "gpu-1", host, &log)
	workers := frontend.WorkerSandboxesForTest(coord.client(t))
	ctx := t.Context()
	require.Eventually(t, func() bool {
		hosts, err := workers.Hosts(ctx)
		return err == nil && len(hosts) == 1
	}, 10*time.Second, 50*time.Millisecond)
	sandboxes, _, err := workers.Host(ctx, "host-a")
	require.NoError(t, err)

	callCtx, leave := context.WithCancel(ctx)
	ending, err := sandboxes.Delete(callCtx, storage.Namespace{Name: "default"}, "slow")
	require.NoError(t, err)
	leave()
	require.ErrorIs(t, ending.Wait(ctx), context.Canceled)
	host.slow.end(errors.New("remove the files of the deleted sandbox: permission denied"))

	type entry struct{ Level, Msg, Operation, Namespace, Name, Err string }
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var failed []entry
		for line := range strings.Lines(log.String()) {
			var e entry
			if json.Unmarshal([]byte(line), &e) == nil && e.Level == "ERROR" {
				failed = append(failed, e)
			}
		}
		assert.Equal(c, []entry{{
			Level: "ERROR", Msg: "A stop or a deletion of a sandbox failed", Operation: "delete", Namespace: "default", Name: "slow",
			Err: "remove the files of the deleted sandbox: permission denied",
		}}, failed)
	}, 5*time.Second, 20*time.Millisecond)
}

// A terminal runs its shell in a sandbox of the host of a worker as in one
// of the server: the notes of the open, the input, the output, the size of
// the terminal, and the end of the shell pass, and the worker closes the
// sandbox once the shell ended. A terminal that closes, or a worker that
// stops, ends the shell on the worker, and the terminal learns why.
func TestWorkerSandboxShell(t *testing.T) {
	t.Parallel()
	coord := startCoordinator(t)
	host := newWorkerHost()
	stopWorker := startWorker(t, coord, "gpu-1", host, nil)
	workers := frontend.WorkerSandboxesForTest(coord.client(t))
	ctx := t.Context()
	require.Eventually(t, func() bool {
		hosts, err := workers.Hosts(ctx)
		return err == nil && len(hosts) == 1
	}, 10*time.Second, 50*time.Millisecond)
	sandboxes, _, err := workers.Host(ctx, "host-a")
	require.NoError(t, err)
	shells := sandboxes.(terminal.Sandboxes)
	payments := namespace.Namespace{ID: "ns-1", Name: "payments"}

	t.Run("Exit", func(t *testing.T) {
		var log bytes.Buffer
		box, err := shells.OpenShell(ctx, payments, "dev", "alpine", &log)
		require.NoError(t, err)
		assert.Equal(t, "made the sandbox dev from alpine\n", log.String())
		assert.Equal(t, storage.Namespace{ID: "ns-1", Name: "payments"}, receive(t, host.opened))

		stdin, input := io.Pipe()
		output := newLineReader()
		shell, err := box.StartShell(ctx, []string{"TERM=xterm-256color"}, guest.TerminalSize{Rows: 24, Cols: 80}, stdin, output)
		require.NoError(t, err)
		start := receive(t, host.box.started)
		assert.Equal(t, &wire.TerminalSize{Rows: 24, Cols: 80}, start.Terminal)
		assert.Contains(t, start.Env, "TERM=xterm-256color")

		_, err = input.Write([]byte("hello\n"))
		require.NoError(t, err)
		assert.Equal(t, "hello\n", output.line(t))
		require.NoError(t, shell.Resize(guest.TerminalSize{Rows: 40, Cols: 120}))
		assert.Equal(t, wire.Resize{Rows: 40, Cols: 120}, receive(t, host.box.resized))

		_, err = input.Write([]byte("exit\n"))
		require.NoError(t, err)
		require.NoError(t, shell.Wait())
		require.NoError(t, box.Close())
		receive(t, host.box.closed)
		require.ErrorIs(t, shell.Signal(os.Kill), os.ErrProcessDone)
	})

	t.Run("SignIn", func(t *testing.T) {
		var log bytes.Buffer
		box, err := shells.OpenSignIn(ctx, payments, "claude", &log)
		require.NoError(t, err)
		assert.Equal(t, "opened the sign-in of claude\n", log.String())
		assert.Equal(t, storage.Namespace{ID: "ns-1", Name: "payments"}, receive(t, host.opened))

		stdin, input := io.Pipe()
		output := newLineReader()
		shell, err := box.StartShell(ctx, nil, guest.TerminalSize{Rows: 24, Cols: 80}, stdin, output)
		require.NoError(t, err)
		receive(t, host.box.started)
		_, err = input.Write([]byte("code\n"))
		require.NoError(t, err)
		assert.Equal(t, "code\n", output.line(t))
		_, err = input.Write([]byte("exit\n"))
		require.NoError(t, err)
		require.NoError(t, shell.Wait())
		require.NoError(t, box.Close())
		receive(t, host.box.closed)
	})

	t.Run("TerminalCloses", func(t *testing.T) {
		box, err := shells.OpenShell(ctx, payments, "dev", "", io.Discard)
		require.NoError(t, err)
		receive(t, host.opened)
		stdin, _ := io.Pipe()
		shell, err := box.StartShell(ctx, nil, guest.TerminalSize{Rows: 24, Cols: 80}, stdin, io.Discard)
		require.NoError(t, err)
		receive(t, host.box.started)

		require.NoError(t, box.Close())
		receive(t, host.box.closed)
		require.Error(t, shell.Wait())
	})

	t.Run("WorkerStops", func(t *testing.T) {
		box, err := shells.OpenShell(ctx, payments, "dev", "", io.Discard)
		require.NoError(t, err)
		receive(t, host.opened)
		stdin, _ := io.Pipe()
		shell, err := box.StartShell(ctx, nil, guest.TerminalSize{Rows: 24, Cols: 80}, stdin, io.Discard)
		require.NoError(t, err)
		receive(t, host.box.started)

		stopWorker()
		receive(t, host.box.closed)
		require.EqualError(t, shell.Wait(), "the worker gpu-1 is stopping")
		require.NoError(t, box.Close())
	})
}

// logBuffer is a log that a worker writes while the test reads it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testCoordinator is a coordinator that serves on a port of the loopback.
type testCoordinator struct {
	members []serviceregistry.HostInfo
}

// noOtherNamespaces is the namespace source of a coordinator whose registry
// holds only the default namespace.
type noOtherNamespaces struct{}

func (noOtherNamespaces) Stores(context.Context, dispatch.NamespaceScope) (*coordinator.NamespaceStores, error) {
	return nil, errors.New("no namespace other than the default one is registered")
}

func (noOtherNamespaces) Namespaces() []dispatch.NamespaceScope { return nil }

func startCoordinator(t *testing.T) *testCoordinator {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().(*net.TCPAddr)
	owner := dispatch.CoordinatorEndpoint{ID: "coord-1", Host: addr.IP.String(), Port: addr.Port}
	server := grpc.NewServer()
	coordinatorv1.RegisterCoordinatorServiceServer(server, coordinator.NewHandler(coordinator.HandlerConfig{
		Owner: owner, Namespaces: noOtherNamespaces{},
	}))
	grpc_health_v1.RegisterHealthServer(server, health.NewServer())
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return &testCoordinator{members: []serviceregistry.HostInfo{
		{ID: owner.ID, Host: owner.Host, Port: owner.Port, Status: serviceregistry.ServiceStatusActive},
	}}
}

// closedCoordinator is a coordinator of the registry that does not answer.
func closedCoordinator(t *testing.T) serviceregistry.HostInfo {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().(*net.TCPAddr)
	require.NoError(t, listener.Close())
	return serviceregistry.HostInfo{ID: "coord-closed", Host: addr.IP.String(), Port: addr.Port, Status: serviceregistry.ServiceStatusActive}
}

// client returns a client of the coordinator, as the server or a worker
// has.
func (c *testCoordinator) client(t *testing.T) coordinator.Client {
	t.Helper()
	client := coordinator.New(staticRegistry{members: c.members}, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	return client
}

// staticRegistry is a registry of services whose members never change.
type staticRegistry struct {
	members []serviceregistry.HostInfo
}

func (staticRegistry) Register(context.Context, serviceregistry.ServiceName, serviceregistry.HostInfo) error {
	return nil
}

func (r staticRegistry) GetServiceMembers(context.Context, serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	return r.members, nil
}

func (staticRegistry) Unregister(context.Context) {}

func (staticRegistry) UpdateStatus(context.Context, serviceregistry.ServiceName, serviceregistry.ServiceStatus) error {
	return nil
}

// startWorker starts a worker of coord with the ID id, and returns what
// stops it. A worker with host manages the sandboxes of host, whose folder
// has the ID host-a. A worker with log logs to it, in JSON.
func startWorker(t *testing.T, coord *testCoordinator, id string, host worker.SandboxHost, log io.Writer) (stop func()) {
	t.Helper()
	w := worker.NewWorker(id, 1, coord.client(t), map[string]string{}, &config.Config{}, nil)
	w.SetHandler(idleHandler{})
	if host != nil {
		w.SetSandboxCheck(func() error { return nil })
		w.SetSandboxHost("host-a", id, host)
	}
	ctx := context.Background()
	if log != nil {
		ctx = logger.WithLogger(ctx, logger.NewLogger(logger.WithWriter(log), logger.WithFormat("json"), logger.WithQuiet()))
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.Start(ctx) }()
	stop = sync.OnceFunc(func() {
		assert.NoError(t, w.Stop(context.Background()))
		cancel()
		assert.NoError(t, <-done)
	})
	t.Cleanup(stop)
	return stop
}

// idleHandler is the handler of a worker that gets no task.
type idleHandler struct{}

func (idleHandler) Handle(context.Context, *coordinatorv1.Task) error {
	return errors.New("the test gives no task")
}

// workerHost is the folder of the sandboxes of the host of a worker. Its
// sandbox busy is in use, a stop or a deletion of its sandbox slow ends
// with slow, claude has a sign-in and codex none, and its shells and
// sign-ins run in box.
type workerHost struct {
	sandboxes []storage.Info
	opened    chan storage.Namespace
	box       *echoBox
	slow      *heldEnding

	mu sync.Mutex
	// actions has "stop namespace@ID/name", "delete namespace@ID/name", or
	// "sign out namespace@ID/cli".
	actions []string
	// sets has what each SetSettings that the host took set.
	sets []storage.HostSettings
}

func newWorkerHost(sandboxes ...storage.Info) *workerHost {
	return &workerHost{sandboxes: sandboxes, opened: make(chan storage.Namespace, 1), box: newEchoBox(), slow: newHeldEnding()}
}

func (h *workerHost) List(context.Context) ([]storage.Info, error) {
	return slices.Clone(h.sandboxes), nil
}

func (h *workerHost) Stop(_ context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return h.act("stop", ns, name)
}

func (h *workerHost) Delete(_ context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return h.act("delete", ns, name)
}

func (h *workerHost) act(action string, ns storage.Namespace, name string) (client.Ending, error) {
	switch name {
	case "busy":
		return nil, fmt.Errorf("%w: the step build of etl runs in it", client.ErrInUse)
	case "gone":
		return nil, fmt.Errorf("%w: %s", storage.ErrNotFound, name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.actions = append(h.actions, action+" "+ns.Name+"@"+ns.ID+"/"+name)
	if name == "slow" {
		return h.slow, nil
	}
	ended := newHeldEnding()
	ended.end(nil)
	return ended, nil
}

// heldEnding is an end of a sandbox that comes once end is called.
type heldEnding struct {
	done chan struct{}
	err  error
}

func newHeldEnding() *heldEnding {
	return &heldEnding{done: make(chan struct{})}
}

// end ends it with err.
func (e *heldEnding) end(err error) {
	e.err = err
	close(e.done)
}

func (e *heldEnding) Wait(ctx context.Context) error {
	select {
	case <-e.done:
		return e.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *workerHost) done() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.actions)
}

func (h *workerHost) Check(context.Context) error {
	return &sandbox.HostError{Missing: []sandbox.Need{{What: "KVM", Fix: "sudo modprobe kvm"}}}
}

func (h *workerHost) OpenShell(_ context.Context, ns storage.Namespace, name, image string, log io.Writer) (worker.TerminalSandbox, error) {
	if _, err := fmt.Fprintf(log, "made the sandbox %s from %s\n", name, image); err != nil {
		return nil, err
	}
	h.opened <- ns
	return h.box, nil
}

func (h *workerHost) SignIns(context.Context, storage.Namespace) ([]storage.SignIn, error) {
	return []storage.SignIn{{CLI: "claude", SignedIn: true}, {CLI: "codex"}}, nil
}

func (h *workerHost) SignOut(_ context.Context, ns storage.Namespace, cli string) error {
	switch cli {
	case "claude":
		_, err := h.act("sign out", ns, cli)
		return err
	case "codex":
		return fmt.Errorf("%w: %s has no sign-in", storage.ErrNotFound, cli)
	}
	return fmt.Errorf("%w: %q", storage.ErrNoSignIn, cli)
}

// Settings returns hostSettings, whose max_memory a variable sets.
func (h *workerHost) Settings(context.Context) (storage.SettingsReport, error) {
	return hostSettings(), nil
}

// SetSettings refuses a max_memory, which a variable sets, and a default of
// no CPUs, and else returns the settings with keep_unused as set sets it.
func (h *workerHost) SetSettings(_ context.Context, set storage.HostSettings) (storage.SettingsReport, error) {
	switch {
	case set.MaxMemory != nil:
		return storage.SettingsReport{}, fmt.Errorf("sandbox.max_memory: %w", storage.ErrSetByConfiguration)
	case set.DefaultCPUs != nil && *set.DefaultCPUs < 1:
		return storage.SettingsReport{}, fmt.Errorf("%w: sandbox.default_cpus must be 1 or more", storage.ErrInvalidSetting)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sets = append(h.sets, set)
	report := hostSettings()
	if set.KeepUnused != nil {
		report.KeepUnused = storage.Setting[time.Duration]{Value: *set.KeepUnused, Source: storage.SettingSource{Kind: storage.SourceUI}}
	}
	return report, nil
}

// hostSettings are settings of a host whose configuration sets max_memory
// by a variable, of which a person set default_cpus, and which deletes no
// unused sandbox.
func hostSettings() storage.SettingsReport {
	builtIn := storage.SettingSource{Kind: storage.SourceDefault}
	return storage.SettingsReport{
		MaxMemory: storage.Limit[int64]{
			Setting: storage.Setting[int64]{Value: 12 << 30, BuiltIn: 8 << 30, Source: storage.SettingSource{Kind: storage.SourceEnv, Name: "DAGU_SANDBOX_MAX_MEMORY"}},
			Used:    4 << 30, Total: 16 << 30,
		},
		MaxCPUs:       storage.Limit[int]{Setting: storage.Setting[int]{Source: builtIn}, Used: 2, Total: 8},
		MaxDisk:       storage.Limit[int64]{Setting: storage.Setting[int64]{Value: 60 << 30, BuiltIn: 60 << 30, Source: builtIn}, Used: 12 << 30, Total: 500 << 30},
		KeepUnused:    storage.Setting[time.Duration]{Source: builtIn},
		DefaultImage:  storage.Setting[string]{Value: "node:26", BuiltIn: "node:26", Source: builtIn},
		DefaultCPUs:   storage.Setting[int]{Value: 4, BuiltIn: 2, Source: storage.SettingSource{Kind: storage.SourceUI}},
		DefaultMemory: storage.Setting[int64]{Value: 4 << 30, BuiltIn: 4 << 30, Source: builtIn},
		DefaultDisk:   storage.Setting[int64]{Value: 20 << 30, BuiltIn: 20 << 30, Source: builtIn},
	}
}

// workerCache is what the host keeps: node:26, which the sandbox dev of
// payments and the sandbox of a run need, and claude and codex, which
// nothing needs.
func workerCache() []storage.CacheItem {
	lastUsed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	return []storage.CacheItem{
		{
			ID: "sha256:aaa", Kind: storage.CacheImage, Names: []string{"node:26"}, Size: 300 << 20, LastUsed: lastUsed,
			NeededBy: []storage.CacheNeed{{Namespace: storage.Namespace{Name: "default"}}, {Namespace: storage.Namespace{ID: "ns-1", Name: "payments", Remote: true}, Name: "dev"}},
		},
		{ID: "sha256:bbb", Kind: storage.CacheCLI, Names: []string{"claude 2.1.0"}, Size: 200 << 20, LastUsed: lastUsed},
		{ID: "sha256:ccc", Kind: storage.CacheCLI, Names: []string{"codex"}, Size: 100 << 20, LastUsed: lastUsed},
	}
}

func (h *workerHost) ListCache(context.Context) ([]storage.CacheItem, error) {
	return workerCache(), nil
}

// DeleteCache refuses node:26, which a sandbox needs, and deletes claude.
func (h *workerHost) DeleteCache(_ context.Context, id string) (storage.CacheItem, error) {
	cache := workerCache()
	switch id {
	case cache[0].ID:
		return storage.CacheItem{}, fmt.Errorf("%w by the sandbox dev of namespace payments", storage.ErrCacheInUse)
	case cache[1].ID:
		return cache[1], nil
	}
	return storage.CacheItem{}, fmt.Errorf("%w: %s", storage.ErrNotFound, id)
}

// DeleteUnusedCache deletes claude, and fails to delete codex.
func (h *workerHost) DeleteUnusedCache(context.Context) ([]storage.CacheItem, error) {
	return workerCache()[1:2], errors.New("delete the agent CLI codex: permission denied")
}

func (h *workerHost) OpenSignIn(_ context.Context, ns storage.Namespace, cli string, log io.Writer) (worker.TerminalSandbox, error) {
	if _, err := fmt.Fprintf(log, "opened the sign-in of %s\n", cli); err != nil {
		return nil, err
	}
	h.opened <- ns
	return h.box, nil
}

// echoBox is a sandbox whose command echoes its input and exits at the
// input "exit".
type echoBox struct {
	started chan wire.Start
	resized chan wire.Resize
	closed  chan struct{}
}

func newEchoBox() *echoBox {
	return &echoBox{started: make(chan wire.Start, 1), resized: make(chan wire.Resize, 1), closed: make(chan struct{}, 1)}
}

func (b *echoBox) Command(ctx context.Context, vars []string) (*guest.Cmd, error) {
	host, init := net.Pipe()
	go b.serve(init)
	cmd := guest.Command(ctx, host, "/bin/sh")
	cmd.Dir, cmd.Env = "/root", vars
	return cmd, nil
}

func (b *echoBox) Close() error {
	b.closed <- struct{}{}
	return nil
}

// serve is the side of init of the session of the shell.
func (b *echoBox) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r, w := wire.NewInitReader(conn), wire.NewWriter(conn)
	m, err := r.Read()
	if err != nil {
		return
	}
	b.started <- m.(wire.Start)
	if w.Write(wire.Started{Pid: 2}) != nil {
		return
	}
	for {
		m, err := r.Read()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case wire.Stdin:
			if strings.Contains(string(m), "exit") {
				_ = w.Write(wire.Exit{})
				return
			}
			if w.Write(wire.StdinCredit{Bytes: len(m)}) != nil || w.Write(wire.Stdout(m)) != nil {
				return
			}
		case wire.Resize:
			b.resized <- m
		case wire.Signal:
			_ = w.Write(wire.Exit{Signal: m.Number})
			return
		}
	}
}

// lineReader is the output of a terminal, read by line.
type lineReader struct {
	lines chan string
	mu    sync.Mutex
	buf   []byte
}

func newLineReader() *lineReader { return &lineReader{lines: make(chan string, 16)} }

func (r *lineReader) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	for {
		i := bytes.IndexByte(r.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		r.lines <- string(r.buf[:i+1])
		r.buf = r.buf[i+1:]
	}
}

func (r *lineReader) line(t *testing.T) string {
	t.Helper()
	return receive(t, r.lines)
}

// receive returns the next value of ch, or fails the test when none comes
// in time.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("no value came in time")
		var zero T
		return zero
	}
}
