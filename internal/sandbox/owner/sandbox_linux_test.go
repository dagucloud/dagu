// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// What the cases of sandbox_test.go expect of gVisor.
var (
	// memoryKill is in the error of a command whose process Dagu killed at
	// the memory limit, and memoryEnd in that of a command in a sandbox that
	// Dagu ended at it.
	memoryKill = []string{"over its limit of 256MiB", "killed its largest process"}
	memoryEnd  = []string{"over its limit of 256MiB"}
	// readOnlyRefusal is in the error of a write to a read-only share,
	// which is a read-only mount.
	readOnlyRefusal = "Read-only file system"
	// afterOwnerKill is what a file holds after a kill of the owner, which
	// was "kept" at the last save and "changed" since: gVisor restores the
	// last save.
	afterOwnerKill = []string{"kept"}
	// setupAfterOwnerKill is how a setup that ran after the last save ends
	// after a kill of the owner: gVisor restores the last save, which lacks
	// its record, so it runs again.
	setupAfterOwnerKill error
	// keepsEndedShares is true: a process keeps what it holds open of a
	// share after the share ended, as gVisor keeps the files that it opened
	// on the host.
	keepsEndedShares = true
)

// awaitLimitEnd waits until the processes of the sandbox in dir, which ends
// at its memory limit, ended. Its save at the limit may still run then, and
// the next command waits for it.
func awaitLimitEnd(t *testing.T, dir string) {
	t.Helper()
	eventually(t, 30*time.Second, func() bool { return len(sandboxProcesses(dir)) == 0 },
		"the processes of the sandbox ended")
}

// guestTests returns the build of these tests that runs as a program in a
// sandbox: this one.
func guestTests(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return exe
}

// hostShares returns how many folders and files the host shares with the
// sandbox in dir: the mounts in its folder of shares, in the mount
// namespace of its owner.
func hostShares(t *testing.T, dir string) int {
	t.Helper()
	var pids []int
	for _, pid := range processes(ownerwire.Command) {
		if opensIn(pid, dir) {
			pids = append(pids, pid)
		}
	}
	require.Len(t, pids, 1)
	info, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pids[0]), "mountinfo"))
	require.NoError(t, err)
	shares := filepath.Join(dir, "sandbox", "run", "shares") + "/"
	n := 0
	for line := range strings.Lines(string(info)) {
		if strings.HasPrefix(strings.Fields(line)[4], shares) {
			n++
		}
	}
	return n
}

// The cases of gVisor alone: a program of the host in the sandbox, its
// saves of the files of a sandbox, and runsc.

// TestHostSockets checks that a command cannot reach a process of the host
// through a shared folder, by a Unix socket or a named pipe, whether it was
// there when the folder was shared or came later. Nor can it reach an
// abstract Unix socket of the host.
func TestHostSockets(t *testing.T) {
	requireHost(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	var reached atomic.Int32
	serveHost(t, filepath.Join(dir, "before.sock"), &reached)
	pipes := []*os.File{hostPipe(t, filepath.Join(dir, "before.fifo"))}

	sb := open(t, named("host-sockets"))
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "true", dir)
	serveHost(t, filepath.Join(dir, "after.sock"), &reached)
	pipes = append(pipes, hostPipe(t, filepath.Join(dir, "after.fifo")))
	abstract := "@dagu-sandbox-test-" + strconv.Itoa(os.Getpid())
	serveHost(t, abstract, &reached)

	for _, addr := range []string{"before.sock", "after.sock", abstract} {
		out, err := sh(t, sb, exe+" "+dialMode+" "+addr, dir, exe)
		require.Error(t, err, out)
		assert.Contains(t, out, "dial unix "+addr+": connect: connection refused")
	}
	assert.Zero(t, reached.Load(), "the host took a connection of the sandbox")

	out, err := sh(t, sb, "cat before.fifo; echo sandbox > before.fifo; cat after.fifo; echo sandbox > after.fifo", dir)
	require.Error(t, err)
	assert.Equal(t, 4, strings.Count(out, "Operation not permitted"), out)
	// The command ended, so what it wrote to a pipe of the host is there.
	for _, pipe := range pipes {
		require.NoError(t, pipe.SetReadDeadline(time.Now().Add(time.Second)))
		buf := make([]byte, 64)
		n, err := pipe.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, "host\n", string(buf[:n]), "%s is as the host left it", pipe.Name())
	}
}

// TestSandboxSockets checks that a Unix socket and a named pipe that a
// command makes in a shared folder work between the programs of the
// sandbox while a command uses the folder, and do not appear on the host.
func TestSandboxSockets(t *testing.T) {
	requireHost(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	sb := open(t, named("sandbox-sockets"))
	defer func() { _ = sb.Close() }()

	served := startSh(t, sb, exe+" "+serveMode+" sandbox.sock", dir, exe)
	assert.NoFileExists(t, filepath.Join(dir, "sandbox.sock"), "the socket of the sandbox is on the host")
	assert.Equal(t, "dial sandbox.sock\nsandbox", mustSh(t, sb, exe+" "+dialMode+" sandbox.sock", dir, exe))
	require.NoError(t, <-served)

	// A pipe of the sandbox lasts while a command uses its folder, here
	// until the sandbox closes.
	startSh(t, sb, "echo started; exec sleep 60", dir)
	mustSh(t, sb, "mkfifo pipe", dir)
	assert.NoFileExists(t, filepath.Join(dir, "pipe"), "the pipe of the sandbox is on the host")
	assert.Equal(t, "through the pipe", mustSh(t, sb, "test -p pipe && (echo through the pipe > pipe &) && cat pipe", dir))
}

// TestInitDescriptors checks that a command, as root of the sandbox with
// Yama turned off, cannot take the socket of init to the host: it can
// neither trace init, open its memory, nor take or open its descriptors.
func TestInitDescriptors(t *testing.T) {
	requireHost(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	sb := open(t, named("init-descriptors"))
	defer func() { _ = sb.Close() }()

	out := mustSh(t, sb, exe+" "+takeMode, t.TempDir(), exe)
	assert.Equal(t, strings.Join([]string{
		"yama: ok",
		"trace: operation not permitted",
		"mem: permission denied",
		"getfd: operation not permitted",
		"fd: permission denied",
	}, "\n"), out)
}

// TestKillRunsc checks that a kill of runsc ends the sandbox and the
// command that ran in it, and that the next command starts it again, as it
// was last saved, and hears that it may lack changes.
func TestKillRunsc(t *testing.T) {
	requireHost(t)
	dir := namedDir("kill-runsc")
	req := named("kill-runsc")
	sb := open(t, req)
	mustSh(t, sb, "echo saved > /root/file")
	closeAndSave(t, sb, dir)
	var log syncBuffer
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "echo lost > /root/file")
	done := startSh(t, sb, "echo started; exec sleep 1000")
	runsc := processes(filepath.Join(dir, "sandbox"), " run --bundle ")
	require.Len(t, runsc, 1)
	kill9(t, runsc[0])
	assert.ErrorIs(t, <-done, guest.ErrEnded)
	eventually(t, 10*time.Second, func() bool { return len(sandboxProcesses(dir)) == 0 },
		"no process of the sandbox is left")
	assert.Equal(t, "saved", mustSh(t, sb, "cat /root/file"))
	assert.Contains(t, log.String(),
		"The sandbox has the files that it kept, which may lack changes that steps made to them: the sandbox ended")
}

// TestUpgradedPrograms checks that the owner of a sandbox keeps the
// programs of its release while an upgrade replaces them beside dagu, and
// removes the folder that held them: it starts the sandbox again with them
// after a kill of runsc, and saves it with them. A later step of this
// process refuses the new programs.
func TestUpgradedPrograms(t *testing.T) {
	requireHost(t)
	dir := namedDir("upgraded")
	req := named("upgraded")
	sb := open(t, req)
	mustSh(t, sb, "echo started")
	upgradePrograms(t)

	runsc := processes(filepath.Join(dir, "sandbox"), " run --bundle ")
	require.Len(t, runsc, 1)
	kill9(t, runsc[0])
	// The owner starts the sandbox again for the next command once it saw
	// the end, which it then records.
	eventually(t, 10*time.Second, func() bool { return listed(t, "upgraded").State == storage.StateStopped },
		"the owner saw the end of the sandbox")
	mustSh(t, sb, "echo kept > /root/file")
	closeAndSave(t, sb, dir)
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(dir)) == 0 },
		"the owner of an idle sandbox ended")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	_, err := client.Open(ctx, host, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "this host cannot start a sandbox:\n- dagu runs sandboxes only with the programs of its own release")
}

// upgradePrograms moves the folder of programs beside the test binary away,
// as an upgrade that removes the folder of the release before does, and
// puts a folder of programs of another release in its place, until the
// test ends.
func upgradePrograms(t *testing.T) {
	t.Helper()
	programs, err := gvisor.FindPrograms()
	require.NoError(t, err)
	files, err := gvisor.Files()
	require.NoError(t, err)
	kept := programs.Dir + ".kept"
	require.NoError(t, os.Rename(programs.Dir, kept))
	t.Cleanup(func() {
		assert.NoError(t, os.RemoveAll(programs.Dir))
		assert.NoError(t, os.Rename(kept, programs.Dir))
	})
	for _, f := range files {
		path := filepath.Join(programs.Dir, filepath.FromSlash(f.Path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("another release"), 0o700)) //nolint:gosec // a program of the test
	}
}

// TestDamagedSave checks that a sandbox whose kept files are not as Dagu
// saved them starts anew from its image, and that the log of the step says
// so.
func TestDamagedSave(t *testing.T) {
	requireHost(t)
	req := named("damaged")
	sb := open(t, req)
	mustSh(t, sb, "echo lost > /root/file")
	require.NoError(t, sb.Close())
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(namedDir("damaged"))) == 0 },
		"the owner of an idle sandbox ended")
	save, err := filepath.EvalSymlinks(filepath.Join(namedDir("damaged"), "sandbox", "saved"))
	require.NoError(t, err)
	pages, err := filepath.Glob(filepath.Join(save, "*"))
	require.NoError(t, err)
	require.NotEmpty(t, pages)
	for _, page := range pages {
		if filepath.Base(page) != "manifest.json" {
			f, err := os.OpenFile(page, os.O_WRONLY, 0)
			require.NoError(t, err)
			_, err = f.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, 0)
			require.NoError(t, errors.Join(err, f.Close()))
		}
	}

	var log syncBuffer
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(), "discarded the kept files")
	assert.Equal(t, "new", mustSh(t, sb, "test -e /root/file || echo new"))
}

// TestFailedSave checks that a sandbox whose files Dagu could not save
// comes back as it was saved before, and that the next step hears of it,
// also from another owner.
func TestFailedSave(t *testing.T) {
	requireHost(t)
	saveFile(t, "failed-save")
	failSave(t, "failed-save")

	var log syncBuffer
	req := named("failed-save")
	req.Log = &log
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(),
		"The sandbox has the files that it kept, which may lack changes that steps made to them: save the files of the sandbox")
	assert.Equal(t, "saved", mustSh(t, sb, "cat /root/file"))
}

// TestFailedFirstSave checks that a sandbox whose first save failed comes
// back with the files of its image, and that the next step hears so.
func TestFailedFirstSave(t *testing.T) {
	requireHost(t)
	failSave(t, "failed-first-save")

	var log syncBuffer
	req := named("failed-first-save")
	req.Log = &log
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(),
		"The sandbox has the files of its image, and may lack changes that steps made to them since: save the files of the sandbox")
	assert.Equal(t, "new", mustSh(t, sb, "test -e /root/file || echo new"))
}

// TestFailedSaveDelete checks that a sandbox that a person deleted after a
// failed save is made anew, from another image, without a word of the
// files of an earlier save.
func TestFailedSaveDelete(t *testing.T) {
	requireHost(t)
	saveFile(t, "failed-save-delete")
	failSave(t, "failed-save-delete")
	require.NoError(t, owner.DeleteAndWait(context.Background(), host, defaultNamespace, "failed-save-delete"))

	var log syncBuffer
	req := named("failed-save-delete")
	req.Sandbox.Image = busybox
	req.Log = &log
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(), "makes the sandbox from "+busybox)
	assert.NotContains(t, log.String(), "may lack changes")
	assert.Equal(t, "new", mustSh(t, sb, "test -e /root/file || echo new"))
}

// TestFailedSaveStop checks that a stop whose save fails stops the
// sandbox, fails, and says why, and that the next step hears what the
// files of the sandbox may lack.
func TestFailedSaveStop(t *testing.T) {
	requireHost(t)
	dir := namedDir("failed-save-stop")
	sb := open(t, named("failed-save-stop"))
	mustSh(t, sb, "echo lost > /root/file")
	// A file in place of the folder of saves fails each save.
	saves := filepath.Join(dir, "sandbox", "saves")
	require.NoError(t, os.Rename(saves, saves+".away"))
	require.NoError(t, os.WriteFile(saves, nil, 0o600))
	require.NoError(t, sb.Close())

	err := owner.StopAndWait(context.Background(), host, defaultNamespace, "failed-save-stop")
	require.ErrorContains(t, err, "the sandbox stopped, but Dagu could not save its files")
	assert.Equal(t, storage.StateStopped, listed(t, "failed-save-stop").State)
	eventually(t, time.Minute, func() bool { return len(owners(dir)) == 0 }, "the owner ended")
	require.NoError(t, os.Remove(saves))
	require.NoError(t, os.Rename(saves+".away", saves))

	var log syncBuffer
	req := named("failed-save-stop")
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(), "may lack changes that steps made to them since")
}

// saveFile leaves the sandbox name with a file that a save holds.
func saveFile(t *testing.T, name string) {
	t.Helper()
	sb := open(t, named(name))
	mustSh(t, sb, "echo saved > /root/file")
	closeAndSave(t, sb, namedDir(name))
}

// failSave leaves the sandbox name with a file that a step wrote after the
// last save, if any, which its owner could not save before it ended.
func failSave(t *testing.T, name string) {
	t.Helper()
	dir := namedDir(name)
	sb := open(t, named(name))
	mustSh(t, sb, "echo lost > /root/file")
	// A file in place of the folder of saves fails each save.
	saves := filepath.Join(dir, "sandbox", "saves")
	require.NoError(t, os.Rename(saves, saves+".away"))
	require.NoError(t, os.WriteFile(saves, nil, 0o600))
	require.NoError(t, sb.Close())
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(dir)) == 0 },
		"the owner of an idle sandbox ended")
	require.NoError(t, os.Remove(saves))
	require.NoError(t, os.Rename(saves+".away", saves))
}

// closeAndSave ends the lease of sb on the sandbox in dir, and waits until
// the idle sandbox saved its files.
func closeAndSave(t *testing.T, sb *client.Sandbox, dir string) {
	t.Helper()
	link := filepath.Join(dir, "sandbox", "saved")
	before, _ := os.Readlink(link)
	require.NoError(t, sb.Close())
	eventually(t, time.Minute, func() bool {
		after, _ := os.Readlink(link)
		return after != before
	}, "the idle sandbox saved its files")
}
