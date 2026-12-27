// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// tempDir returns a new folder whose path has no symbolic link.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func TestOpenDirFollowsNoLink(t *testing.T) {
	dir := tempDir(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "real"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")))

	_, err := openDir(path.Join(dir, "link"), false)
	assert.ErrorIs(t, err, unix.ELOOP)
	_, err = openDir(path.Join(dir, "link", "made"), true)
	assert.ErrorIs(t, err, unix.ELOOP)
	assert.ErrorContains(t, err, path.Join(dir, "link"), "the error names the link")
	assert.NoDirExists(t, filepath.Join(dir, "real", "made"), "a folder was made through the link")

	fd, err := openDir(path.Join(dir, "real", "a", "b"), true)
	require.NoError(t, err)
	closeFD(fd)
	assert.DirExists(t, filepath.Join(dir, "real", "a", "b"))
}

// TestSharesRefuse checks the shares and the hidden folders that init
// refuses before it mounts anything.
func TestSharesRefuse(t *testing.T) {
	dir := tempDir(t)
	s := openShares(t, filepath.Join(dir, "shares"))
	require.NoError(t, os.Mkdir(filepath.Join(s.root, "1"), 0o755))
	require.NoError(t, os.Symlink("/", filepath.Join(s.root, "link")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "elsewhere"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, "link")))
	work := filepath.Join(dir, "work")

	for _, share := range []wire.Share{
		{Name: "", Path: work},
		{Name: "..", Path: work},
		{Name: "1/a/b", Path: work},
		{Name: "1/..", Path: work},
		{Name: "1/", Path: work},
		{Name: "link/etc", Path: work},
		{Name: "1", Path: "work"},
		{Name: "1", Path: work + "/"},
		{Name: "1", Path: work + "/../etc"},
		{Name: "1", Path: "/"},
		{Name: "1", Path: "/.dagu"},
		{Name: "1", Path: "/.dagu/shares/1"},
		{Name: "1", Path: "/proc/1"},
		{Name: "1", Path: "/sys"},
		{Name: "1", Path: "/dev/net"},
		{Name: "missing", Path: work},
		{Name: "link", Path: work},
		{Name: "1", Path: filepath.Join(dir, "link", "work")},
	} {
		_, err := s.enter([]wire.Share{share}, nil, nil, "", nil, func() error {
			t.Errorf("%+v: the command started", share)
			return errors.New("started")
		})
		assert.Error(t, err, "%+v", share)
	}
	for _, p := range []string{"etc", work + "/", "/", "/.dagu/shares", "/proc/1"} {
		_, err := s.enter(nil, []string{p}, nil, "", nil, func() error {
			t.Errorf("%s: the command started", p)
			return errors.New("started")
		})
		assert.ErrorContains(t, err, "the host hid", p)
	}
	_, err := s.enter([]wire.Share{{Name: "1", Path: work}}, nil, nil, dir, []string{"elsewhere"}, func() error {
		t.Error("the command with an excluded path in no share started")
		return errors.New("started")
	})
	assert.ErrorContains(t, err, "lies in no share")
	assert.NoDirExists(t, work)
	assert.NoDirExists(t, filepath.Join(dir, "elsewhere", "work"), "a folder was made through a link")
}

// TestBindExcludedRefuses checks that an excluded path that is a file or a
// symbolic link fails before anything is kept for it.
func TestBindExcludedRefuses(t *testing.T) {
	dir, keep := tempDir(t), tempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "link")))
	root := rootDir(t)
	for _, entry := range []string{"file", "link"} {
		_, err := bindExcluded(root, keep, dir, []string{entry})
		assert.ErrorContains(t, err, "is a file or a symbolic link", entry)
	}
	kept, err := os.ReadDir(keep)
	require.NoError(t, err)
	assert.Empty(t, kept)
}

// TestMountPointRemade checks that a mount point that init made, which a
// program removed while a view used it, and another view needed again,
// stays until neither view uses it.
func TestMountPointRemade(t *testing.T) {
	dir := tempDir(t)
	s := openShares(t, filepath.Join(dir, "shares"))
	require.NoError(t, os.Mkdir(filepath.Join(s.root, "1"), 0o755))
	sandbox := filepath.Join(dir, "sandbox")
	list := []wire.Share{{Name: "1", Path: filepath.Join(sandbox, "work")}}
	first, second := newView(), newView()
	require.NoError(t, s.prepare(first, list, nil))
	require.NoError(t, os.RemoveAll(sandbox))
	require.NoError(t, s.prepare(second, list, nil))

	s.release(first)
	assert.DirExists(t, list[0].Path, "the mount point of a view that runs was removed")
	s.release(second)
	assert.NoDirExists(t, sandbox)
}

// TestMountPointChanged checks that init removes no mount point, nor folder
// on the way to one, that a program wrote to or put a file in.
func TestMountPointChanged(t *testing.T) {
	dir := tempDir(t)
	s := openShares(t, filepath.Join(dir, "shares"))
	require.NoError(t, os.Mkdir(filepath.Join(s.root, "folder"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "file"), nil, 0o600))
	written, filled := filepath.Join(dir, "sandbox", "written"), filepath.Join(dir, "sandbox", "filled")
	v := newView()
	require.NoError(t, s.prepare(v, []wire.Share{{Name: "folder", Path: filepath.Join(filled, "work")}, {Name: "file", Path: written}}, nil))
	require.NoError(t, os.WriteFile(written, []byte("program"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(filled, "left"), nil, 0o600))

	s.release(v)
	assertContent(t, written, "program")
	assert.NoDirExists(t, filepath.Join(filled, "work"))
	assert.FileExists(t, filepath.Join(filled, "left"))
}

// TestLinks checks that the link of a view is in the files of the sandbox
// while a view uses it, with the folders made on the way to it, and that
// init takes a link to the same target as its own, such as one that a
// sandbox that stopped while a command ran left. A file at the path of a
// link, and one that a program put in place of the link, stay.
func TestLinks(t *testing.T) {
	dir := tempDir(t)
	s := openShares(t, filepath.Join(dir, "shares"))
	home := filepath.Join(dir, "sandbox", "root", ".codex")
	link := wire.Link{Path: filepath.Join(home, "auth.json"), Target: "/host/sign-ins/default/codex/auth.json"}
	assertLink := func() {
		t.Helper()
		target, err := os.Readlink(link.Path)
		require.NoError(t, err)
		assert.Equal(t, link.Target, target)
	}

	first, second := newView(), newView()
	require.NoError(t, s.prepare(first, nil, []wire.Link{link}))
	require.NoError(t, s.prepare(second, nil, []wire.Link{link}))
	assertLink()
	s.release(first)
	assertLink()
	s.release(second)
	assert.NoDirExists(t, filepath.Join(dir, "sandbox"), "the link or the folders made for it outlived the views")

	require.NoError(t, os.MkdirAll(home, 0o755))
	require.NoError(t, os.Symlink(link.Target, link.Path))
	left := newView()
	require.NoError(t, s.prepare(left, nil, []wire.Link{link}))
	s.release(left)
	assert.NoFileExists(t, link.Path, "the link that a stopped sandbox left stayed")
	assert.DirExists(t, home, "a folder that init did not make was removed")

	require.NoError(t, os.WriteFile(link.Path, []byte("own"), 0o600))
	own := newView()
	require.NoError(t, s.prepare(own, nil, []wire.Link{link}))
	assertContent(t, link.Path, "own")
	s.release(own)
	assertContent(t, link.Path, "own")
	require.NoError(t, os.Remove(link.Path))

	replaced := newView()
	require.NoError(t, s.prepare(replaced, nil, []wire.Link{link}))
	require.NoError(t, os.Remove(link.Path))
	require.NoError(t, os.WriteFile(link.Path, []byte("program"), 0o600))
	s.release(replaced)
	assertContent(t, link.Path, "program")
}

// TestLinkToShare checks that a command reads and writes a file of a share
// through a link of its view, and that other commands see the link but not
// what it leads to.
func TestLinkToShare(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	require.NoError(t, os.Mkdir(host("1"), 0o755))
	require.NoError(t, os.WriteFile(host("1/auth.json"), []byte("old"), 0o600))
	signIn := filepath.Join(root, "sign-ins", "codex")
	link := wire.Link{Path: filepath.Join(root, "sandbox", ".codex", "auth.json"), Target: filepath.Join(signIn, "auth.json")}

	v, err := s.enter([]wire.Share{{Name: "1", Path: signIn}}, nil, []wire.Link{link}, "", nil, func() error {
		assertContent(t, link.Path, "old")
		assert.NoError(t, os.WriteFile(link.Path, []byte("renewed"), 0o600))
		return nil
	})
	require.NoError(t, err)
	assertContent(t, host("1/auth.json"), "renewed")
	target, err := os.Readlink(link.Path)
	require.NoError(t, err)
	assert.Equal(t, link.Target, target)
	_, err = os.Stat(link.Path)
	assert.ErrorIs(t, err, fs.ErrNotExist, "another command reaches the share through the link")
	s.leave(v)
	assert.NoDirExists(t, filepath.Join(root, "sandbox"))
}

// TestLinksRefuse checks the links that init refuses before it makes
// anything: one that is not at or does not lead to an absolute, clean path,
// and one in a share or a hidden folder.
func TestLinksRefuse(t *testing.T) {
	dir := tempDir(t)
	s := openShares(t, filepath.Join(dir, "shares"))
	require.NoError(t, os.Mkdir(filepath.Join(s.root, "1"), 0o755))
	work, system := filepath.Join(dir, "work"), filepath.Join(dir, "system")
	for _, link := range []wire.Link{
		{Path: "root/.codex/auth.json", Target: "/host/auth.json"},
		{Path: "/proc/1/auth.json", Target: "/host/auth.json"},
		{Path: filepath.Join(dir, "auth.json"), Target: "host/auth.json"},
		{Path: filepath.Join(dir, "auth.json"), Target: "/host/../auth.json"},
		{Path: filepath.Join(work, ".codex", "auth.json"), Target: "/host/auth.json"},
		{Path: filepath.Join(system, "auth.json"), Target: "/host/auth.json"},
	} {
		_, err := s.enter([]wire.Share{{Name: "1", Path: work}}, []string{system}, []wire.Link{link}, "", nil, func() error {
			t.Errorf("%+v: the command started", link)
			return errors.New("started")
		})
		assert.ErrorContains(t, err, "the link", "%+v", link)
	}
	assert.NoFileExists(t, filepath.Join(dir, "auth.json"))
	assert.NoDirExists(t, work)
}

// openShares returns the shares of the folder root, in which the test
// shares as the host does, without the cover of hide, which needs mount
// privilege.
func openShares(t *testing.T, root string) *shares {
	t.Helper()
	require.NoError(t, os.Mkdir(root, 0o755))
	s := newShares(root, filepath.Join(filepath.Dir(root), "keep"))
	fd, err := openDir(root, false)
	require.NoError(t, err)
	t.Cleanup(func() { closeFD(fd) })
	s.fd = fd
	return s
}

// privateEnv marks the process that runs a test in a mount namespace of its
// own.
const privateEnv = "DAGU_INIT_TEST_PRIVATE_MOUNTS"

// inPrivateMounts reports whether the test runs in a mount namespace of its
// own, as init does in a sandbox. Otherwise it runs the test there, in a
// process of its own, since a view copies the namespace of the thread that
// makes it, which can be any thread of the process. It skips the test where
// the process may not mount, as in CI.
func inPrivateMounts(t *testing.T) bool {
	t.Helper()
	if os.Getenv(privateEnv) != "" {
		return true
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "output"))
	require.NoError(t, err)
	defer func() { _ = out.Close() }()
	// The reaper of the test server reaps every child of the process, so
	// the process starts as a command of the server.
	p, err := testServer.procs.start(func() (int, error) {
		return syscall.ForkExec(os.Args[0], []string{os.Args[0], "-test.run=^" + t.Name() + "$", "-test.v"}, &syscall.ProcAttr{
			Env:   append(os.Environ(), privateEnv+"=1"),
			Files: []uintptr{uintptr(syscall.Stdin), out.Fd(), out.Fd()},
			Sys:   &syscall.SysProcAttr{Setpgid: true, Unshareflags: syscall.CLONE_NEWNS},
		})
	})
	if errors.Is(err, syscall.EPERM) {
		t.Skipf("the test mounts folders, which this process may not: %v", err)
	}
	require.NoError(t, err)
	status := <-p.exited
	output, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	require.Equal(t, 0, status.ExitStatus(), "%s", output)
	return false
}

// fileSystem returns a folder on a file system of the test.
func fileSystem(t *testing.T) string {
	t.Helper()
	root := tempDir(t)
	require.NoError(t, unix.Mount("tmpfs", root, "tmpfs", 0, ""))
	t.Cleanup(func() { _ = unix.Unmount(root, unix.MNT_DETACH) })
	return root
}

// hiddenShares returns the shares of the folder root, a file system of its
// own and hidden as in a sandbox, and a function that returns the path at
// which the test shares under a name as the host does.
func hiddenShares(t *testing.T, root string) (*shares, func(name string) string) {
	t.Helper()
	require.NoError(t, os.Mkdir(root, 0o755))
	require.NoError(t, unix.Mount("tmpfs", root, "tmpfs", 0, ""))
	s := newShares(root, filepath.Join(filepath.Dir(root), "keep"))
	require.NoError(t, s.hide())
	t.Cleanup(func() {
		for _, fd := range []int{s.stage, s.fd, s.slots} {
			closeFD(fd)
		}
	})
	return s, func(name string) string { return filepath.Join(fdPath(s.fd), name) }
}

// rootDir returns the root folder as O_PATH.
func rootDir(t *testing.T) int {
	t.Helper()
	fd, err := openDir("/", false)
	require.NoError(t, err)
	t.Cleanup(func() { closeFD(fd) })
	return fd
}

// mountCount returns how many mounts the namespace of the calling thread
// has at p and below it.
func mountCount(t *testing.T, p string) int {
	t.Helper()
	info, err := os.ReadFile("/proc/thread-self/mountinfo")
	require.NoError(t, err)
	n := 0
	for line := range strings.Lines(string(info)) {
		point := strings.Fields(line)[4]
		if point == p || strings.HasPrefix(point, p+"/") {
			n++
		}
	}
	return n
}

func assertContent(t *testing.T, p, want string) {
	t.Helper()
	got, err := os.ReadFile(p)
	if assert.NoError(t, err) {
		assert.Equal(t, want, string(got))
	}
}

// TestShares checks that a command sees each share at its path, where a
// path that shows a share already gets no other mount, and no other share,
// and that the folder of shares is empty for every command.
func TestShares(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	require.NoError(t, os.MkdirAll(host("1/out"), 0o755))
	require.NoError(t, os.WriteFile(host("1/old"), nil, 0o600))
	require.NoError(t, os.WriteFile(host("output1"), []byte("old"), 0o600))
	// A file in a folder of its own, as the VM on a Mac shares a file.
	require.NoError(t, os.Mkdir(host("file1"), 0o755))
	require.NoError(t, os.WriteFile(host("file1/file"), nil, 0o600))
	// The same folder under another name, and a folder below it. Init finds
	// the shares on the stage.
	for name, source := range map[string]string{"same": "1", "below": "1/out"} {
		require.NoError(t, os.Mkdir(host(name), 0o755))
		require.NoError(t, s.onStage(func() error { return unix.Mount(host(source), host(name), "", unix.MS_BIND, "") }))
	}
	require.NoError(t, os.Mkdir(host("other"), 0o755))
	require.NoError(t, os.WriteFile(host("other/secret"), nil, 0o600))
	sandbox := filepath.Join(root, "sandbox")
	work, output := filepath.Join(sandbox, "work"), filepath.Join(sandbox, "runs", "output")
	inFolder := filepath.Join(sandbox, "runs", "in-folder")

	list := []wire.Share{
		{Name: "below", Path: filepath.Join(work, "out")},
		{Name: "same", Path: work},
		{Name: "1", Path: work},
		{Name: "output1", Path: output},
		{Name: "file1/file", Path: inFolder},
	}
	v, err := s.enter(list, nil, nil, "", nil, func() error {
		assert.FileExists(t, filepath.Join(work, "old"))
		assertContent(t, output, "old")
		assert.NoError(t, os.WriteFile(inFolder, []byte("written"), 0o600))
		assert.Equal(t, 3, mountCount(t, sandbox), "a path that shows a share got a mount")
		names, err := os.ReadDir(s.root)
		assert.NoError(t, err)
		assert.Empty(t, names, "the command sees the folder of shares")
		return nil
	})
	require.NoError(t, err)
	defer s.leave(v)
	assertContent(t, host("file1/file"), "written")

	names, err := os.ReadDir(s.root)
	require.NoError(t, err)
	assert.Empty(t, names, "a command without shares sees the folder of shares")
	assert.NoFileExists(t, filepath.Join(work, "old"), "a command without shares sees one")
}

// TestHidden checks that a command sees an empty folder that no program can
// write to at each hidden path: over a folder of the sandbox, over a share
// at that path, and where the sandbox has nothing. Once the command ended,
// the folder of the sandbox shows its files again, and the folder that init
// made is gone. A file or a symbolic link at a hidden path fails the view.
func TestHidden(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	require.NoError(t, os.Mkdir(host("1"), 0o755))
	require.NoError(t, os.WriteFile(host("1/settings"), []byte("shared"), 0o600))
	sandbox := filepath.Join(root, "sandbox")
	system, shared, made := filepath.Join(sandbox, "system"), filepath.Join(sandbox, "shared"), filepath.Join(sandbox, "made")
	require.NoError(t, os.MkdirAll(system, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(system, "settings"), []byte("system"), 0o600))

	hidden := []string{system, shared, made}
	v, err := s.enter([]wire.Share{{Name: "1", Path: shared}}, hidden, nil, "", nil, func() error {
		for _, p := range hidden {
			names, err := os.ReadDir(p)
			assert.NoError(t, err, p)
			assert.Empty(t, names, p)
			assert.ErrorIs(t, os.WriteFile(filepath.Join(p, "added"), nil, 0o600), unix.EROFS, p)
		}
		return nil
	})
	require.NoError(t, err)
	s.leave(v)
	assertContent(t, filepath.Join(system, "settings"), "system")
	assertContent(t, host("1/settings"), "shared")
	assert.NoDirExists(t, made, "the folder that init made outlived the command")

	file, link := filepath.Join(sandbox, "file"), filepath.Join(sandbox, "link")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.NoError(t, os.Symlink(system, link))
	for _, p := range []string{file, link} {
		_, err := s.enter(nil, []string{p}, nil, "", nil, func() error {
			t.Errorf("%s: the command started", p)
			return errors.New("started")
		})
		assert.ErrorContains(t, err, p+" is in the way", p)
	}
}

// TestSharesEnd checks that the shares of a command end with it, the
// folders made for them once no command needs them, and that a process
// that the command left keeps what it holds open of a share.
func TestSharesEnd(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	for _, name := range []string{"1", "2"} {
		require.NoError(t, os.Mkdir(host(name), 0o755))
		require.NoError(t, os.WriteFile(host(name+"/file"), []byte(name), 0o600))
	}
	sandbox := filepath.Join(root, "sandbox")
	work, other := filepath.Join(sandbox, "work"), filepath.Join(sandbox, "other")
	sh, err := exec.LookPath("sh")
	require.NoError(t, err)
	// start runs a command with list that holds the file of its working
	// directory open, and returns a path that shows p as the command does.
	start := func(list []wire.Share) (*view, func(p string) string) {
		t.Helper()
		var p *proc
		v, err := s.enter(list, nil, nil, "", nil, func() (err error) {
			p, err = testServer.procs.start(func() (int, error) {
				return syscall.ForkExec(sh, []string{"sh", "-c", "exec 3<" + filepath.Join(work, "file") + " && exec sleep 1000"},
					&syscall.ProcAttr{Sys: &syscall.SysProcAttr{Setpgid: true}})
			})
			return err
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			testServer.procs.signal(p, syscall.SIGKILL)
			<-p.exited
		})
		require.Eventually(t, func() bool {
			_, err := os.Stat(fmt.Sprintf("/proc/%d/fd/3", p.pid))
			return err == nil
		}, 5*time.Second, 10*time.Millisecond)
		return v, func(path string) string { return fmt.Sprintf("/proc/%d/%s", p.pid, path) }
	}

	v1, in1 := start([]wire.Share{{Name: "1", Path: work}})
	v2, in2 := start([]wire.Share{{Name: "1", Path: work}, {Name: "2", Path: other}})
	assert.NoFileExists(t, in1("root"+filepath.Join(other, "file")), "a command sees the share of another")

	// The first command ended, and left its process running.
	s.leave(v1)
	assert.NoFileExists(t, in1("root"+filepath.Join(work, "file")), "the share stays after its command")
	assertContent(t, in1("fd/3"), "1")
	assertContent(t, in2("root"+filepath.Join(work, "file")), "1")
	assert.DirExists(t, work, "the folder of a share that a command uses was removed")

	s.leave(v2)
	assertContent(t, in2("fd/3"), "1")
	assert.NoDirExists(t, sandbox)

	// A folder in which a program put a file stays.
	v3, _ := start([]wire.Share{{Name: "1", Path: work}})
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "left"), nil, 0o600))
	s.leave(v3)
	assert.NoDirExists(t, work)
	assert.FileExists(t, filepath.Join(sandbox, "left"))
}

// TestExcludedAfterEnd checks that a process that a command left, which
// holds the working directory, finds the folder of the sandbox at an
// excluded path also once the command ended, and not the host's: both where
// init made the mount point, which it removes then, and where the sandbox
// had it, which stays.
func TestExcludedAfterEnd(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	require.NoError(t, os.MkdirAll(host("1/node_modules"), 0o755))
	require.NoError(t, os.WriteFile(host("1/node_modules/host"), nil, 0o600))
	sh, err := exec.LookPath("sh")
	require.NoError(t, err)
	for name, had := range map[string]bool{"made": false, "had": true} {
		work := filepath.Join(root, name, "work")
		if had {
			require.NoError(t, os.MkdirAll(work, 0o755))
		}
		var p *proc
		v, err := s.enter([]wire.Share{{Name: "1", Path: work}}, nil, nil, work, []string{"node_modules"}, func() (err error) {
			p, err = testServer.procs.start(func() (int, error) {
				return syscall.ForkExec(sh, []string{"sh", "-c", "exec sleep 1000"},
					&syscall.ProcAttr{Dir: work, Sys: &syscall.SysProcAttr{Setpgid: true}})
			})
			return err
		})
		require.NoError(t, err, name)
		t.Cleanup(func() {
			testServer.procs.signal(p, syscall.SIGKILL)
			<-p.exited
		})
		excluded := fmt.Sprintf("/proc/%d/cwd/node_modules", p.pid)
		require.NoError(t, os.WriteFile(filepath.Join(excluded, "sandbox"), nil, 0o600), name)

		s.leave(v)
		if had {
			assert.DirExists(t, work)
		} else {
			assert.NoDirExists(t, work)
		}
		assert.FileExists(t, filepath.Join(excluded, "sandbox"), "%s: the process lost the folder of the sandbox", name)
		assert.NoFileExists(t, filepath.Join(excluded, "host"), "%s: the process finds the host's folder", name)
	}
}

// TestExcludedHeldOutside checks that a process outside the view of a
// command, which holds the working directory of the command, finds the
// folder of the sandbox at an excluded path also once the view ended, and
// not the host's. The process holds the folder as one that the command left
// in a user and mount namespace of its own does.
func TestExcludedHeldOutside(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	require.NoError(t, os.MkdirAll(host("1/node_modules"), 0o755))
	require.NoError(t, os.WriteFile(host("1/node_modules/host"), nil, 0o600))
	work := filepath.Join(root, "work")
	sleep, err := exec.LookPath("sleep")
	require.NoError(t, err)
	var p *proc
	var viewNS string
	v, err := s.enter([]wire.Share{{Name: "1", Path: work}}, nil, nil, work, []string{"node_modules"}, func() error {
		var err error
		if viewNS, err = os.Readlink("/proc/thread-self/ns/mnt"); err != nil {
			return err
		}
		held, err := os.Open(work)
		if err != nil {
			return err
		}
		defer func() { _ = held.Close() }()
		p, err = testServer.procs.start(func() (int, error) {
			return syscall.ForkExec(sleep, []string{"sleep", "1000"}, &syscall.ProcAttr{
				Files: []uintptr{0, 1, 2, held.Fd()},
				Sys:   &syscall.SysProcAttr{Setpgid: true, Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS},
			})
		})
		return err
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		testServer.procs.signal(p, syscall.SIGKILL)
		<-p.exited
	})
	excluded := fmt.Sprintf("/proc/%d/fd/3/node_modules", p.pid)
	require.NoError(t, os.WriteFile(filepath.Join(excluded, "sandbox"), nil, 0o600))

	s.leave(v)
	// The view ends with the last thread in it.
	require.Eventually(t, func() bool { return !inNamespace(t, viewNS) }, 5*time.Second, 10*time.Millisecond)
	assert.FileExists(t, filepath.Join(excluded, "sandbox"), "the process lost the folder of the sandbox")
	assert.NoFileExists(t, filepath.Join(excluded, "host"), "the process finds the host's folder")
}

// inNamespace reports whether a thread of the process is in the mount
// namespace ns, as /proc names it.
func inNamespace(t *testing.T, ns string) bool {
	t.Helper()
	tasks, err := os.ReadDir("/proc/self/task")
	require.NoError(t, err)
	for _, task := range tasks {
		if link, err := os.Readlink("/proc/self/task/" + task.Name() + "/ns/mnt"); err == nil && link == ns {
			return true
		}
	}
	return false
}

// TestSharesRemoved checks that a share of a folder or a file that the
// host removed fails, and leaves nothing made for it.
func TestSharesRemoved(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	s, host := hiddenShares(t, filepath.Join(root, "shares"))
	sandbox := filepath.Join(root, "sandbox")
	for name, folder := range map[string]bool{"removed": true, "removedFile": false} {
		removed := filepath.Join(root, name)
		if folder {
			require.NoError(t, os.Mkdir(removed, 0o755))
			require.NoError(t, os.Mkdir(host(name), 0o755))
		} else {
			require.NoError(t, os.WriteFile(removed, nil, 0o600))
			require.NoError(t, os.WriteFile(host(name), nil, 0o600))
		}
		require.NoError(t, s.onStage(func() error { return unix.Mount(removed, host(name), "", unix.MS_BIND, "") }))
		require.NoError(t, os.Remove(removed))
		_, err := s.enter([]wire.Share{{Name: name, Path: filepath.Join(sandbox, "work", name)}}, nil, nil, "", nil, func() error {
			t.Error("the command started")
			return errors.New("started")
		})
		assert.ErrorContains(t, err, "the host removed what it shared as "+name)
		assert.NoDirExists(t, sandbox)
	}
}

// TestBindExcluded checks that an excluded folder starts empty, keeps what a
// command left for the next command in the same folder only, and leaves the
// host's folder as it was.
func TestBindExcluded(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	dir := fileSystem(t)
	keep, root := filepath.Join(dir, "keep"), rootDir(t)
	work, other := filepath.Join(dir, "work"), filepath.Join(dir, "other")
	for _, dir := range []string{work, other} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "node_modules", "host"), nil, 0o600))
	}
	host, err := os.Open(filepath.Join(work, "node_modules"))
	require.NoError(t, err)
	defer func() { _ = host.Close() }()

	mustBindExcluded(t, root, keep, work, []string{"node_modules"})
	assert.NoFileExists(t, filepath.Join(work, "node_modules", "host"))
	require.NoError(t, os.WriteFile(filepath.Join(work, "node_modules", "left"), nil, 0o600))
	names, err := host.Readdirnames(-1)
	require.NoError(t, err)
	assert.Equal(t, []string{"host"}, names, "the host's folder changed")

	mustBindExcluded(t, root, keep, other, []string{"node_modules"})
	assert.NoFileExists(t, filepath.Join(other, "node_modules", "left"))

	require.NoError(t, unix.Unmount(filepath.Join(work, "node_modules"), 0))
	mustBindExcluded(t, root, keep, work, []string{"node_modules"})
	assert.FileExists(t, filepath.Join(work, "node_modules", "left"))
}

// TestBindExcludedByPath checks that the sandbox keeps one folder for each
// excluded path, which a command finds whatever its working directory.
func TestBindExcludedByPath(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	dir := fileSystem(t)
	keep, root := filepath.Join(dir, "keep"), rootDir(t)
	work := filepath.Join(dir, "work")
	web := filepath.Join(work, "web")
	for _, dir := range []string{work, web} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755))
	}
	unmount := func(dirs ...string) {
		for _, dir := range dirs {
			require.NoError(t, unix.Unmount(filepath.Join(dir, "node_modules"), 0))
		}
	}

	mustBindExcluded(t, root, keep, work, []string{"node_modules", "web/node_modules"})
	require.NoError(t, os.WriteFile(filepath.Join(work, "node_modules", "top"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(web, "node_modules", "web"), nil, 0o600))
	unmount(web, work)

	mustBindExcluded(t, root, keep, web, []string{"node_modules"})
	assertNames(t, filepath.Join(web, "node_modules"), "web")
	unmount(web)
	mustBindExcluded(t, root, keep, work, []string{"node_modules"})
	assertNames(t, filepath.Join(work, "node_modules"), "top")
}

// TestBindExcludedGone checks that an excluded folder that is gone when the
// command starts is left out, and the others are the sandbox's.
func TestBindExcludedGone(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	dir := fileSystem(t)
	keep, root := filepath.Join(dir, "keep"), rootDir(t)
	work := filepath.Join(dir, "work")
	require.NoError(t, os.MkdirAll(filepath.Join(work, "node_modules"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(work, "node_modules", "host"), nil, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(work, "tmp"), 0o755))

	bound, err := bindExcluded(root, keep, work, []string{"gone/node_modules", "node_modules", "tmp/node_modules"})
	require.NoError(t, err)
	require.Len(t, bound, 1)
	assert.Equal(t, filepath.Join(work, "node_modules"), bound[0].path)
	assertNames(t, filepath.Join(work, "node_modules"))
	assert.NoDirExists(t, filepath.Join(work, "tmp", "node_modules"))
}

// mustBindExcluded calls bindExcluded, which must succeed.
func mustBindExcluded(t *testing.T, base int, root, dir string, exclude []string) {
	t.Helper()
	_, err := bindExcluded(base, root, dir, exclude)
	require.NoError(t, err)
}

// assertNames asserts that the folder dir holds names only.
func assertNames(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	assert.Equal(t, names, got)
}
