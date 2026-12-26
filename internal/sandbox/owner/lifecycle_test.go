// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	first, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	awaitState(t, host, "web", StateStopping)
	second, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.NoError(t, err)

	var stepLog, shellLog syncBuffer
	step := askAsync(t.Context(), o, &leaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, &stepLog)
	shell := askAsync(t.Context(), o, &leaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults, Shell: true}, &shellLog)
	awaitLog(t, &stepLog, "The sandbox saves its files and stops. The step waits until that is done.")
	awaitLog(t, &shellLog, "The sandbox saves its files and stops. The shell waits until that is done.")
	_, err = Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, ErrInUse)
	require.ErrorContains(t, err, "1 step waits for it, 1 shell waits for it")

	ctx, cancel := context.WithCancel(t.Context())
	var leftLog syncBuffer
	left := askAsync(ctx, o, &leaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, &leftLog)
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

	stop, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	awaitState(t, host, "web", StateStopping)
	del, err := Delete(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	_, err = Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, ErrNotFound)

	k.release()
	require.NoError(t, del.Wait(t.Context()))
	require.ErrorIs(t, stop.Wait(t.Context()), ErrNotFound)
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

	stop, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	k.lastMachine().fail(errors.New("the sandbox ended: exit status 1: out of memory\nkilled process 7"))
	err = stop.Wait(t.Context())
	require.ErrorContains(t, err, "the sandbox stopped, but Dagu could not save its files")
	require.ErrorContains(t, err, "out of memory\nkilled process 7")

	infos, err := List(t.Context(), Host{Dir: host})
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, StateStopped, infos[0].State)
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
	step := askAsync(ctx, o, &leaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, io.Discard)
	require.Eventually(t, func() bool { return doing(o, starting) }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.ErrorIs(t, receive(t, step), context.Canceled)
	require.Eventually(t, func() bool { return queued(o) == 0 }, 5*time.Second, 10*time.Millisecond)

	stop, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.NoError(t, err)
	awaitState(t, host, "web", StateStopping)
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

	stop, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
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
	step := askAsync(t.Context(), o, &leaseRequest{Build: "test", Settings: testSettings(), Configured: configured(testLimits), Defaults: testDefaults}, io.Discard)
	require.Eventually(t, func() bool { return doing(o, starting) }, 5*time.Second, 10*time.Millisecond)

	_, err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, ErrInUse)
	require.ErrorContains(t, err, "1 step waits for it")

	require.True(t, o.do(o.terminate))
	receive(t, o.ended)
	require.ErrorIs(t, receive(t, step), errGone)
}

// The end of the run of a sandbox deletes it at once, also while its owner
// saves and stops it.
func TestRunEndWhileStopping(t *testing.T) {
	host := tempDir(t)
	run := filepath.Join(host, runsDir, "run")
	require.NoError(t, holdRun(t.Context(), Host{Dir: host}, run, io.Discard))
	t.Cleanup(func() { _ = releaseRun(run) })
	box := filepath.Join(run, "box")
	writeBox(t, box, "", addImage(t, host, "a"), 0, time.Now())
	k := &fakeKind{holdStop: make(chan struct{})}
	o := serveConfig(t, ownerConfig{
		Dir: box, Host: host, Namespace: Namespace{Name: "default"}, Images: filepath.Join(host, imagesDir),
		RunLock: filepath.Join(run, runLockFile), Build: "test", Configured: configured(testLimits),
	}, k)
	t.Cleanup(k.release)
	idleAfterUse(t, o)
	require.NoError(t, evict(box))

	require.NoError(t, releaseRun(run))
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
	k := &fakeKind{refuse: func(cfg machineConfig) error {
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
	require.NoError(t, (&Sandbox{lease: conn}).Close())

	_, err = askTestLease(o.cfg.Dir, small, testLimits, io.Discard)
	require.ErrorContains(t, err, "the disk does not shrink")
	assert.Equal(t, large, *readRecord(t, o.cfg.Dir).Settings)

	shell := askAsync(t.Context(), o, &leaseRequest{Build: "test", Settings: small, Configured: configured(testLimits), Defaults: testDefaults, Shell: true}, io.Discard)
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
	k := &fakeKind{failRecorded: func(cfg machineConfig) error {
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

	shell := askAsync(t.Context(), o, &leaseRequest{Build: "test", Settings: large, Configured: configured(testLimits), Defaults: testDefaults, Shell: true}, io.Discard)
	require.NoError(t, receive(t, shell))
	assert.Equal(t, testSettings().Disk, k.lastConfig().Disk)
}

// A new sandbox whose first start fails records no settings: the next step
// starts it with its own.
func TestFailedFirstStart(t *testing.T) {
	host := tempDir(t)
	failing := testSettings()
	failing.Memory = 2 << 30
	k := &fakeKind{refuse: func(cfg machineConfig) error {
		if cfg.Memory == failing.Memory {
			return errors.New("no memory")
		}
		return nil
	}}
	dir := filepath.Join(host, namedDir, "default", "web")
	writeBox(t, dir, "default", addImage(t, host, "a"), 0, time.Now())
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

// serveKindOwner starts the owner of the named sandbox name of host, made
// from an image of its own, with the kind k, which releases what it holds
// before the owner ends.
func serveKindOwner(t *testing.T, host, name string, k *fakeKind) *owner {
	t.Helper()
	dir := filepath.Join(host, namedDir, "default", name)
	writeBox(t, dir, "default", addImage(t, host, name), 0, time.Now())
	o := serveConfig(t, ownerConfig{
		Dir: dir, Host: host, Namespace: Namespace{Name: "default"}, Name: name,
		Images: filepath.Join(host, imagesDir), Build: "test", Configured: configured(testLimits),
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
	require.NoError(t, (&Sandbox{lease: conn}).Close())
}

// askAsync asks the owner o for the lease req with ctx, and sends how that
// ended, closing a granted lease.
func askAsync(ctx context.Context, o *owner, req *leaseRequest, log io.Writer) <-chan error {
	asked := make(chan error, 1)
	go func() {
		conn, err := dial(o.cfg.Dir)
		if err != nil {
			asked <- err
			return
		}
		box, err := askLease(ctx, conn, request{Lease: req}, log, nil)
		if err == nil {
			err = box.lease.Close()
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
func awaitState(t *testing.T, host, name string, state State) {
	t.Helper()
	require.Eventually(t, func() bool {
		infos, err := List(t.Context(), Host{Dir: host})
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
func readRecord(t *testing.T, dir string) record {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, settingsFile))
	require.NoError(t, err)
	var r record
	require.NoError(t, json.Unmarshal(data, &r))
	return r
}

// writeRecordFile writes r as the record of the sandbox in dir.
func writeRecordFile(t *testing.T, dir string, r record) {
	t.Helper()
	data, err := json.Marshal(r)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), data, fileMode))
}
