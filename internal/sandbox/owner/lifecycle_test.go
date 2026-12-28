// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image/imagetest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v3/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
)

// While the owner saves and stops a sandbox for a person, it answers: the
// list shows the sandbox stopping, a step and a shell that ask hear why
// they wait, a step that gives up is gone at once, and a second stop joins
// the first, while a stop that comes once a step waits fails. Once the
// save ended, both stops hear it, and the step that waits asks the next
// owner.
func TestAnswersWhileStopping(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{holdStop: make(chan struct{})}
	o := serveKindOwner(t, host, "web", k)
	idleAfterUse(t, o)

	first, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	awaitState(t, host, "web", storage.StateStopping)
	second, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)

	var stepLog, shellLog syncBuffer
	step := askAsync(t.Context(), o, &ownerwire.LeaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, &stepLog)
	shell := askAsync(t.Context(), o, &ownerwire.LeaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults, Shell: true}, &shellLog)
	awaitLog(t, &stepLog, "The sandbox saves its files and stops. The step waits until that is done.")
	awaitLog(t, &shellLog, "The sandbox saves its files and stops. The shell waits until that is done.")
	_, err = client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, client.ErrInUse)
	require.ErrorContains(t, err, "1 step waits for it, 1 shell waits for it")

	ctx, cancel := context.WithCancel(t.Context())
	var leftLog syncBuffer
	left := askAsync(ctx, o, &ownerwire.LeaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, &leftLog)
	awaitLog(t, &leftLog, "The step waits until that is done.")
	cancel()
	require.ErrorIs(t, receive(t, left), context.Canceled)
	require.Eventually(t, func() bool { return queued(o) == 2 }, 5*time.Second, 10*time.Millisecond,
		"the owner released the step that gave up")

	waitCtx, stopWait := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stopWait()
	require.ErrorIs(t, first.Wait(waitCtx), context.DeadlineExceeded, "the sandbox still stops")

	k.release()
	require.NoError(t, first.Wait(t.Context()))
	require.NoError(t, second.Wait(t.Context()))
	assert.True(t, k.stopped(), "the sandbox was saved and stopped")
	require.ErrorIs(t, receive(t, step), errGone)
	require.ErrorIs(t, receive(t, shell), errGone)
}

// A deletion that comes while the owner saves and stops the sandbox kills
// it rather than wait for the save, and deletes its files. The stop that
// it takes the place of, and one that comes meanwhile, find no sandbox.
func TestDeleteWhileStopping(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{holdStop: make(chan struct{}), holdKilled: make(chan struct{})}
	o := serveKindOwner(t, host, "web", k)
	idleAfterUse(t, o)

	stop, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	awaitState(t, host, "web", storage.StateStopping)
	del, err := client.Delete(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	_, err = client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, storage.ErrNotFound)

	k.release()
	require.NoError(t, del.Wait(t.Context()))
	require.ErrorIs(t, stop.Wait(t.Context()), storage.ErrNotFound)
	assert.False(t, k.stopped(), "the sandbox was killed, not saved")
	assert.NoDirExists(t, o.cfg.Dir)
}

// A sandbox that ends by itself while its owner saves it, once the owner
// agreed to stop it, fails the stop: the files that it keeps may lack
// changes. The list says why in the first line of the error, which quotes
// what the sandbox printed last.
func TestEndedBeforeStop(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{holdSave: make(chan struct{})}
	o := serveKindOwner(t, host, "web", k)
	idleAfterUse(t, o)
	require.Eventually(t, func() bool { return doing(o, saving) }, 5*time.Second, 10*time.Millisecond)

	stop, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	k.lastMachine().fail(errors.New("the sandbox ended: exit status 1: out of memory\nkilled process 7"))
	err = stop.Wait(t.Context())
	require.ErrorContains(t, err, "the sandbox stopped, but Dagu could not save its files")
	require.ErrorContains(t, err, "out of memory\nkilled process 7")

	infos, err := storage.List(t.Context(), storage.Host{Dir: host})
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, storage.StateStopped, infos[0].State)
	assert.Equal(t, "the sandbox ended: exit status 1: out of memory", infos[0].Unsaved)
}

// A stop that the owner agreed to while the sandbox starts, once the step
// that started it gave up, shows the sandbox stopping: it starts, and then
// saves and stops.
func TestStopWhileStarting(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{holdStart: make(chan struct{})}
	o := serveKindOwner(t, host, "web", k)
	ctx, cancel := context.WithCancel(t.Context())
	step := askAsync(ctx, o, &ownerwire.LeaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, io.Discard)
	require.Eventually(t, func() bool { return doing(o, starting) }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.ErrorIs(t, receive(t, step), context.Canceled)
	require.Eventually(t, func() bool { return queued(o) == 0 }, 5*time.Second, 10*time.Millisecond)

	stop, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	awaitState(t, host, "web", storage.StateStopping)
	k.release()
	require.NoError(t, stop.Wait(t.Context()))
	assert.True(t, k.stopped(), "the sandbox was saved and stopped")
}

// SIGTERM during a stop waits until the save ended: the owner ends only
// then.
func TestTermWhileStopping(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{holdStop: make(chan struct{})}
	o := serveKindOwner(t, host, "web", k)
	idleAfterUse(t, o)

	stop, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	require.True(t, o.do(o.terminate))
	select {
	case <-o.ended:
		t.Fatal("the owner ended before the save")
	case <-time.After(50 * time.Millisecond):
	}
	k.release()
	require.NoError(t, stop.Wait(t.Context()))
	receive(t, o.ended)
	assert.True(t, k.stopped(), "the sandbox was saved and stopped")
}

// While a sandbox starts, its owner answers: a stop of a person hears that
// a step waits for it. SIGTERM ends the start at once, and the owner; the
// step asks the next owner.
func TestAnswersWhileStarting(t *testing.T) {
	host := tempDir(t)
	k := &fakeKind{holdStart: make(chan struct{})}
	o := serveKindOwner(t, host, "web", k)
	step := askAsync(t.Context(), o, &ownerwire.LeaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, io.Discard)
	require.Eventually(t, func() bool { return doing(o, starting) }, 5*time.Second, 10*time.Millisecond)

	_, err := client.Stop(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, client.ErrInUse)
	require.ErrorContains(t, err, "1 step waits for it")

	require.True(t, o.do(o.terminate))
	receive(t, o.ended)
	require.ErrorIs(t, receive(t, step), errGone)
}

// The end of the run of a sandbox deletes it at once, also while its owner
// saves and stops it.
func TestRunEndWhileStopping(t *testing.T) {
	host := storage.Host{Dir: tempDir(t)}
	run := filepath.Join(host.Dir, "runs", "run")
	box := storage.Box{Dir: filepath.Join(run, "box")}
	require.NoError(t, box.Make())
	// The test holds the lock of the run itself: storage.EndRun would remove
	// the folder that only the owner may remove here.
	runLock := sandbox.NewLock(filepath.Join(run, "run.lock"))
	require.NoError(t, runLock.RLock())
	t.Cleanup(func() { _ = runLock.Unlock() })
	writeBox(t, box.Dir, "", imagetest.Add(t, host.Images(), "a"), 0, time.Now())
	k := &fakeKind{holdStop: make(chan struct{})}
	o := serveConfig(t, ownerwire.Config{
		Dir: box.Dir, Host: host.Dir, Namespace: storage.Namespace{Name: "default"}, Images: host.Images(),
		RunLock: runLock.Path(), Build: "test", Configured: configured(testLimits),
	}, k)
	t.Cleanup(k.release)
	idleAfterUse(t, o)
	require.NoError(t, evict(box.Dir))

	require.NoError(t, runLock.Unlock())
	receive(t, o.ended)
	assert.False(t, k.stopped(), "the sandbox was killed, not saved")
	assert.NoDirExists(t, run)
}

// A start with settings that do not start leaves the record as it was: a
// shell that follows starts the sandbox with the settings of its last
// start.
func TestFailedStartKeepsSettings(t *testing.T) {
	host := tempDir(t)
	small := testSettings()
	small.Disk = 2 << 30
	k := &fakeKind{refuse: func(cfg platform.Config) error {
		if cfg.Disk == small.Disk {
			return errors.New("the disk does not shrink")
		}
		return nil
	}}
	o := serveKindOwner(t, host, "web", k)
	large := testSettings()
	large.Disk = 4 << 30
	conn, err := askTestLease(o.cfg.Dir, large, testLimits, io.Discard)
	require.NoError(t, err)
	require.NoError(t, closeLease(conn))

	_, err = askTestLease(o.cfg.Dir, small, testLimits, io.Discard)
	require.ErrorContains(t, err, "the disk does not shrink")
	assert.Equal(t, large, *readRecord(t, o.cfg.Dir).Settings)

	shell := askAsync(t.Context(), o, &ownerwire.LeaseRequest{Build: "test", Settings: small, Configured: configured(testLimits), Defaults: testDefaults, Shell: true}, io.Discard)
	require.NoError(t, receive(t, shell))
	assert.Equal(t, large.Disk, k.lastConfig().Disk)
}

// A start that fails once it recorded its settings, as when a grown disk
// does not take the place of the old one, records those of the last start
// again: a shell that follows starts the sandbox with them.
func TestFailedStartAfterRecord(t *testing.T) {
	host := tempDir(t)
	large := testSettings()
	large.Disk = 4 << 30
	k := &fakeKind{failRecorded: func(cfg platform.Config) error {
		if cfg.Disk == large.Disk {
			return errors.New("the grown disk did not take the place of the old one")
		}
		return nil
	}}
	o := serveKindOwner(t, host, "web", k)
	idleAfterUse(t, o)

	_, err := askTestLease(o.cfg.Dir, large, testLimits, io.Discard)
	require.ErrorContains(t, err, "the grown disk did not take the place of the old one")
	assert.Equal(t, testSettings(), *readRecord(t, o.cfg.Dir).Settings)

	shell := askAsync(t.Context(), o, &ownerwire.LeaseRequest{Build: "test", Settings: large, Configured: configured(testLimits), Defaults: testDefaults, Shell: true}, io.Discard)
	require.NoError(t, receive(t, shell))
	assert.Equal(t, testSettings().Disk, k.lastConfig().Disk)
}

// A new sandbox whose first start fails records no settings: the next step
// starts it with its own.
func TestFailedFirstStart(t *testing.T) {
	host := tempDir(t)
	failing := testSettings()
	failing.Memory = 2 << 30
	k := &fakeKind{refuse: func(cfg platform.Config) error {
		if cfg.Memory == failing.Memory {
			return errors.New("no memory")
		}
		return nil
	}}
	dir := namedDir(t, host, "web")
	writeBox(t, dir, "default", imagetest.Add(t, storage.Host{Dir: host}.Images(), "a"), 0, time.Now())
	r := readRecord(t, dir)
	r.Settings = nil
	writeRecordFile(t, dir, r)
	o := serveOwner(t, host, dir, testLimits, k)
	lim := testLimits
	lim.MaxMemory = failing.Memory

	_, err := askTestLease(o.cfg.Dir, failing, lim, io.Discard)
	require.ErrorContains(t, err, "no memory")
	assert.Nil(t, readRecord(t, o.cfg.Dir).Settings)
	conn, err := askTestLease(o.cfg.Dir, testSettings(), lim, io.Discard)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.Equal(t, testSettings(), *readRecord(t, o.cfg.Dir).Settings)
}

// The owner of a sandbox removes its record first as it deletes it, so
// that a sandbox whose files it cannot all remove is no longer listed. The
// Ending of the deletion tells why.
func TestFailedDeleteUnlisted(t *testing.T) {
	host := tempDir(t)
	o := serveKindOwner(t, host, "web", &fakeKind{})
	idleAfterUse(t, o)
	holdFiles(t, host, o.box.Files())

	deletion, err := client.Delete(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	require.ErrorContains(t, deletion.Wait(t.Context()), "delete the files of the sandbox")
	infos, err := storage.List(t.Context(), storage.Host{Dir: host})
	require.NoError(t, err)
	assert.Empty(t, infos)
}

// holdFiles puts a file in dir that no removal of dir can remove until the
// test ends, when it makes every folder of host writable again.
func holdFiles(t *testing.T, host, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root removes the files of a folder that it may not write")
	}
	locked := filepath.Join(dir, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "file"), nil, 0o600))
	require.NoError(t, os.Chmod(locked, 0o500))
	t.Cleanup(func() {
		_ = filepath.WalkDir(host, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
}

// serveKindOwner starts the owner of the named sandbox name of host, made
// from an image of its own, with the kind k, which releases what it holds
// before the owner ends.
func serveKindOwner(t *testing.T, host, name string, k *fakeKind) *owner {
	t.Helper()
	dir := namedDir(t, host, name)
	writeBox(t, dir, "default", imagetest.Add(t, storage.Host{Dir: host}.Images(), name), 0, time.Now())
	o := serveConfig(t, ownerwire.Config{
		Dir: dir, Host: host, Namespace: storage.Namespace{Name: "default"}, Name: name,
		Images: storage.Host{Dir: host}.Images(), Build: "test", Configured: configured(testLimits),
	}, k)
	t.Cleanup(k.release)
	return o
}

// idleAfterUse starts the sandbox of o for a step, which then ends its use.
func idleAfterUse(t *testing.T, o *owner) {
	t.Helper()
	conn, err := askTestLease(o.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	// Close returns once the owner released the lease.
	require.NoError(t, closeLease(conn))
}

// askAsync asks the owner o for the lease req with ctx, and sends how that
// ended, closing a granted lease.
func askAsync(ctx context.Context, o *owner, req *ownerwire.LeaseRequest, log io.Writer) <-chan error {
	asked := make(chan error, 1)
	go func() {
		conn, err := storage.Box{Dir: o.cfg.Dir}.Dial()
		if err != nil {
			asked <- err
			return
		}
		lease, err := leaseOf(ctx, conn, ownerwire.Request{Lease: req}, log, nil)
		if err == nil {
			err = lease.Close()
		}
		asked <- err
	}()
	return asked
}

// queued returns how many leases wait in the queue of o.
func queued(o *owner) int {
	n := make(chan int, 1)
	o.do(func() { n <- len(o.queue) })
	return <-n
}

// doing reports whether the task of o is what.
func doing(o *owner, what taskKind) bool {
	is := make(chan bool, 1)
	o.do(func() { is <- o.task != nil && o.task.what == what })
	return <-is
}

// awaitState waits until List shows the named sandbox name of host in
// state.
func awaitState(t *testing.T, host, name string, state storage.State) {
	t.Helper()
	require.Eventually(t, func() bool {
		infos, err := storage.List(t.Context(), storage.Host{Dir: host})
		require.NoError(t, err)
		for _, info := range infos {
			if info.Name == name {
				return info.State == state
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the sandbox %s is %s", name, state)
}

// readRecord reads the record of the sandbox in dir.
func readRecord(t *testing.T, dir string) storage.Record {
	t.Helper()
	r, err := storage.Box{Dir: dir}.Record()
	require.NoError(t, err)
	require.NotNil(t, r)
	return *r
}

// writeRecordFile writes r as the record of the sandbox in dir.
func writeRecordFile(t *testing.T, dir string, r storage.Record) {
	t.Helper()
	require.NoError(t, storage.Box{Dir: dir}.SetRecord(&r))
}
