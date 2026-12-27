// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image/imagetest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v3/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/sandbox/wire"
)

// testLimits are the limits of the hosts of these tests, which have room
// for one sandbox of testSettings.
var testLimits = storage.Limits{MaxMemory: 1 << 30, MaxDisk: 1 << 30, KeepUnused: time.Hour}

// testDefaults are the defaults of the hosts of these tests.
var testDefaults = storage.Defaults{Image: "test", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}

// configured returns the settings of a host that the configuration sets to
// lim.
func configured(lim storage.Limits) storage.HostSettings {
	return storage.HostSettings{MaxMemory: &lim.MaxMemory, MaxCPUs: &lim.MaxCPUs, MaxDisk: &lim.MaxDisk, KeepUnused: &lim.KeepUnused}
}

// A step whose sandbox does not fit beside those that run waits, and its
// log says why. Once the other sandbox is idle, Dagu stops it, and the step
// runs.
func TestWaitForShare(t *testing.T) {
	host := tempDir(t)
	digest := imagetest.Add(t, storage.Host{Dir: host}.Images(), "a")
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
		return bytes.Contains(logB.Bytes(), []byte("The sandbox needs 1GiB of memory, and the sandboxes that run on this host hold 1GiB of the 1GiB of sandbox.max_memory. "+
			"The step waits in turn until the sandbox fits, as Dagu stops idle sandboxes for it."))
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

// The owners that wait for a share take it in the order in which they came:
// a small sandbox that would fit does not pass a large one that waits before
// it. An owner that ended, as one killed, holds no share, and a wait that is
// canceled leaves no turn.
func TestTakeSlot(t *testing.T) {
	host := tempDir(t)
	running := filepath.Join(host, "running")
	require.NoError(t, os.MkdirAll(running, 0o700))
	// The file of an owner that was killed, whose lock nobody holds.
	killed, err := json.Marshal(storage.Share{Dir: "killed", Memory: 2 << 30})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(running, sandbox.Key("killed")), killed, 0o600))
	ctx := t.Context()
	limits := fixedLimits(storage.Limits{MaxMemory: 2 << 30})
	a, err := takeSlot(ctx, host, gib("a", 1), limits, nil)
	require.NoError(t, err)
	b, err := takeSlot(ctx, host, gib("b", 1), limits, nil)
	require.NoError(t, err)

	canceled, cancel := context.WithCancel(ctx)
	_, err = takeSlot(canceled, host, gib("canceled", 1), limits, func(string) { cancel() })
	require.Equal(t, context.Canceled, err)

	took := map[string]chan *storage.Held{"large": make(chan *storage.Held, 1), "small": make(chan *storage.Held, 1)}
	waits := make(chan string, 2)
	wait := func(need storage.Share) {
		go func() {
			slot, err := takeSlot(ctx, host, need, limits, func(text string) { waits <- text })
			assert.NoError(t, err)
			took[need.Dir] <- slot
		}()
	}
	wait(gib("large", 2))
	assert.Equal(t, "The sandbox needs 2GiB of memory, and the sandboxes that run on this host hold 2GiB of the 2GiB of sandbox.max_memory.", receive(t, waits))
	wait(gib("small", 1))
	assert.Equal(t, "The sandbox needs 1GiB of memory, and the sandboxes that run on this host hold 2GiB of the 2GiB of sandbox.max_memory. "+
		"Another sandbox waits for its share before it.", receive(t, waits))

	require.NoError(t, a.Release())
	select {
	case <-took["small"]:
		t.Fatal("a later owner took the share")
	case <-took["large"]:
		t.Fatal("a share that does not fit was taken")
	case <-time.After(3 * slotPoll):
	}
	require.NoError(t, b.Release())
	large := receive(t, took["large"])
	require.NoError(t, large.Release())
	require.NoError(t, receive(t, took["small"]).Release())
	entries, err := os.ReadDir(filepath.Join(host, "waiting"))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A wait for a share reads the limits at each look: once they are larger,
// it takes its share while the other sandbox still runs, and once the storage.Share
// alone is over them, it fails with the limit and its key.
func TestSlotLimitChanges(t *testing.T) {
	host := tempDir(t)
	var maxMemory atomic.Int64
	maxMemory.Store(2 << 30)
	limits := func() (storage.Limits, error) { return storage.Limits{MaxMemory: maxMemory.Load()}, nil }
	a, err := takeSlot(t.Context(), host, gib("a", 1), limits, nil)
	require.NoError(t, err)
	defer func() { _ = a.Release() }()
	type taken struct {
		slot *storage.Held
		err  error
	}
	wait := func(need storage.Share) <-chan taken {
		waits, done := make(chan string, 1), make(chan taken, 1)
		go func() {
			slot, err := takeSlot(t.Context(), host, need, limits, func(text string) { waits <- text })
			done <- taken{slot, err}
		}()
		receive(t, waits)
		return done
	}

	rises := wait(gib("rises", 2))
	maxMemory.Store(3 << 30)
	took := receive(t, rises)
	require.NoError(t, took.err)
	defer func() { _ = took.slot.Release() }()

	falls := wait(gib("falls", 2))
	maxMemory.Store(1 << 30)
	require.EqualError(t, receive(t, falls).err, "the sandbox asks for 2GiB of memory, over the 1GiB of sandbox.max_memory of this host")
}

// A lease of a sandbox that alone is over a limit fails before the owner
// stops anything, and the idle sandbox keeps running: one with another
// network once the limit fell below the memory of the sandbox, whose
// restart would keep the share that the sandbox holds, and one that asks
// for more memory than the limit.
func TestAdmitBeforeStop(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{}
	o := serveKindOwner(t, host, "web", k)
	idleAfterUse(t, o)
	running := k.lastMachine()

	lower := testLimits
	lower.MaxMemory = 512 << 20
	other := testSettings()
	other.Network = []string{"example.com"}
	_, err := askTestLease(o.cfg.Dir, other, lower, io.Discard)
	require.EqualError(t, err, "the sandbox asks for 1GiB of memory, over the 512MiB of sandbox.max_memory of this host")

	large := testSettings()
	large.Memory = 2 << 30
	_, err = askTestLease(o.cfg.Dir, large, testLimits, io.Discard)
	require.EqualError(t, err, "the sandbox asks for 2GiB of memory, over the 1GiB of sandbox.max_memory of this host")

	assert.False(t, k.stopped(), "the idle sandbox was stopped")
	assert.Same(t, running, k.lastMachine(), "the sandbox started again")
}

// fixedLimits returns a function that returns lim.
func fixedLimits(lim storage.Limits) func() (storage.Limits, error) {
	return func() (storage.Limits, error) { return lim, nil }
}

// gib returns the share of the sandbox in dir with n GiB of memory.
func gib(dir string, n int64) storage.Share {
	return storage.Share{Dir: dir, CPUs: 1, Memory: n << 30}
}

// The owner whose turn is first asks the sandbox that a step used the
// longest ago to stop first, and then the next, until the share fits beside
// those that do not stop. A sandbox in use refuses.
func TestStopIdlest(t *testing.T) {
	host := tempDir(t)
	var mu sync.Mutex
	var asked []string
	var running []storage.Share
	for i, name := range []string{"newest", "new", "old"} {
		box := storage.Box{Dir: filepath.Join(host, name)}
		require.NoError(t, box.Make())
		useAt(t, box, time.Now().Add(-time.Duration(i)*time.Hour))
		running = append(running, gib(box.Dir, 1))
		listener, err := box.Listen()
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				var req ownerwire.Request
				_ = ownerwire.ReadFrame(conn, &req)
				mu.Lock()
				asked = append(asked, name)
				mu.Unlock()
				if name == "old" {
					_ = ownerwire.WriteFrame(conn, ownerwire.Reply{Stopped: &ownerwire.Stopped{InUse: "1 step runs in it"}})
				} else {
					_ = ownerwire.WriteFrame(conn, ownerwire.Reply{Stopping: true})
				}
				_ = conn.Close()
			}
		}()
	}

	stopping := map[string]bool{}
	stopIdlest(running, gib("need", 1), storage.Limits{MaxMemory: 3 << 30}, stopping)
	assert.Equal(t, map[string]bool{filepath.Join(host, "new"): true}, stopping)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"old", "new"}, asked)
}

// An owner that a step asked to stop after the step gave up on the answer,
// as while the owner was busy, keeps its sandbox: the step may have stopped
// another one meanwhile.
func TestStopAfterAskerLeft(t *testing.T) {
	host := tempDir(t)
	o := serveTestOwner(t, host, "web", imagetest.Add(t, storage.Host{Dir: host}.Images(), "a"))
	asker, conn := net.Pipe()
	require.NoError(t, asker.Close())

	handled := make(chan struct{})
	o.do(func() {
		o.stopFor(conn, &ownerwire.StopRequest{})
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
	o := serveTestOwner(t, host, "web", imagetest.Add(t, storage.Host{Dir: host}.Images(), "a"))
	conn, err := askTestLease(o.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	// Close returns once the owner released the lease.
	require.NoError(t, closeLease(conn))

	require.NoError(t, StopAndWait(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web"))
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
	dir := namedDir(t, host, name)
	writeBox(t, dir, "default", d, 0, time.Now())
	return serveOwner(t, host, dir, testLimits, &fakeKind{})
}

// serveOwner starts the owner of the named sandbox in dir of host, of the
// default namespace, with the limits lim until a lease brings others, and
// the kind k.
func serveOwner(t *testing.T, host, dir string, lim storage.Limits, k platform.Kind) *owner {
	t.Helper()
	return serveConfig(t, ownerwire.Config{
		Dir: dir, Host: host, Namespace: storage.Namespace{Name: "default"}, Name: filepath.Base(dir),
		Images: storage.Host{Dir: host}.Images(), Build: "test", Configured: configured(lim),
	}, k)
}

// serveConfig starts the owner of cfg with the kind k.
func serveConfig(t *testing.T, cfg ownerwire.Config, k platform.Kind) *owner {
	t.Helper()
	o, err := newOwner(cfg, k)
	require.NoError(t, err)
	o.log = log.New(io.Discard, "", 0)
	unlock := makeFolder(t, o.box)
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
func makeFolder(t *testing.T, box storage.Box) (unlock func()) {
	t.Helper()
	for {
		require.NoError(t, box.Make())
		unlock, err := box.TakeStart(t.Context())
		if errors.Is(err, storage.ErrFolderGone) {
			continue
		}
		require.NoError(t, err)
		return unlock
	}
}

// askTestLease asks the owner in dir for a lease with set and lim, and
// returns its connection once granted.
func askTestLease(dir string, set storage.Settings, lim storage.Limits, log io.Writer) (net.Conn, error) {
	conn, err := storage.Box{Dir: dir}.Dial()
	if err != nil {
		return nil, err
	}
	ask := ownerwire.Request{Lease: &ownerwire.LeaseRequest{Build: "test", Settings: set, Configured: configured(lim), Defaults: testDefaults}}
	return leaseOf(context.Background(), conn, ask, log, nil)
}

// errGone tells that the owner ended before it answered.
var errGone = errors.New("the owner ended")

// leaseOf sends ask over conn, as a step does, and returns conn once the
// owner granted the lease. It writes the notes of the owner to log, and
// calls onMake, if not nil, with the image of the sandbox that the owner
// makes. It returns errGone when the owner ended before it answered.
func leaseOf(ctx context.Context, conn net.Conn, ask ownerwire.Request, log io.Writer, onMake func(image string)) (net.Conn, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	gone := func() error {
		_ = conn.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errGone
	}
	if err := ownerwire.WriteFrame(conn, ask); err != nil {
		return nil, gone()
	}
	for {
		var rep ownerwire.Reply
		if err := ownerwire.ReadFrame(conn, &rep); err != nil {
			return nil, gone()
		}
		switch {
		case rep.Note != "":
			_, _ = fmt.Fprintln(log, rep.Note)
		case rep.Making != "":
			if onMake != nil {
				onMake(rep.Making)
			}
		case rep.Ready != nil:
			if !stop() {
				_ = conn.Close()
				return nil, ctx.Err()
			}
			return conn, nil
		default:
			_ = conn.Close()
			return nil, errors.New(rep.Error)
		}
	}
}

// closeLease ends the lease of conn, as a step does, and returns once the
// owner released it.
func closeLease(conn net.Conn) error {
	if half, ok := conn.(interface{ CloseWrite() error }); ok && half.CloseWrite() == nil {
		_ = conn.SetReadDeadline(time.Now().Add(ownerwire.RequestTimeout))
		_, _ = io.Copy(io.Discard, conn)
	}
	return conn.Close()
}

func testSettings() storage.Settings {
	return storage.Settings{Image: "test", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}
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
	refuse, failRecorded func(cfg platform.Config) error
}

func (k *fakeKind) Check() error                  { return nil }
func (k *fakeKind) OwnerCmd(string) *exec.Cmd     { return nil }
func (k *fakeKind) Build() (string, error)        { return "test", nil }
func (k *fakeKind) Verify(string) (string, error) { return "test", nil }

func (k *fakeKind) Start(ctx context.Context, cfg platform.Config) (platform.Machine, error) {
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
func (k *fakeKind) lastConfig() platform.Config {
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
	cfg                            platform.Config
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
