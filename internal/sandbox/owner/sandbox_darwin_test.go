// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner_test

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// What the cases of sandbox_test.go expect of the VM on a Mac.
var (
	// memoryKill is in the error of a command whose process the kernel of
	// the VM killed at the memory limit, and memoryEnd in that of a command
	// in a sandbox that Dagu ended at it.
	memoryKill = []string{"the sandbox ran out of memory at its limit of 256MiB, and its kernel killed a process of the command"}
	memoryEnd  = []string{"the sandbox ran out of memory at its limit of 256MiB, and files in memory hold it, which no kill frees, so Dagu ended the sandbox"}
	// readOnlyRefusal is in the error of a write to a read-only share,
	// which the helper refuses.
	readOnlyRefusal = "Permission denied"
	// afterOwnerKill is what a file holds after a kill of the owner, which
	// was "kept" at the last save and "changed" since: the disk of the VM is
	// as after a power loss, with the change if it reached the disk.
	afterOwnerKill = []string{"kept", "changed"}
	// setupAfterOwnerKill is how a setup that ran after the last save ends
	// after a kill of the owner: init wrote what the setup wrote to the disk
	// of the VM before its record, so it is done.
	setupAfterOwnerKill = guest.ErrSetupDone
	// keepsEndedShares is false: what a process holds open of a share fails
	// once the share ended, as the helper takes the folder away from the
	// VM.
	keepsEndedShares = false
)

// closeAndSave ends the lease of sb on the sandbox in dir, and waits until
// the idle sandbox saved its files: the owner then removes its record of
// what the kept files lack.
func closeAndSave(t *testing.T, sb *client.Sandbox, dir string) {
	t.Helper()
	require.FileExists(t, filepath.Join(dir, "unsaved"))
	require.NoError(t, sb.Close())
	eventually(t, time.Minute, func() bool {
		_, err := os.Stat(filepath.Join(dir, "unsaved"))
		return errors.Is(err, os.ErrNotExist)
	}, "the idle sandbox saved its files")
}

// awaitLimitEnd returns at once: the VM has no save at its memory limit
// that outlasts its processes, and the next command comes while init writes
// the disk and the VM powers off.
func awaitLimitEnd(*testing.T, string) {}

// hostShares returns how many files the host shares with the sandbox in
// dir: the folders of their links. The helper tells of no folder that it
// shares.
func hostShares(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "sandbox", "files"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	require.NoError(t, err)
	return len(entries)
}

// guestTests returns the build of these tests for Linux on arm64 beside
// this test binary, as a program that runs in the VM.
func guestTests(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	path := filepath.Join(filepath.Dir(exe), "sandbox-owner-linux-arm64.test")
	require.FileExists(t, path, "make sandbox-test builds it")
	return path
}

// The cases of the VM on a Mac alone.

// TestKillVM checks that a kill of the helper of the VM, or of the process
// that runs the VM, ends the sandbox and the command that ran in it, leaves
// no process of the VM, and that the next command starts the sandbox again
// with the files on its disk, and hears that they may lack changes.
func TestKillVM(t *testing.T) {
	requireHost(t)
	for name, processesOf := range map[string]func(string) []int{
		"helper": helperProcesses,
		"vm":     vmProcesses,
	} {
		t.Run(name, func(t *testing.T) {
			dir := namedDir("kill-" + name)
			req := named("kill-" + name)
			var log syncBuffer
			req.Log = &log
			sb := open(t, req)
			defer func() { _ = sb.Close() }()
			mustSh(t, sb, "echo written > /root/file && sync")
			done := startSh(t, sb, "echo started; exec sleep 1000")
			pids := processesOf(dir)
			require.Len(t, pids, 1)
			kill9(t, pids[0])
			assert.ErrorIs(t, <-done, guest.ErrEnded)
			eventually(t, 10*time.Second, func() bool { return len(sandboxProcesses(dir)) == 0 },
				"no process of the sandbox is left")
			assert.Equal(t, "written", mustSh(t, sb, "cat /root/file"))
			assert.Contains(t, log.String(), "which may lack changes that steps made to them: the sandbox ended")
		})
	}
}

// TestIdleSave checks that the save of an idle sandbox writes to the disk
// of the VM what the sandbox wrote: a kill of the VM after the save loses
// none of it, and the next step hears of no lost change.
func TestIdleSave(t *testing.T) {
	requireHost(t)
	req := named("idle-save")
	dir := namedDir("idle-save")
	sb := open(t, req)
	mustSh(t, sb, "echo saved > /root/file")
	// The kill comes right after the save, before the idle sandbox stops.
	pids := vmProcesses(dir)
	require.Len(t, pids, 1)
	closeAndSave(t, sb, dir)
	kill9(t, pids[0])
	eventually(t, 10*time.Second, func() bool { return len(sandboxProcesses(dir)) == 0 },
		"no process of the sandbox is left")

	var log syncBuffer
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "saved", mustSh(t, sb, "cat /root/file"))
	assert.NotContains(t, log.String(), "may lack changes")
}

// TestClock checks that the clock of the VM shows the time of the Mac when
// the VM starts, closer than the clock device of the VM, which counts whole
// seconds.
func TestClock(t *testing.T) {
	requireHost(t)
	req := named("clock")
	req.Sandbox.Image = busybox
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	before := time.Now()
	out := mustSh(t, sb, "adjtimex")
	after := time.Now()
	m := regexp.MustCompile(`time\.tv_sec:\s+(\d+)\s+time\.tv_usec:\s+(\d+)`).FindStringSubmatch(out)
	require.NotNil(t, m, out)
	sec, err := strconv.ParseInt(m[1], 10, 64)
	require.NoError(t, err)
	usec, err := strconv.ParseInt(m[2], 10, 64)
	require.NoError(t, err)
	now := time.Unix(sec, usec*1000)
	// Init leaves the clock as it is when it is off by less than 100ms.
	const tolerance = 200 * time.Millisecond
	assert.WithinRange(t, now, before.Add(-tolerance), after.Add(tolerance))
}

// TestKernelHelper checks that a program that the kernel starts, such as the
// one that takes a core dump, which root of the sandbox chooses, has only the
// capabilities of a command. With those of init, it could unmount what hides
// an excluded folder of the Mac.
func TestKernelHelper(t *testing.T) {
	requireHost(t)
	sb := open(t, named("kernel-helper"))
	defer func() { _ = sb.Close() }()
	command := mustSh(t, sb, "grep CapEff /proc/self/status")

	mustSh(t, sb, `
cat > /root/dump <<'EOF'
#!/bin/sh
grep CapEff /proc/self/status > /root/writing && mv /root/writing /root/capabilities
EOF
chmod +x /root/dump
echo '|/root/dump' > /proc/sys/kernel/core_pattern
sh -c 'kill -SEGV $$'
for _ in $(seq 100); do test -e /root/capabilities && break; sleep 0.1; done`)

	assert.Equal(t, command, mustSh(t, sb, "cat /root/capabilities"))
}

// TestHostSockets checks that a command cannot reach a process of the host
// through a shared folder, by a Unix socket or a named pipe, whether it was
// there when the folder was shared or came later. In the VM, a named pipe of
// the host is one of the VM, whose other end no process of the host holds.
func TestHostSockets(t *testing.T) {
	requireHost(t)
	program := guestTests(t)
	dir := t.TempDir()
	var reached atomic.Int32
	serveHost(t, filepath.Join(dir, "before.sock"), &reached)
	pipes := []*os.File{hostPipe(t, filepath.Join(dir, "before.fifo"))}

	sb := open(t, named("host-sockets"))
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "true", dir)
	serveHost(t, filepath.Join(dir, "after.sock"), &reached)
	pipes = append(pipes, hostPipe(t, filepath.Join(dir, "after.fifo")))

	for _, addr := range []string{"before.sock", "after.sock"} {
		out, err := sh(t, sb, program+" "+dialMode+" "+addr, dir, program)
		require.Error(t, err, out)
		assert.Contains(t, out, "dial unix "+addr+": connect: ", out)
	}
	assert.Zero(t, reached.Load(), "the host took a connection of the sandbox")

	out, err := sh(t, sb, "for p in before.fifo after.fifo; do timeout 1 cat $p; timeout 1 sh -c \"echo sandbox > $p\"; done", dir)
	require.Error(t, err)
	assert.NotContains(t, out, "host", "the command read what the host wrote")
	// A named pipe of macOS takes no deadline: what is in it reads at once.
	for _, pipe := range pipes {
		buf := make([]byte, 64)
		n, err := pipe.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, "host\n", string(buf[:n]), "%s is as the host left it", pipe.Name())
	}
}

// TestSharedFileFolder checks that a command can write a file that the VM
// shares, but not the folder through which the VM shares it: it can neither
// write past its disk there, nor leave what Dagu cannot remove, nor put
// another file in place of the shared one for a later command.
func TestSharedFileFolder(t *testing.T) {
	requireHost(t)
	work := t.TempDir()
	file := filepath.Join(t.TempDir(), "output")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	dir := namedDir("shared-file")
	sb := open(t, named("shared-file"))
	// The folder of the only file that the sandbox shares.
	const folder = "$(dirname /.dagu/shares/*/file)"
	for _, script := range []string{
		"dd if=/dev/zero of=" + folder + "/big bs=1M count=8",
		"mkdir " + folder + "/x",
		"chmod 000 " + folder,
		"rm " + folder + "/file",
		"mv " + folder + "/file " + folder + "/moved",
		"ln -s / " + folder + "/link",
	} {
		out, err := sh(t, sb, "echo written >> "+file+" && "+script, work, file)
		require.Error(t, err, script)
		assert.Contains(t, out, "Operation not permitted", script)
	}
	folders, err := filepath.Glob(filepath.Join(dir, "sandbox", "files", "*"))
	require.NoError(t, err)
	require.Len(t, folders, 1)
	entries, err := os.ReadDir(folders[0])
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "file", entries[0].Name())
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("written\n", 6), string(data))

	closeAndStop(t, sb, dir)
	assert.NoDirExists(t, filepath.Join(dir, "sandbox", "files"))
	sb = open(t, named("shared-file"))
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "echo again >> "+file, work, file)
	data, err = os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("written\n", 6)+"again\n", string(data))
}

// TestDamagedDisk checks that a sandbox whose disk lost its file system, or
// whose superblock is damaged, starts anew from its image, and that the log
// of the step says so.
func TestDamagedDisk(t *testing.T) {
	requireHost(t)
	for name, damage := range map[string]struct {
		at   int64
		data []byte
	}{
		"zeroed": {0, make([]byte, 4<<10)},
		// A reserved byte, which only the checksum of the superblock reads.
		"superblock": {1024 + 0x3f0, []byte{0xa5}},
	} {
		t.Run(name, func(t *testing.T) {
			req := named("damaged-" + name)
			sb := open(t, req)
			mustSh(t, sb, "echo kept > /root/file")
			closeAndStop(t, sb, namedDir(req.Sandbox.Name))
			writeDisk(t, req.Sandbox.Name, damage.at, damage.data)

			var log syncBuffer
			req.Log = &log
			sb = open(t, req)
			defer func() { _ = sb.Close() }()
			assert.Contains(t, log.String(), "discarded the kept files of the sandbox")
			assert.Equal(t, "new", mustSh(t, sb, "test -e /root/file || echo new"))
		})
	}
}

// TestUnmountableDisk checks that a sandbox whose file system the VM cannot
// mount fails the step with the reason, and keeps its disk for a later
// start.
func TestUnmountableDisk(t *testing.T) {
	requireHost(t)
	req := named("unmountable")
	sb := open(t, req)
	mustSh(t, sb, "echo kept > /root/file")
	closeAndStop(t, sb, namedDir("unmountable"))
	// The group descriptors follow the superblock, in the block after the
	// first one of the file system.
	superblock := readDisk(t, "unmountable", 1024, 1024)
	blockSize := int64(1024) << binary.LittleEndian.Uint32(superblock[0x18:])
	descriptors := (int64(binary.LittleEndian.Uint32(superblock[0x14:])) + 1) * blockSize
	saved := readDisk(t, "unmountable", descriptors, 64)
	writeDisk(t, "unmountable", descriptors, make([]byte, 64))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	_, err := client.Open(ctx, host, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "which stay for a later start")
	assert.Contains(t, err.Error(), "mount /dev/vdb on /disk: structure needs cleaning")

	writeDisk(t, "unmountable", descriptors, saved)
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"))
}

// TestKillOwnerRestart checks that a step right after a kill of the owner
// gets the sandbox with its files, also while the VM of the killed owner
// still has the disk.
func TestKillOwnerRestart(t *testing.T) {
	requireHost(t)
	req := named("kill-owner-restart")
	sb := open(t, req)
	mustSh(t, sb, "echo kept > /root/file && sync")
	owned := owners(namedDir("kill-owner-restart"))
	require.Len(t, owned, 1)
	kill9(t, owned[0])
	_ = sb.Close()

	next := open(t, req)
	defer func() { _ = next.Close() }()
	assert.Equal(t, "kept", mustSh(t, next, "cat /root/file"))
}

// readDisk returns n bytes at offset at of the disk of the stopped sandbox
// name.
func readDisk(t *testing.T, name string, at int64, n int) []byte {
	t.Helper()
	f, err := os.Open(filepath.Join(namedDir(name), "sandbox", "disk.img"))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	data := make([]byte, n)
	_, err = f.ReadAt(data, at)
	require.NoError(t, err)
	return data
}

// writeDisk writes data at offset at of the disk of the stopped sandbox
// name.
func writeDisk(t *testing.T, name string, at int64, data []byte) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(namedDir(name), "sandbox", "disk.img"), os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteAt(data, at)
	require.NoError(t, errors.Join(err, f.Close()))
}
