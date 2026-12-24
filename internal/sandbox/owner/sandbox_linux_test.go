// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// TestKeptFiles checks that a sandbox that stopped after it was idle comes
// back with its files as it saved them: their owners, and what was deleted.
func TestKeptFiles(t *testing.T) {
	requireHost(t)
	sb := open(t, named("kept"))
	mustSh(t, sb, "echo kept > /root/file && chown 123:456 /root/file && rm /etc/motd && echo kept > /tmp/file")
	require.NoError(t, sb.Close())
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(namedDir("kept"))) == 0 },
		"the owner of an idle sandbox ended")
	assert.Empty(t, sandboxProcesses(namedDir("kept")), "no process of the sandbox is left")

	sb = open(t, named("kept"))
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "123:456 kept", mustSh(t, sb, "stat -c %u:%g /root/file | tr '\\n' ' '; cat /root/file"))
	assert.Equal(t, "gone", mustSh(t, sb, "test -e /etc/motd || echo gone"))
	assert.Equal(t, "kept", mustSh(t, sb, "cat /tmp/file"))
}

// TestSystem checks what programs expect of a Linux system: that they can
// listen at the host name, and that /tmp and /dev/shm are open to every
// user.
func TestSystem(t *testing.T) {
	requireHost(t)
	sb := open(t, named("system"))
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "heard", mustSh(t, sb,
		"nc -l -p 9999 -s $(hostname) > /root/heard & sleep 0.3; echo heard | nc -w 1 $(hostname) 9999; wait; cat /root/heard"))
	assert.Equal(t, "1777\n1777", mustSh(t, sb, "stat -c %a /tmp /dev/shm"))
}

// TestShare checks that a command sees a folder of the host at its path,
// that its files reach the host as the user of Dagu, and that the folder
// does not count toward the disk of the sandbox.
func TestShare(t *testing.T) {
	requireHost(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in"), []byte("from the host"), 0o600))
	sb := open(t, named("share"))
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "from the host", mustSh(t, sb, "cat in && dd if=/dev/zero of=big bs=1M count=300 2>/dev/null", dir))
	info, err := os.Stat(filepath.Join(dir, "big"))
	require.NoError(t, err)
	assert.Equal(t, int64(300<<20), info.Size())
	assert.Equal(t, uint32(os.Getuid()), info.Sys().(*syscall.Stat_t).Uid)
}

// TestShareTarget checks that what a program puts in the folder of shares
// neither stops later shares nor points one at a file of the host.
func TestShareTarget(t *testing.T) {
	requireHost(t)
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("intact"), 0o600))
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in"), []byte("folder "), 0o600))
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("file"), 0o600))
	sb := open(t, named("share-target"))
	defer func() { _ = sb.Close() }()
	// Shares were once named 1, 2, and on.
	mustSh(t, sb, "mkdir /.dagu/shares/1 && ln -s "+victim+" /.dagu/shares/2")
	assert.Equal(t, "folder file", mustSh(t, sb, "cat in "+file+" && echo changed > "+file, dir, file))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "changed\n", string(data))
	data, err = os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "intact", string(data))
}

// TestShareLink checks that no path is shared through a symbolic link: a
// program in one sandbox can make a link in a shared folder, which must not
// lead a later share, of another sandbox, out to another folder of the
// host.
func TestShareLink(t *testing.T) {
	requireHost(t)
	repo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(repo, "web"), 0o700))
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600))
	planter := open(t, named("share-link"))
	defer func() { _ = planter.Close() }()
	mustSh(t, planter, "rmdir web && ln -s "+outside+" web", repo)

	sb := open(t, named("share-link-2"))
	defer func() { _ = sb.Close() }()
	out, err := sh(t, sb, "cat secret; touch planted", filepath.Join(repo, "web"))
	require.ErrorContains(t, err, filepath.Join(repo, "web")+" is a symbolic link")
	assert.NotContains(t, out, "secret")
	assert.NoFileExists(t, filepath.Join(outside, "planted"))
}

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
// sandbox, and do not appear on the host.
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

// TestOneOwner checks that steps that start at once, in this process and in
// others, share one owner, which outlives the processes of the steps.
func TestOneOwner(t *testing.T) {
	requireHost(t)
	req := named("one")
	clients := []*exec.Cmd{startClient(t, host, req, "echo started; sleep 1"), startClient(t, host, req, "echo started; sleep 1")}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			sb, err := owner.Open(context.Background(), host, req)
			if assert.NoError(t, err) {
				assert.NoError(t, sb.Close())
			}
		})
	}
	wg.Wait()
	for _, c := range clients {
		assert.NoError(t, c.Wait())
	}
	owned := owners(namedDir("one"))
	require.Len(t, owned, 1)

	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "true")
	assert.Equal(t, owned, owners(namedDir("one")), "the owner outlived the steps that started it")
}

// TestSettings checks that a step with another image gets a new sandbox,
// one with other limits gets the sandbox restarted with its files, and
// that a step that waits for the sandbox to be idle gets it before later
// steps with the current settings.
func TestSettings(t *testing.T) {
	requireHost(t)
	var log syncBuffer
	one := named("settings")
	one.Sandbox.CPUs = 1
	sb := open(t, one)
	mustSh(t, sb, "echo kept > /root/file")
	assert.Equal(t, "1", mustSh(t, sb, "nproc"))

	two := one
	two.Sandbox.CPUs = 2
	two.Log = &log
	waiting := openAsync(two)
	eventually(t, time.Minute, func() bool { return strings.Contains(log.String(), "waits until it is idle") },
		"the step with other settings heard that it waits")
	later := openAsync(one)
	time.Sleep(time.Second)
	select {
	case <-later:
		t.Fatal("a later step with the current settings went before the step that waits")
	case <-waiting:
		t.Fatal("the step with other settings went before the sandbox was idle")
	default:
	}

	require.NoError(t, sb.Close())
	sb = (<-waiting).get(t)
	assert.Contains(t, log.String(), "restarts the sandbox with the settings of this step")
	assert.Equal(t, "2 kept", mustSh(t, sb, "echo $(nproc) $(cat /root/file)"))
	select {
	case <-later:
		t.Fatal("a step with other settings went while the sandbox was in use")
	case <-time.After(time.Second):
	}
	require.NoError(t, sb.Close())
	sb = (<-later).get(t)
	assert.Equal(t, "1", mustSh(t, sb, "nproc"))
	require.NoError(t, sb.Close())

	log.Reset()
	other := two
	other.Sandbox.Image = busybox
	sb = open(t, other)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(), "had the image "+alpine)
	assert.Contains(t, log.String(), "makes the sandbox from "+busybox+" (sha256:")
	assert.Equal(t, "new", mustSh(t, sb, "test -e /root/file || echo new"))
}

// TestNetwork checks that a sandbox reaches the Internet but what the host
// denies, that a running owner takes a new deny list of the host, and that
// a step with another network restarts the sandbox with its files.
func TestNetwork(t *testing.T) {
	requireHost(t)
	denying := host
	denying.DenyNetwork = []string{"mirror.gcr.io"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	reached := `for h in mirror.gcr.io gcr.io; do nc -z -w 5 $h 443 && echo $h; done`

	req := named("network")
	sb, err := owner.Open(ctx, host, req)
	require.NoError(t, err)
	assert.Equal(t, "mirror.gcr.io\ngcr.io", mustSh(t, sb, reached+"; echo kept > /root/file"))
	require.NoError(t, sb.Close())

	sb, err = owner.Open(ctx, denying, req)
	require.NoError(t, err)
	assert.Equal(t, "gcr.io", mustSh(t, sb, reached))
	require.NoError(t, sb.Close())

	req.Sandbox.Network = []string{}
	sb, err = owner.Open(ctx, denying, req)
	require.NoError(t, err)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "kept", mustSh(t, sb, reached+"; cat /root/file"))
}

// TestNameRule checks that a name that breaks the rule of Spec 117 fails
// before a sandbox starts.
func TestNameRule(t *testing.T) {
	requireHost(t)
	_, err := owner.Open(context.Background(), host, named("Not_A_Name"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Not_A_Name")
	assert.NoDirExists(t, namedDir("Not_A_Name"))
}

// TestNewBuild checks that the owner stops a sandbox once it is idle when a
// dagu of another build asks for it, and that the sandbox starts again
// with its files.
func TestNewBuild(t *testing.T) {
	requireHost(t)
	req := named("build")
	sb := open(t, req)
	mustSh(t, sb, "echo kept > /root/file")
	require.NoError(t, sb.Close())

	retired, err := owner.LeaseAsBuild(namedDir("build"), "another-build", req.Sandbox)
	require.NoError(t, err)
	assert.True(t, retired)
	eventually(t, testIdle-time.Second, func() bool { return len(owners(namedDir("build"))) == 0 },
		"the owner ended before the sandbox was idle for long")
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"))
}

// TestKillOwner checks that a kill of the owner leaves no process of the
// sandbox, fails the command that ran, and that the next step gets the
// sandbox as it was last saved, and hears that it may lack changes.
func TestKillOwner(t *testing.T) {
	requireHost(t)
	req := named("kill-owner")
	sb := open(t, req)
	mustSh(t, sb, "echo saved > /root/file")
	closeAndSave(t, sb, namedDir("kill-owner"))

	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "echo lost > /root/file")
	done := startSh(t, sb, "echo started; exec sleep 1000")
	owned := owners(namedDir("kill-owner"))
	require.Len(t, owned, 1)
	kill9(t, owned[0])
	assert.ErrorIs(t, <-done, guest.ErrEnded)
	eventually(t, 10*time.Second, func() bool { return len(sandboxProcesses(namedDir("kill-owner"))) == 0 },
		"no process of the sandbox is left")

	var log syncBuffer
	req.Log = &log
	next := open(t, req)
	defer func() { _ = next.Close() }()
	assert.Contains(t, log.String(),
		"The sandbox has the files of an earlier save, and may lack changes that steps made to them since: the sandbox ended before Dagu saved them")
	assert.Equal(t, "saved", mustSh(t, next, "cat /root/file"))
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
		"The sandbox has the files of an earlier save, and may lack changes that steps made to them since: the sandbox ended")
}

// TestKillStep checks that a kill of the Dagu process of a step ends its
// command in the sandbox, and that the sandbox serves the next step.
func TestKillStep(t *testing.T) {
	requireHost(t)
	req := named("kill-step")
	client := startClient(t, host, req, "echo started; exec sleep 1001")
	kill9(t, client.Process.Pid)
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	eventually(t, 10*time.Second, func() bool {
		// The pattern does not match the command line of the shell.
		out, _ := sh(t, sb, "pgrep -f 'sleep 100[1]' || echo none")
		return strings.TrimSpace(out) == "none"
	}, "the command of the killed step ended")
}

// TestRunSandbox checks that a sandbox without a name belongs to its DAG
// run: it is deleted when the run ends, and when the process of the run
// was killed, and neither its steps nor the end of the run save it. The
// folder of the host does not exist before.
func TestRunSandbox(t *testing.T) {
	requireHost(t)
	fresh := host
	fresh.Dir = filepath.Join(host.Dir, "fresh")
	req := named("")
	req.Run, req.Attempt = ir.DAGRunRef{Name: "dag", ID: "run-1"}, "attempt-1"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := owner.Open(ctx, fresh, req)
	require.NoError(t, err)
	runs := filepath.Join(fresh.Dir, "runs")
	entries, err := os.ReadDir(runs)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	boxes, err := filepath.Glob(filepath.Join(runs, entries[0].Name(), "*", "sandbox"))
	require.NoError(t, err)
	require.Len(t, boxes, 1)
	began := watchSaves(t, filepath.Dir(boxes[0]))
	mustSh(t, sb, "echo one > /root/file")
	require.NoError(t, sb.Close())
	sb, err = owner.Open(ctx, fresh, req)
	require.NoError(t, err)
	mustSh(t, sb, "echo two > /root/file")
	require.NoError(t, sb.Close())
	require.NoError(t, owner.EndRun(ctx, fresh, req.Namespace, req.Run, req.Attempt))
	assert.False(t, began(), "the sandbox of the run was saved")
	assert.NoDirExists(t, filepath.Join(runs, entries[0].Name()))
	assert.Empty(t, processes(filepath.Join(runs, entries[0].Name())))

	killed := req
	killed.Run.ID = "run-2"
	client := startClient(t, fresh, killed, "echo started; exec sleep 1002")
	entries, err = os.ReadDir(runs)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	kill9(t, client.Process.Pid)
	eventually(t, 30*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(runs, entries[0].Name()))
		return errors.Is(err, os.ErrNotExist)
	}, "the owner deleted the sandbox of the killed run")
	assert.Empty(t, processes(filepath.Join(runs, entries[0].Name())))
}

// TestMemoryLimit checks that a process that takes the sandbox over its
// memory is killed, that the error of its command names the limit, and
// that the sandbox ends when the memory stays over it, with its files
// saved but those in memory. The next command waits for the end.
func TestMemoryLimit(t *testing.T) {
	requireHost(t)
	req := named("memory")
	req.Sandbox.Memory = 256 << 20
	req.Sandbox.Disk = 2 << 30
	dir := namedDir("memory")
	var log syncBuffer
	req.Log = &log
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	// The shell grows by 8 MiB at a time.
	out, err := sh(t, sb, `x=; y=$(head -c 8388608 /dev/zero | tr '\0' a); while :; do x="$x$y"; done`)
	var exit *guest.ExitError
	require.ErrorAs(t, err, &exit, out)
	assert.Contains(t, exit.Error(), "over its limit of 256MiB")
	assert.Contains(t, exit.Error(), "killed its largest process")
	assert.Equal(t, "alive", mustSh(t, sb, "echo alive"))

	// Files in memory are no process to kill, so the sandbox ends. It saves
	// first what no save holds yet: /root/file, and a large file, so that
	// the save still runs once the processes of the sandbox are gone.
	mustSh(t, sb, "dd if=/dev/urandom of=/root/big bs=1M count=1000 2>/dev/null && echo kept > /root/file")
	err = fillMemory(t, sb, 1, 300)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "over its limit of 256MiB")
	eventually(t, 30*time.Second, func() bool { return len(sandboxProcesses(dir)) == 0 },
		"the processes of the sandbox ended")
	require.Empty(t, lastSave(dir), "the save at the limit ended before the next command")
	// The next command waits for the save, and starts the sandbox again
	// without the files in memory.
	assert.Equal(t, "kept 1048576000 empty",
		mustSh(t, sb, "echo $(cat /root/file) $(stat -c %s /root/big) $(test -e /mnt/fill/1 || echo empty)"))
	assert.NotContains(t, log.String(), "may lack changes")
}

// fillMemory runs a command in sb whose writers each write mib MiB to a
// file in /mnt/fill, a file system in memory, at once, and then sleeps. It
// returns the error of the command.
func fillMemory(t *testing.T, sb *owner.Sandbox, writers, mib int) error {
	t.Helper()
	_, err := sh(t, sb, fmt.Sprintf("mkdir -p /mnt/fill && mount -t tmpfs -o size=1g tmpfs /mnt/fill && "+
		"for i in $(seq %d); do dd if=/dev/zero of=/mnt/fill/$i bs=1M count=%d 2>/dev/null & done; wait; sleep 60",
		writers, mib))
	return err
}

// TestDiskLimit checks that a write past the disk of the sandbox fails as
// on a full disk, and that the log of the step names the limit, also for a
// command that frees the space before it ends, for one that ends at once,
// and for a command after it.
func TestDiskLimit(t *testing.T) {
	requireHost(t)
	req := named("disk")
	req.Sandbox.Disk = 64 << 20
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	for _, script := range []string{
		"dd if=/dev/zero of=/root/part bs=1M count=100; c=$?; sleep 1; rm /root/part; sleep 5; exit $c",
		"dd if=/dev/zero of=/root/fill bs=1M count=100",
		"dd if=/dev/zero of=/root/more bs=1M count=1",
	} {
		cmd, err := sb.Command(context.Background(), nil, "/bin/sh", "-c", script)
		require.NoError(t, err)
		var out bytes.Buffer
		var limits []string
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), "/", &out, &out
		cmd.Limited = func(text string) { limits = append(limits, text) }
		require.Error(t, cmd.Run(), script)
		assert.Contains(t, out.String(), "No space left on device", script)
		require.Len(t, limits, 1, script)
		assert.Contains(t, limits[0], "of its disk of 64MiB", script)
	}
}

// TestSmallerDisk checks that a sandbox whose kept files do not fit a
// smaller disk does not start, and that it keeps them for its disk before.
func TestSmallerDisk(t *testing.T) {
	requireHost(t)
	req := named("smaller-disk")
	sb := open(t, req)
	mustSh(t, sb, "dd if=/dev/zero of=/root/big bs=1M count=100 2>/dev/null")
	closeAndSave(t, sb, namedDir("smaller-disk"))

	smaller := req
	smaller.Sandbox.Disk = 64 << 20
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	_, err := owner.Open(ctx, host, smaller)
	require.ErrorContains(t, err, "which stay for a later start")

	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "104857600", mustSh(t, sb, "stat -c %s /root/big"))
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
	assert.Contains(t, log.String(), "deleted the kept files")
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
		"The sandbox has the files of an earlier save, and may lack changes that steps made to them since: save the files of the sandbox")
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

// TestFailedSaveNewImage checks that a sandbox made anew from another image
// after a failed save does not tell of the files of an earlier save.
func TestFailedSaveNewImage(t *testing.T) {
	requireHost(t)
	saveFile(t, "failed-save-image")
	failSave(t, "failed-save-image")

	var log syncBuffer
	req := named("failed-save-image")
	req.Sandbox.Image = busybox
	req.Log = &log
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Contains(t, log.String(), "makes it anew")
	assert.NotContains(t, log.String(), "may lack changes")
	assert.Equal(t, "new", mustSh(t, sb, "test -e /root/file || echo new"))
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

// TestUnstartedCommand checks that a command that a step does not start
// keeps no other command from starting.
func TestUnstartedCommand(t *testing.T) {
	requireHost(t)
	sb := open(t, named("unstarted"))
	defer func() { _ = sb.Close() }()
	_, err := sb.Command(context.Background(), nil, "/bin/true")
	require.NoError(t, err)
	assert.Equal(t, "next", mustSh(t, sb, "echo next"))
}

// TestCloseEndsCommands checks that the end of the use of a sandbox by a
// step ends the commands of the step that still run, and no other.
func TestCloseEndsCommands(t *testing.T) {
	requireHost(t)
	req := named("close")
	other := open(t, req)
	defer func() { _ = other.Close() }()
	running := startSh(t, other, "echo started; exec sleep 1004")
	sb := open(t, req)
	done := startSh(t, sb, "echo started; exec sleep 1003")
	require.NoError(t, sb.Close())
	err := <-done
	require.Error(t, err)
	assert.NotErrorIs(t, err, guest.ErrEnded, "the sandbox runs on")
	eventually(t, 10*time.Second, func() bool {
		out, _ := sh(t, other, "pgrep -f 'sleep 100[3]' || echo none")
		return strings.TrimSpace(out) == "none"
	}, "the command of the closed lease ended")
	assert.Equal(t, "running", mustSh(t, other, "pgrep -f 'sleep 100[4]' >/dev/null && echo running"))
	select {
	case err := <-running:
		t.Fatalf("the command of another step ended: %v", err)
	default:
	}
}

// opened is the outcome of an Open.
type opened struct {
	sb  *owner.Sandbox
	err error
}

func (o opened) get(t *testing.T) *owner.Sandbox {
	t.Helper()
	require.NoError(t, o.err)
	return o.sb
}

// openAsync opens the sandbox of req in another goroutine.
func openAsync(req owner.Request) <-chan opened {
	ch := make(chan opened, 1)
	go func() {
		sb, err := owner.Open(context.Background(), host, req)
		ch <- opened{sb, err}
	}()
	return ch
}

// startSh starts script, which prints a line once it runs, and returns the
// outcome of the command once it ends.
func startSh(t *testing.T, sb *owner.Sandbox, script string, shares ...string) <-chan error {
	t.Helper()
	cmd, err := sb.Command(context.Background(), shares, "/bin/sh", "-c", script)
	require.NoError(t, err)
	started := make(chan struct{})
	var once sync.Once
	cmd.Env, cmd.Dir = sb.Env(), "/"
	if len(shares) > 0 {
		cmd.Dir = shares[0]
	}
	cmd.Stdout = writerFunc(func(p []byte) (int, error) {
		once.Do(func() { close(started) })
		return len(p), nil
	})
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the command ended before it printed: %v", err)
	}
	return done
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// syncBuffer is a buffer that goroutines can write at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// closeAndSave ends the lease of sb on the sandbox in dir, and waits until
// the idle sandbox saved its files.
func closeAndSave(t *testing.T, sb *owner.Sandbox, dir string) {
	t.Helper()
	link := filepath.Join(dir, "sandbox", "saved")
	before, _ := os.Readlink(link)
	require.NoError(t, sb.Close())
	eventually(t, time.Minute, func() bool {
		after, _ := os.Readlink(link)
		return after != before
	}, "the idle sandbox saved its files")
}
