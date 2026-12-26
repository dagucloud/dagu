// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// testLimits are the limits of the hosts of these tests.
var testLimits = limits{MaxRunning: 1, MaxMemory: 1 << 30, MaxDisk: 1 << 30, KeepUnused: time.Hour}

// A step that needs a sandbox while sandbox.max_running run waits, and its
// log says why. Once a sandbox is idle, Dagu stops it, and the step runs.
func TestMaxRunning(t *testing.T) {
	host := tempDir(t)
	digest := addImage(t, host, "a")
	// Both sandboxes are whole before an owner starts: the cleanup at its
	// start deletes a sandbox that no step used yet.
	dirA, dirB := addBox(t, host, "a", digest, 0, time.Now()), addBox(t, host, "b", digest, 0, time.Now())
	a, b := serveOwner(t, host, dirA, testLimits, &fakeKind{}), serveOwner(t, host, dirB, testLimits, &fakeKind{})

	leaseA, err := askTestLease(a.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	var logB syncBuffer
	leased := make(chan net.Conn, 1)
	go func() {
		conn, err := askTestLease(b.cfg.Dir, testSettings(), testLimits, &logB)
		assert.NoError(t, err)
		leased <- conn
	}()
	require.Eventually(t, func() bool {
		return bytes.Contains(logB.Bytes(), []byte("sandbox.max_running is 1, and no place among the sandboxes that run on this host is free. The step waits in turn until one of them is idle, and Dagu stops that one."))
	}, 5*time.Second, 10*time.Millisecond)
	select {
	case <-leased:
		t.Fatal("the step ran while the other sandbox was in use")
	case <-time.After(3 * slotPoll):
	}

	require.NoError(t, leaseA.Close())
	select {
	case conn := <-leased:
		require.NoError(t, conn.Close())
	case <-time.After(5 * time.Second):
		t.Fatal("the step still waits")
	}
	select {
	case <-a.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the idle sandbox did not stop")
	}
	assert.True(t, a.kind.(*fakeKind).stopped(), "the idle sandbox was saved and stopped")
}

// The owners that wait for a place take the places that come free in the
// order in which they came, and an owner that ended, as one killed, holds
// none.
func TestTakeSlot(t *testing.T) {
	host := tempDir(t)
	running := filepath.Join(host, runningDir)
	require.NoError(t, os.MkdirAll(running, dirMode))
	// The file of an owner that was killed, whose lock nobody holds.
	require.NoError(t, os.WriteFile(filepath.Join(running, key("killed")), []byte("killed"), fileMode))
	ctx := t.Context()
	a, err := takeSlot(ctx, host, "a", one, nil)
	require.NoError(t, err)

	// A wait canceled after it took a turn returns the cancel alone, which
	// the owner does not report.
	canceled, cancel := context.WithCancel(ctx)
	_, err = takeSlot(canceled, host, "b", one, func(int) { cancel() })
	require.Equal(t, context.Canceled, err)

	took := map[string]chan *held{"c": make(chan *held, 1), "d": make(chan *held, 1)}
	waits := make(chan struct{}, 2)
	wait := func(dir string) {
		go func() {
			slot, err := takeSlot(ctx, host, dir, one, func(int) { waits <- struct{}{} })
			assert.NoError(t, err)
			took[dir] <- slot
		}()
		receive(t, waits)
	}
	wait("c")
	wait("d")

	require.NoError(t, a.release())
	c := receive(t, took["c"])
	select {
	case <-took["d"]:
		t.Fatal("a later owner took the place")
	case <-time.After(3 * slotPoll):
	}
	require.NoError(t, c.release())
	require.NoError(t, receive(t, took["d"]).release())
	entries, err := os.ReadDir(filepath.Join(host, waitingDir))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A wait for a place reads sandbox.max_running at each look: once it is
// larger, the wait takes a place while the other sandbox still runs.
func TestSlotLimitRises(t *testing.T) {
	host := tempDir(t)
	a, err := takeSlot(t.Context(), host, "a", one, nil)
	require.NoError(t, err)
	defer func() { _ = a.release() }()
	var limit atomic.Int64
	limit.Store(1)
	waits, took := make(chan int, 1), make(chan *held, 1)
	go func() {
		slot, err := takeSlot(t.Context(), host, "b", func() int { return int(limit.Load()) }, func(n int) { waits <- n })
		assert.NoError(t, err)
		took <- slot
	}()
	require.Equal(t, 1, receive(t, waits))
	limit.Store(2)
	require.NoError(t, receive(t, took).release())
}

// one is a limit of one sandbox that runs.
func one() int { return 1 }

// The owner whose turn is first asks the sandbox that a step used the
// longest ago to stop first, and then the next.
func TestStopIdlest(t *testing.T) {
	host := tempDir(t)
	var mu sync.Mutex
	var asked []string
	used := map[string]time.Time{}
	for i, name := range []string{"new", "old"} {
		dir := filepath.Join(host, name)
		require.NoError(t, os.MkdirAll(dir, dirMode))
		used[dir] = time.Now().Add(-time.Duration(i) * time.Hour)
		listener, err := sandbox.ListenUnix(dir, socketFile)
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				var req request
				_ = readFrame(conn, &req)
				mu.Lock()
				asked = append(asked, name)
				mu.Unlock()
				if name == "old" {
					_ = writeFrame(conn, reply{Stopped: &stopped{InUse: "1 step runs in it"}})
				} else {
					_ = writeFrame(conn, reply{Stopping: true})
				}
				_ = conn.Close()
			}
		}()
	}

	assert.Equal(t, filepath.Join(host, "new"), stopIdlest(used))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"old", "new"}, asked)
}

// An owner that a step asked to stop after the step gave up on the answer,
// as while the owner was busy, keeps its sandbox: the step may have stopped
// another one meanwhile.
func TestStopAfterAskerLeft(t *testing.T) {
	host := tempDir(t)
	o := serveTestOwner(t, host, "web", addImage(t, host, "a"))
	asker, conn := net.Pipe()
	require.NoError(t, asker.Close())

	handled := make(chan struct{})
	o.do(func() {
		o.stopFor(conn, &stopRequest{})
		close(handled)
	})
	receive(t, handled)
	select {
	case <-o.ended:
		t.Fatal("the owner ended")
	default:
	}
}

// A stop of a person hears that the owner stops the sandbox, and then, once
// the sandbox stopped and the owner ended, that it did.
func TestStopReply(t *testing.T) {
	host := tempDir(t)
	o := serveTestOwner(t, host, "web", addImage(t, host, "a"))
	conn, err := askTestLease(o.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	// Close returns once the owner released the lease.
	require.NoError(t, (&Sandbox{lease: conn}).Close())

	require.NoError(t, StopAndWait(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web"))
	assert.True(t, o.kind.(*fakeKind).stopped(), "the sandbox was saved and stopped")
	select {
	case <-o.ended:
	default:
		t.Fatal("the owner answered before it ended")
	}
}

// serveTestOwner starts the owner of a sandbox name of host, made from the
// image of digest d, with a fake kind.
func serveTestOwner(t *testing.T, host, name string, d digest.Digest) *owner {
	t.Helper()
	dir := filepath.Join(host, namedDir, "default", name)
	writeBox(t, dir, "default", d, 0, time.Now())
	return serveOwner(t, host, dir, testLimits, &fakeKind{})
}

// serveOwner starts the owner of the sandbox in dir of host, of the default
// namespace, with the limits lim until a lease brings others, and the kind
// k.
func serveOwner(t *testing.T, host, dir string, lim limits, k kind) *owner {
	t.Helper()
	return serveConfig(t, ownerConfig{Dir: dir, Host: host, Namespace: Namespace{Name: "default"}, Images: filepath.Join(host, imagesDir), Build: "test", Limits: lim}, k)
}

// serveConfig starts the owner of cfg with the kind k.
func serveConfig(t *testing.T, cfg ownerConfig, k kind) *owner {
	t.Helper()
	o, err := newOwner(cfg, k)
	require.NoError(t, err)
	o.log = log.New(io.Discard, "", 0)
	unlock := makeFolder(t, cfg.Dir)
	require.NoError(t, o.open())
	unlock()
	served := make(chan struct{})
	go func() {
		defer close(served)
		assert.NoError(t, o.serve())
		// The process of an owner ends once serve returned, which
		// releases its lock.
		assert.NoError(t, o.lock.Close())
	}()
	t.Cleanup(func() {
		o.do(o.terminate)
		<-served
	})
	return o
}

// makeFolder makes the folder of a sandbox and returns with its start lock
// held, as spawn does, so that the cleanup of another owner of the host does
// not delete it before its owner listens.
func makeFolder(t *testing.T, dir string) (unlock func()) {
	t.Helper()
	for {
		require.NoError(t, os.MkdirAll(dir, dirMode))
		unlock, err := takeStart(t.Context(), dir)
		if errors.Is(err, errFolderGone) {
			continue
		}
		require.NoError(t, err)
		return unlock
	}
}

// askTestLease asks the owner in dir for a lease with set and lim, and
// returns its connection once granted.
func askTestLease(dir string, set settings, lim limits, log io.Writer) (net.Conn, error) {
	conn, err := dial(dir)
	if err != nil {
		return nil, err
	}
	ask := request{Lease: &leaseRequest{Build: "test", Settings: set, Limits: lim}}
	box, err := askLease(context.Background(), conn, ask, log, nil)
	if err != nil {
		return nil, err
	}
	return box.lease, nil
}

func testSettings() settings {
	return settings{Image: "test", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came")
		panic("unreachable")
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

// syncBuffer is a bytes.Buffer that goroutines share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// fakeKind starts sandboxes that run no program, and whose files take
// scratch bytes beyond their folders. Its fields other than mu and last
// are set before the owner starts.
type fakeKind struct {
	mu      sync.Mutex
	last    *fakeMachine
	scratch int64
	// holdStart holds each start until release, or until the start is
	// canceled, holdSave each save and holdStop each stop until release,
	// or until the sandbox ended, and holdKilled the end of a stop of a
	// sandbox that was killed until release. Nil holds nothing.
	holdStart, holdSave, holdStop, holdKilled chan struct{}
	released                                  sync.Once
	// refuse returns the error of a start with cfg, or nil, and
	// failRecorded that of a start with cfg once it recorded its settings.
	refuse, failRecorded func(cfg machineConfig) error
}

func (k *fakeKind) check() error                  { return nil }
func (k *fakeKind) ownerCmd() *exec.Cmd           { return nil }
func (k *fakeKind) build() (string, error)        { return "test", nil }
func (k *fakeKind) verify(string) (string, error) { return "test", nil }

func (k *fakeKind) start(ctx context.Context, cfg machineConfig) (machine, error) {
	if k.holdStart != nil {
		select {
		case <-k.holdStart:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if k.refuse != nil {
		if err := k.refuse(cfg); err != nil {
			return nil, err
		}
	}
	if err := cfg.Started(); err != nil {
		return nil, err
	}
	if k.failRecorded != nil {
		if err := k.failRecorded(cfg); err != nil {
			return nil, err
		}
	}
	m := &fakeMachine{done: make(chan struct{}), scratch: k.scratch, cfg: cfg, holdSave: k.holdSave, holdStop: k.holdStop, holdKilled: k.holdKilled}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.last = m
	return m, nil
}

// release ends what holdStart and holdStop hold.
func (k *fakeKind) release() {
	k.released.Do(func() {
		for _, hold := range []chan struct{}{k.holdStart, k.holdSave, k.holdStop, k.holdKilled} {
			if hold != nil {
				close(hold)
			}
		}
	})
}

// stopped reports whether the last sandbox stopped with a save.
func (k *fakeKind) stopped() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last != nil && k.last.stopped.Load()
}

// lastConfig returns the configuration of the last sandbox that started.
func (k *fakeKind) lastConfig() machineConfig {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last.cfg
}

// lastMachine returns the last sandbox that started.
func (k *fakeKind) lastMachine() *fakeMachine {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last
}

type fakeMachine struct {
	once    sync.Once
	done    chan struct{}
	stopped atomic.Bool
	// err is how the sandbox ended by itself, set before done is closed.
	err                            error
	scratch                        int64
	cfg                            machineConfig
	holdSave, holdStop, holdKilled chan struct{}
}

// fail ends the sandbox by itself with err, as a crash does.
func (m *fakeMachine) fail(err error) {
	m.once.Do(func() {
		m.err = err
		close(m.done)
	})
}

func (m *fakeMachine) Accept() (net.Conn, error) {
	<-m.done
	return nil, errors.New("the sandbox ended")
}

func (m *fakeMachine) Share(string, *os.File, bool) (wire.Share, func(), error) {
	return wire.Share{}, nil, errors.New("no shares")
}

func (m *fakeMachine) Save(context.Context) error {
	if m.holdSave != nil {
		select {
		case <-m.holdSave:
		case <-m.done:
			return errors.New("the sandbox ended")
		}
	}
	return nil
}

func (m *fakeMachine) Stop(context.Context) error {
	if m.holdStop != nil {
		select {
		case <-m.holdStop:
		case <-m.done:
			if m.holdKilled != nil {
				<-m.holdKilled
			}
			return errors.New("the sandbox was killed")
		}
	}
	m.once.Do(func() {
		m.stopped.Store(true)
		close(m.done)
	})
	return nil
}

func (m *fakeMachine) Kill()                             { m.once.Do(func() { close(m.done) }) }
func (m *fakeMachine) Done() <-chan struct{}             { return m.done }
func (m *fakeMachine) Err() error                        { return m.err }
func (m *fakeMachine) Restored() bool                    { return false }
func (m *fakeMachine) Discarded() error                  { return nil }
func (m *fakeMachine) FullDisk(time.Time) (string, bool) { return "", false }
func (m *fakeMachine) Scratch() int64                    { return m.scratch }
