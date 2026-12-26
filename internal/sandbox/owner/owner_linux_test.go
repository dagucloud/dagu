// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// TestOwnerDir checks that the owner, which outlives the process of the
// step that started it, does not hold the working directory of that
// process.
func TestOwnerDir(t *testing.T) {
	requireHost(t)
	t.Chdir(t.TempDir())
	sb := open(t, named("owner-dir"))
	defer func() { _ = sb.Close() }()
	owned := owners(namedDir("owner-dir"))
	require.Len(t, owned, 1)
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(owned[0]) + "/cwd")
	require.NoError(t, err)
	assert.Equal(t, "/", cwd)
}

// TestStepsInRow checks that steps that use a sandbox one after another
// cause no save, and that the sandbox is saved once it stays idle.
func TestStepsInRow(t *testing.T) {
	requireHost(t)
	req := named("row")
	dir := namedDir("row")
	sb := open(t, req)
	began := watchSaves(t, dir)
	for i := range 3 {
		mustSh(t, sb, "echo "+strconv.Itoa(i)+" > /root/file")
		require.NoError(t, sb.Close())
		sb = open(t, req)
	}
	assert.False(t, began(), "a step that followed another one caused a save")
	closeAndSave(t, sb, dir)
}

// TestRunNotSaved checks that neither the steps of a DAG run nor its end
// save the sandbox of the run, which the end deletes.
func TestRunNotSaved(t *testing.T) {
	requireHost(t)
	fresh := host
	fresh.Dir = filepath.Join(host.Dir, "run-not-saved")
	req := named("")
	req.Run, req.Attempt = ir.DAGRunRef{Name: "dag", ID: "run-1"}, "attempt-1"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := client.Open(ctx, fresh, req)
	require.NoError(t, err)
	boxes, err := filepath.Glob(filepath.Join(fresh.Dir, "runs", "*", "*", "sandbox"))
	require.NoError(t, err)
	require.Len(t, boxes, 1)
	began := watchSaves(t, filepath.Dir(boxes[0]))
	mustSh(t, sb, "echo one > /root/file")
	require.NoError(t, sb.Close())
	sb, err = client.Open(ctx, fresh, req)
	require.NoError(t, err)
	mustSh(t, sb, "echo two > /root/file")
	require.NoError(t, sb.Close())
	require.NoError(t, storage.EndRun(ctx, fresh, req.Namespace, req.Run, req.Attempt))
	assert.False(t, began(), "the sandbox of the run was saved")
}

// TestStepDuringSave checks that a step that asks for the sandbox while
// Dagu saves it gets it before the save ends, and that the save holds the
// files of the idle sandbox.
func TestStepDuringSave(t *testing.T) {
	requireHost(t)
	req := named("during-save")
	dir := namedDir("during-save")
	sb := open(t, req)
	mustSh(t, sb, "echo idle > /root/file")
	saveHeld := holdNextSave(t, dir)
	require.NoError(t, sb.Close())
	endSave := saveHeld()
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "idle", mustSh(t, sb, "cat /root/file"))
	assert.Empty(t, lastSave(dir), "the step ran before the save ended")
	endSave()
	eventually(t, time.Minute, func() bool { return lastSave(dir) != "" }, "the save ended")

	// While the step uses the sandbox, nothing saves it again, so the next
	// step after a kill of the owner gets the files of that save.
	owned := owners(dir)
	require.Len(t, owned, 1)
	kill9(t, owned[0])
	var log syncBuffer
	req.Log = &log
	next := open(t, req)
	defer func() { _ = next.Close() }()
	assert.Contains(t, log.String(), "The sandbox has the files that it kept")
	assert.NotContains(t, log.String(), "discarded the kept files")
	assert.Equal(t, "idle", mustSh(t, next, "cat /root/file"))
}

// TestLimitDuringSave checks that a sandbox that ends at its memory limit
// while Dagu saves it keeps what a step wrote during that save, after runsc
// wrote it.
func TestLimitDuringSave(t *testing.T) {
	requireHost(t)
	req := named("limit-during-save")
	req.Sandbox.Memory = 256 << 20
	dir := namedDir("limit-during-save")
	sb := open(t, req)
	mustSh(t, sb, "echo idle > /root/idle")
	saveHeld := holdNextSave(t, dir)
	require.NoError(t, sb.Close())
	endSave := saveHeld()
	sb = open(t, req)
	mustSh(t, sb, "echo kept > /root/file")
	require.NoError(t, sb.Close())
	sb = open(t, req)
	// The step ends once the save ended, which waits for the sandbox to end.
	go func() {
		defer endSave()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if len(sandboxProcesses(dir)) == 0 {
				return
			}
		}
	}()
	// Writers that grow at once reach twice the limit before a kill, which
	// ends the sandbox at once.
	out, err := fillMemory(t, sb, 4, 200)
	require.ErrorContains(t, err, "Dagu ended it", out)
	require.NoError(t, sb.Close())

	var log syncBuffer
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "kept idle "+noSharedMemory,
		mustSh(t, sb, "echo $(cat /root/file /root/idle) "+sharedMemory))
	assert.NotContains(t, log.String(), "may lack changes")
}

// TestTerm checks that SIGTERM to the owner saves and stops the sandbox: a
// command that runs in it fails as in a sandbox that ends, and the next
// step finds the files.
func TestTerm(t *testing.T) {
	requireHost(t)
	req := named("term")
	dir := namedDir("term")
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "echo kept > /root/file")
	done := startSh(t, sb, "echo started; exec sleep 1005")
	owned := owners(dir)
	require.Len(t, owned, 1)
	require.NoError(t, syscall.Kill(owned[0], syscall.SIGTERM))
	assert.ErrorIs(t, <-done, guest.ErrEnded)
	eventually(t, time.Minute, func() bool { return len(owners(dir)) == 0 }, "the owner ended")
	assert.Empty(t, sandboxProcesses(dir), "no process of the sandbox is left")

	next := open(t, req)
	defer func() { _ = next.Close() }()
	assert.Equal(t, "kept", mustSh(t, next, "cat /root/file"))
}

// TestUnremovedSave checks that a save that Dagu cannot remove fails
// neither the save after it nor the next start: the next step hears of no
// lost files, and the log of the owner names the save.
func TestUnremovedSave(t *testing.T) {
	requireHost(t)
	group := otherGroup(t)
	req := named("unremoved")
	dir := namedDir("unremoved")
	sb := open(t, req)
	mustSh(t, sb, "echo first > /root/file")
	closeAndSave(t, sb, dir)

	// The owner is root in a user namespace that maps only the user and the
	// group of Dagu, so it cannot write in a folder of another group.
	old, err := filepath.EvalSymlinks(filepath.Join(dir, "sandbox", "saved"))
	require.NoError(t, err)
	require.NoError(t, os.Chown(old, -1, group))
	require.NoError(t, os.Chmod(old, 0o500))
	t.Cleanup(func() { _ = os.Chmod(old, 0o700) })
	sb = open(t, req)
	mustSh(t, sb, "echo second > /root/file")
	require.NoError(t, sb.Close())
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(dir)) == 0 },
		"the owner of an idle sandbox ended")

	var log syncBuffer
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.NotContains(t, log.String(), "may lack changes")
	assert.Equal(t, "second", mustSh(t, sb, "cat /root/file"))
	data, err := os.ReadFile(filepath.Join(dir, "owner.log"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "remove an old save: ", "the start logs the save that it cannot remove")
}

// TestSaveAfterFailedSave checks that a save during which a step began
// replaces the reason of an earlier failed save: after a kill of the
// owner, the next step hears that the sandbox ended before Dagu saved its
// files, not that a save failed.
func TestSaveAfterFailedSave(t *testing.T) {
	requireHost(t)
	req := named("save-after-failed")
	dir := namedDir("save-after-failed")
	sb := open(t, req)
	// A file in place of the folder of saves fails the save of the idle
	// sandbox.
	saves := filepath.Join(dir, "sandbox", "saves")
	require.NoError(t, os.Rename(saves, saves+".away"))
	require.NoError(t, os.WriteFile(saves, nil, 0o600))
	require.NoError(t, sb.Close())
	eventually(t, time.Minute, func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "owner.log"))
		return bytes.Contains(data, []byte("save the files of the sandbox"))
	}, "the save of the idle sandbox failed")
	require.NoError(t, os.Remove(saves))
	require.NoError(t, os.Rename(saves+".away", saves))

	// The owner did not stop yet. A large file makes the next save last
	// long enough for a step to begin during it.
	sb = open(t, req)
	began := watchSaves(t, dir)
	mustSh(t, sb, "head -c 209715200 /dev/urandom > /root/big")
	require.NoError(t, sb.Close())
	eventually(t, time.Minute, began, "a save of the idle sandbox began")
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	require.Empty(t, lastSave(dir), "the step began after the save ended")
	// The owner records the reason only after the save is in place.
	eventually(t, time.Minute, func() bool {
		why, _ := os.ReadFile(filepath.Join(dir, "unsaved"))
		return string(why) == "the sandbox ended before Dagu saved them"
	}, "the owner replaced the reason of the failed save")
	require.NotEmpty(t, lastSave(dir), "the save ended")

	owned := owners(dir)
	require.Len(t, owned, 1)
	kill9(t, owned[0])
	var log syncBuffer
	req.Log = &log
	next := open(t, req)
	defer func() { _ = next.Close() }()
	assert.Contains(t, log.String(), "may lack changes that steps made to them: the sandbox ended before Dagu saved them")
}

// otherGroup returns a group of this process other than its primary group,
// or skips the test without one; docker run adds one with --group-add.
func otherGroup(t *testing.T) int {
	t.Helper()
	groups, err := os.Getgroups()
	require.NoError(t, err)
	for _, g := range groups {
		if g != os.Getgid() {
			return g
		}
	}
	t.Skip("the test needs a supplementary group")
	return 0
}

// watchSaves returns a function that tells whether a save of the sandbox in
// dir began since watchSaves returned. Each save works in a new folder in
// saves.
func watchSaves(t *testing.T, dir string) func() bool {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })
	_, err = unix.InotifyAddWatch(fd, filepath.Join(dir, "sandbox", "saves"), unix.IN_CREATE)
	require.NoError(t, err)
	began := false
	buf := make([]byte, 64<<10)
	return func() bool {
		for {
			n, err := unix.Read(fd, buf)
			if errors.Is(err, unix.EAGAIN) {
				return began
			}
			require.NoError(t, err)
			// The end of the watch sends an event too.
			for r := bytes.NewReader(buf[:n]); r.Len() > 0; {
				var e unix.InotifyEvent
				require.NoError(t, binary.Read(r, binary.NativeEndian, &e))
				_, err := r.Seek(int64(e.Len), io.SeekCurrent)
				require.NoError(t, err)
				began = began || e.Mask&unix.IN_CREATE != 0
			}
		}
	}
}

// holdNextSave keeps the next save of the sandbox in dir from its end. The
// returned wait returns once runsc wrote that save, with the function that
// lets it end. A file in the folder of the save, on which the test holds a
// lease, does it: the owner opens each file of a save once runsc ended, and
// the kernel lets it wait for the lease, for up to
// /proc/sys/fs/lease-break-time. The file is there as soon as the folder
// is, long before runsc, which the owner starts after it, wrote the save.
func holdNextSave(t *testing.T, dir string) (wait func() (endSave func())) {
	t.Helper()
	saves := filepath.Join(dir, "sandbox", "saves")
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	require.NoError(t, err)
	events := os.NewFile(uintptr(fd), "inotify")
	t.Cleanup(func() { _ = events.Close() })
	_, err = unix.InotifyAddWatch(fd, saves, unix.IN_CREATE)
	require.NoError(t, err)
	var held *os.File
	done := make(chan error, 1)
	go func() {
		var err error
		held, err = holdSave(events, saves)
		done <- err
	}()
	return func() func() {
		t.Helper()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(time.Minute):
			t.Fatal("no save of the sandbox began")
		}
		endSave := sync.OnceFunc(func() { _ = held.Close() })
		t.Cleanup(endSave)
		// The kernel tells the holder of a lease what an open waits for.
		eventually(t, time.Minute, func() bool {
			lease, err := unix.FcntlInt(held.Fd(), unix.F_GETLEASE, 0)
			require.NoError(t, err)
			return lease != unix.F_WRLCK
		}, "runsc wrote the save")
		return endSave
	}
}

// holdSave waits for the first folder that events, an inotify that watches
// the folder saves, tells of, and returns a file in it with a lease.
func holdSave(events *os.File, saves string) (*os.File, error) {
	buf := make([]byte, unix.SizeofInotifyEvent+unix.NAME_MAX+1)
	if _, err := events.Read(buf); err != nil {
		return nil, err
	}
	var e unix.InotifyEvent
	if err := binary.Read(bytes.NewReader(buf), binary.NativeEndian, &e); err != nil {
		return nil, err
	}
	name := buf[unix.SizeofInotifyEvent:][:e.Len]
	f, err := os.Create(filepath.Join(saves, string(bytes.TrimRight(name, "\x00")), "held-by-test"))
	if err != nil {
		return nil, err
	}
	_, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK)
	return f, err
}

// lastSave returns the folder of the last save of the sandbox in dir, or
// "" if it has none.
func lastSave(dir string) string {
	target, _ := os.Readlink(filepath.Join(dir, "sandbox", "saved"))
	return target
}
