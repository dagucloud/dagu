// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/sandbox/wire"
	"github.com/dagucloud/dagu/v3/internal/upgrade"
)

// TestLinkedExecutable checks that a Dagu that runs through a symbolic link
// in another folder, as Homebrew installs it, finds the programs of
// sandboxes beside its file.
func TestLinkedExecutable(t *testing.T) {
	requireHost(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.Symlink(exe, link))
	out, err := exec.Command(link, checkMode, host.Dir).CombinedOutput()
	assert.NoError(t, err, string(out))
}

// TestProgramsOfOtherRelease checks that a step of a dagu without the
// programs of its release beside it, or with those of another one, fails
// with what dagu sandbox check reports, before Dagu makes a folder for the
// sandbox or pulls its image.
func TestProgramsOfOtherRelease(t *testing.T) {
	requireHost(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	exe, err = filepath.EvalSymlinks(exe)
	require.NoError(t, err)
	tests := []struct {
		name string
		// programs fills the folder of programs dir.
		programs func(t *testing.T, dir string)
	}{
		{name: "Missing", programs: func(*testing.T, string) {}},
		{
			// Each program file of this release has other bytes.
			name: "OtherRelease",
			programs: func(t *testing.T, dir string) {
				ours := filepath.Join(filepath.Dir(exe), sandbox.ProgramsDir)
				entries, err := os.ReadDir(ours)
				require.NoError(t, err)
				require.NoError(t, os.Mkdir(dir, 0o700))
				for _, e := range entries {
					path := filepath.Join(dir, e.Name())
					if e.IsDir() {
						require.NoError(t, os.Symlink(filepath.Join(ours, e.Name()), path))
					} else {
						require.NoError(t, os.WriteFile(path, []byte("another release"), 0o700))
					}
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			dagu := filepath.Join(bin, "dagu")
			data, err := os.ReadFile(exe)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(dagu, data, 0o700))
			// The marker of the .deb package names the install, so the fix
			// in the error does not depend on the host that runs the test.
			marker := []byte(upgrade.InstallMethodApt.String() + "\n")
			require.NoError(t, os.WriteFile(filepath.Join(bin, "install-owner"), marker, 0o600))
			tt.programs(t, filepath.Join(bin, sandbox.ProgramsDir))

			h := host
			h.Dir = t.TempDir()
			req := named("programs")
			req.Log = nil
			config, err := json.Marshal(clientConfig{Host: h, Request: req, Script: "true"})
			require.NoError(t, err)
			cmd := exec.Command(dagu, clientMode)
			cmd.Stdin = bytes.NewReader(config)
			out, err := cmd.CombinedOutput()
			require.Error(t, err)
			assert.Contains(t, string(out), "this host cannot start a sandbox:\n- dagu runs sandboxes only with the programs of its own release")
			assert.Contains(t, string(out), "Install the package of Dagu again with them: sudo apt-get install --reinstall dagu")
			made, err := os.ReadDir(h.Dir)
			require.NoError(t, err)
			assert.Empty(t, made, "nothing is in the folder of sandboxes")
		})
	}
}

// TestOwnerOfOtherBuild checks that an owner does not serve the process that
// started it when they are of different builds of Dagu, as when the
// executable at the path of Dagu changed since that process started, and
// tells why. It starts no sandbox.
func TestOwnerOfOtherBuild(t *testing.T) {
	config, err := json.Marshal(map[string]string{"dir": t.TempDir(), "images": t.TempDir(), "build": "another-build"})
	require.NoError(t, err)
	var out bytes.Buffer
	err = owner.Serve(bytes.NewReader(config), nopCloser{&out})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "another-build")
	assert.Contains(t, out.String(), "the executable of dagu changed since that process started")
}

// nopCloser is a writer with a Close that does nothing.
type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// TestKeptFiles checks that a sandbox that stopped after it was idle comes
// back with its files as it saved them: their owners, and what was deleted.
func TestKeptFiles(t *testing.T) {
	requireHost(t)
	sb := open(t, named("kept"))
	mustSh(t, sb, "echo kept > /root/file && chown 123:456 /root/file && rm /etc/motd && echo kept > /tmp/file")
	closeAndStop(t, sb, namedDir("kept"))
	assert.Empty(t, sandboxProcesses(namedDir("kept")), "no process of the sandbox is left")

	sb = open(t, named("kept"))
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "123:456 kept", mustSh(t, sb, "stat -c %u:%g /root/file | tr '\\n' ' '; cat /root/file"))
	assert.Equal(t, "gone", mustSh(t, sb, "test -e /etc/motd || echo gone"))
	assert.Equal(t, "kept", mustSh(t, sb, "cat /tmp/file"))
}

// TestLinkedDir checks that a sandbox starts when a symbolic link leads to
// the folder of the sandboxes, as when the data directory of Dagu is on
// another disk.
func TestLinkedDir(t *testing.T) {
	requireHost(t)
	linked := host
	linked.Dir = filepath.Join(t.TempDir(), "sandboxes")
	require.NoError(t, os.Symlink(host.Dir, linked.Dir))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := client.Open(ctx, linked, named("linked-dir"))
	require.NoError(t, err)
	defer func() { _ = sb.Close() }()

	assert.Equal(t, "in the sandbox", mustSh(t, sb, "echo in the sandbox"))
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

// TestReadOnlyShare checks that a program of the sandbox can read and run
// the files of a read-only share, and can change none of them, while it
// changes a writable share of the same command.
func TestReadOnlyShare(t *testing.T) {
	requireHost(t)
	tools := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tools, "tool"), []byte("#!/bin/sh\necho tool ran\n"), 0o755))
	dir := t.TempDir()
	sb := open(t, named("read-only-share"))
	defer func() { _ = sb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	script := tools + "/tool > ran; echo changed > " + tools + "/tool; touch " + tools + "/added; true"
	cmd, err := sb.Command(ctx, client.Access{Shares: []client.Share{{Path: dir}, {Path: tools, ReadOnly: true}}}, "/bin/sh", "-c", script)
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), dir, &out, &out
	require.NoError(t, cmd.Run(), out.String())

	assert.Contains(t, out.String(), readOnlyRefusal)
	ran, err := os.ReadFile(filepath.Join(dir, "ran"))
	require.NoError(t, err)
	assert.Equal(t, "tool ran\n", string(ran))
	tool, err := os.ReadFile(filepath.Join(tools, "tool"))
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho tool ran\n", string(tool))
	assert.NoFileExists(t, filepath.Join(tools, "added"))
}

// TestHidden checks that a command sees an empty folder that no program can
// write to at each hidden path, where the sandbox has a folder or nothing,
// while the other commands see the folder of the sandbox. A file at a
// hidden path fails the start, and the error names it.
func TestHidden(t *testing.T) {
	requireHost(t)
	sb := open(t, named("hidden"))
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "mkdir -p /etc/hidden && echo kept > /etc/hidden/settings && touch /etc/in-the-way")

	run := func(hidden ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		script := `for dir in "$@"; do ls -A "$dir"; touch "$dir/added"; done; true`
		cmd, err := sb.Command(ctx, client.Access{}, "/bin/sh", append([]string{"-c", script, "sh"}, hidden...)...)
		require.NoError(t, err)
		var out bytes.Buffer
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.Hidden = sb.Env(), "/", &out, &out, hidden
		err = cmd.Run()
		return out.String(), err
	}
	out, err := run("/etc/hidden", "/etc/made")
	require.NoError(t, err, out)
	assert.NotContains(t, out, "settings")
	assert.Equal(t, 2, strings.Count(out, "Read-only file system"), out)
	assert.Equal(t, "kept\ngone", mustSh(t, sb, "cat /etc/hidden/settings; ls /etc/hidden/added /etc/made 2>/dev/null || echo gone"))

	_, err = run("/etc/in-the-way")
	assert.ErrorContains(t, err, "/etc/in-the-way is in the way")
}

// TestServices checks that a program of the sandbox reaches a service of its
// command on 127.0.0.1 without the network of the sandbox, and no other port
// of the host.
func TestServices(t *testing.T) {
	requireHost(t)
	serve := func(text string) int {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().(*net.TCPAddr).Port
	}
	first, second, other := serve("first"), serve("second"), serve("other")
	req := named("services")
	req.Sandbox.Network = []string{}
	sb := open(t, req)
	defer func() { _ = sb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	get := "wget -q -T 10 -O - http://127.0.0.1:%d; echo;"
	cmd, err := sb.Command(ctx, client.Access{Services: []int{first, second}}, "/bin/sh", "-c",
		fmt.Sprintf(get+get+get, first, second, other))
	require.NoError(t, err)
	var out, errOut bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), "/", &out, &errOut
	require.NoError(t, cmd.Run(), errOut.String())
	assert.Equal(t, "first\nsecond\n\n", out.String())
	assert.Contains(t, errOut.String(), "refused")

	_, err = sh(t, sb, fmt.Sprintf("wget -q -T 10 -O - http://127.0.0.1:%d", first))
	assert.Error(t, err, "a service outlived its command")
}

// TestLookUp checks that a look-up finds a program of the image by its name
// and by its path, and one of a share of the command in its PATH, but no
// other program of the host.
func TestLookUp(t *testing.T) {
	requireHost(t)
	tools := t.TempDir()
	shared := filepath.Join(tools, "shared-tool")
	require.NoError(t, os.WriteFile(shared, nil, 0o755))
	other := filepath.Join(t.TempDir(), "other-tool")
	require.NoError(t, os.WriteFile(other, nil, 0o755))
	sb := open(t, named("look-up"))
	defer func() { _ = sb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd, err := sb.Command(ctx, client.Access{Shares: writable([]string{tools})}, "sh")
	require.NoError(t, err)
	cmd.Env, cmd.Dir = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin:" + tools}, "/"
	paths, err := cmd.LookUp("sh", "/bin/sh", "no-such-tool", "shared-tool", other)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh", "/bin/sh", "", shared, ""}, paths)
}

// TestShareTarget checks that no program can put anything in the folder of
// shares, with or without a share of its own, so that none stops a later share
// or points one at a file of the host.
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
	plant := "mkdir /.dagu/shares/1 && ln -s " + victim + " /.dagu/shares/2"
	for _, shares := range [][]string{nil, {t.TempDir()}} {
		out, err := sh(t, sb, plant, shares...)
		require.Error(t, err)
		assert.Contains(t, out, "Read-only file system")
	}
	assert.Equal(t, "folder file", mustSh(t, sb, "cat in "+file+" && echo changed > "+file, dir, file))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "changed\n", string(data))
	data, err = os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "intact", string(data))
}

// TestShareAfterRemoval checks that a sandbox gets a later share once the
// host removed a folder that it shared before, as Dagu removes the work
// folder of a run that ended.
func TestShareAfterRemoval(t *testing.T) {
	requireHost(t)
	gone, later := filepath.Join(t.TempDir(), "gone"), t.TempDir()
	require.NoError(t, os.Mkdir(gone, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(later, "in"), []byte("later"), 0o600))
	sb := open(t, named("share-after-removal"))
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "true", gone)
	require.NoError(t, os.Remove(gone))
	assert.Equal(t, "later", mustSh(t, sb, "cat in", later))
}

// TestShareRemade checks that a sandbox that runs gets a share of a folder
// that the host removed and made again at the same path, as Dagu downloads
// a build of an agent CLI again once it deleted the build for space.
func TestShareRemade(t *testing.T) {
	requireHost(t)
	dir := filepath.Join(t.TempDir(), "remade")
	sb := open(t, named("share-remade"))
	defer func() { _ = sb.Close() }()
	runTool := func(text string) {
		t.Helper()
		require.NoError(t, os.Mkdir(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\necho "+text+"\n"), 0o755))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd, err := sb.Command(ctx, client.Access{Shares: []client.Share{{Path: dir, ReadOnly: true}}}, dir+"/tool")
		require.NoError(t, err)
		var out bytes.Buffer
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), "/", &out, &out
		require.NoError(t, cmd.Run(), out.String())
		assert.Equal(t, text+"\n", out.String())
	}
	runTool("first")
	require.NoError(t, os.RemoveAll(dir))
	// The VM of a Mac trusts what it knows of a shared folder for up to a
	// second. Past that, the sandbox finds the old folder gone.
	time.Sleep(2 * time.Second)
	runTool("remade")
}

// TestShareLink checks that no path is shared through a symbolic link: a
// program in one sandbox can make a link in a shared folder, which must not
// lead a later share, of another sandbox, out to another folder of the
// host.
func TestShareLink(t *testing.T) {
	requireHost(t)
	// The error names the link by the path that the host's links lead to.
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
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

// TestLinkToHost checks that a symbolic link in a shared folder that names
// a file of the host, by its path or relative to the folder, leads to that
// path in the sandbox, where the file is not.
func TestLinkToHost(t *testing.T) {
	requireHost(t)
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("a file of the host"), 0o600))
	dir := t.TempDir()
	relative, err := filepath.Rel(dir, secret)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "absolute")))
	require.NoError(t, os.Symlink(relative, filepath.Join(dir, "relative")))
	sb := open(t, named("link-to-host"))
	defer func() { _ = sb.Close() }()
	for _, link := range []string{"absolute", "relative"} {
		out, err := sh(t, sb, "cat "+link, dir)
		require.Error(t, err, link)
		assert.Contains(t, out, "No such file or directory", link)
		assert.NotContains(t, out, "a file of the host", link)
	}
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
			sb, err := client.Open(context.Background(), host, req)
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

// TestSettings checks that a step with other limits gets the sandbox
// restarted with its files, and that a step that waits for the sandbox to
// be idle gets it before later steps with the current settings.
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
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "1", mustSh(t, sb, "nproc"))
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
	sb, err := client.Open(ctx, host, req)
	require.NoError(t, err)
	assert.Equal(t, "mirror.gcr.io\ngcr.io", mustSh(t, sb, reached+"; echo kept > /root/file"))
	require.NoError(t, sb.Close())

	sb, err = client.Open(ctx, denying, req)
	require.NoError(t, err)
	assert.Equal(t, "gcr.io", mustSh(t, sb, reached))
	require.NoError(t, sb.Close())

	req.Sandbox.Network = []string{}
	sb, err = client.Open(ctx, denying, req)
	require.NoError(t, err)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "kept", mustSh(t, sb, reached+"; cat /root/file"))
}

// TestHostInternal checks that host.internal leads to the loopback
// interface of the host on the port that network lists, and on no other,
// and that "*" beside it reaches public addresses.
func TestHostInternal(t *testing.T) {
	requireHost(t)
	listed, other := listenLoopback(t), listenLoopback(t)
	req := named("host-internal")
	req.Sandbox.Network = []string{"*", "host.internal:" + listed}
	sb := open(t, req)
	defer func() { _ = sb.Close() }()

	out := mustSh(t, sb, "nc -z -w 5 host.internal "+listed+" && echo listed; "+
		"nc -z -w 5 host.internal "+other+" || echo other refused; "+
		"nc -z -w 5 mirror.gcr.io 443 && echo public")
	assert.Equal(t, "listed\nother refused\npublic", out)
}

// listenLoopback listens on a port of 127.0.0.1 until the test ends, and
// returns the port.
func listenLoopback(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	_, port, err := net.SplitHostPort(l.Addr().String())
	require.NoError(t, err)
	return port
}

// TestCommandDescriptors checks that a command holds no descriptor of init
// but its input and its outputs: one of the TCP/IP stack of init would let
// it end the network of the sandbox.
func TestCommandDescriptors(t *testing.T) {
	requireHost(t)
	sb := open(t, named("descriptors"))
	defer func() { _ = sb.Close() }()
	// The shell does not exec ls, which would list its own directory too.
	assert.Equal(t, "0\n1\n2", mustSh(t, sb, "ls /proc/$$/fd; true"))
}

// TestNameRule checks that a name that breaks the rule of Spec 117 fails
// before a sandbox starts.
func TestNameRule(t *testing.T) {
	requireHost(t)
	_, err := client.Open(context.Background(), host, named("Not_A_Name"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Not_A_Name")
	assert.NoDirExists(t, namedDir("Not_A_Name"))
}

// TestInContainer checks that a Dagu in a container runs no sandbox,
// whatever the container allows: Check and a step name only that, and the
// step makes nothing on the host. Kubernetes sets KUBERNETES_SERVICE_HOST in
// each container of a pod.
func TestInContainer(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	pod := host
	pod.Dir = filepath.Join(t.TempDir(), "sandboxes")
	want := []sandbox.Need{{
		What: "Dagu runs in a container, where no sandbox runs, whatever the container allows.",
		Fix:  "Run the sandboxed steps with Dagu installed on a Linux host or a Mac, as the server or as a worker.",
	}}

	var checkErr *sandbox.HostError
	require.ErrorAs(t, client.Check(pod), &checkErr)
	assert.Equal(t, want, checkErr.Missing)

	_, err := client.Open(context.Background(), pod, named("dev"))
	var stepErr *sandbox.HostError
	require.ErrorAs(t, err, &stepErr)
	assert.Equal(t, want, stepErr.Missing)
	assert.NoDirExists(t, pod.Dir)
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

	retired, err := owner.LeaseAsBuild(namedDir("build"), "another-build")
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
// sandbox with the files that it kept, as afterOwnerKill tells, and hears
// that they may lack changes.
func TestKillOwner(t *testing.T) {
	requireHost(t)
	req := named("kill-owner")
	sb := open(t, req)
	mustSh(t, sb, "echo kept > /root/file")
	closeAndSave(t, sb, namedDir("kill-owner"))

	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	mustSh(t, sb, "echo changed > /root/file")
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
		"The sandbox has the files that it kept, which may lack changes that steps made to them: the sandbox ended before Dagu saved them")
	assert.Contains(t, afterOwnerKill, mustSh(t, next, "cat /root/file"))
}

// TestSetupRecordFollowsFiles checks that the record of a setup is kept and
// lost with the files of the sandbox. After a kill of the owner, a setup
// that ran before the last save is done, and one that ran after it is done
// only where the sandbox kept what it wrote, as setupAfterOwnerKill tells.
func TestSetupRecordFollowsFiles(t *testing.T) {
	requireHost(t)
	req := named("setup-record")
	sb := open(t, req)
	require.NoError(t, runSetup(t, sb, "echo saved > /root/saved"))
	closeAndSave(t, sb, namedDir("setup-record"))

	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	require.NoError(t, runSetup(t, sb, "echo changed > /root/changed"))
	owned := owners(namedDir("setup-record"))
	require.Len(t, owned, 1)
	kill9(t, owned[0])
	eventually(t, 10*time.Second, func() bool { return len(sandboxProcesses(namedDir("setup-record"))) == 0 },
		"no process of the sandbox is left")

	next := open(t, req)
	defer func() { _ = next.Close() }()
	assert.ErrorIs(t, runSetup(t, next, "echo saved > /root/saved"), guest.ErrSetupDone)
	err := runSetup(t, next, "echo changed > /root/changed")
	if setupAfterOwnerKill == nil {
		assert.NoError(t, err)
	} else {
		assert.ErrorIs(t, err, setupAfterOwnerKill)
	}
	assert.Equal(t, "saved\nchanged", mustSh(t, next, "cat /root/saved /root/changed"))
}

// runSetup runs script in sb as a setup named by its text, as a step does.
func runSetup(t *testing.T, sb *client.Sandbox, script string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd, err := sb.Shell(ctx, nil, nil, "/bin/sh", "-e", "-c", script)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(script))
	cmd.Setup = hex.EncodeToString(sum[:])
	return cmd.Run()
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
// was killed. The folder of the host does not exist before.
func TestRunSandbox(t *testing.T) {
	requireHost(t)
	fresh := host
	fresh.Dir = filepath.Join(host.Dir, "fresh")
	req := named("")
	req.Run, req.Attempt = ir.DAGRunRef{Name: "dag", ID: "run-1"}, "attempt-1"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := client.Open(ctx, fresh, req)
	require.NoError(t, err)
	mustSh(t, sb, "true")
	require.NoError(t, sb.Close())
	runs := filepath.Join(fresh.Dir, "runs")
	entries, err := os.ReadDir(runs)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NoError(t, storage.EndRun(ctx, fresh, req.Namespace, req.Run, req.Attempt))
	assert.NoDirExists(t, filepath.Join(runs, entries[0].Name()))
	assert.Empty(t, sandboxProcesses(filepath.Join(runs, entries[0].Name())))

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
	assert.Empty(t, sandboxProcesses(filepath.Join(runs, entries[0].Name())))
}

// TestRunSandboxDefaults checks that steps of a run whose sandboxes are
// written alike share one, also when the defaults of the host change
// between them: the next step finds what the first wrote, in the image
// that the sandbox was made from.
func TestRunSandboxDefaults(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	req := client.Request{
		Namespace: defaultNamespace,
		Run:       ir.DAGRunRef{Name: "dag", ID: "defaults"},
		Attempt:   "attempt-1",
		// The step leaves out image and cpus.
		Sandbox:  ir.Sandbox{Memory: 1 << 30, Disk: 256 << 20},
		Defaults: defaults,
		Log:      io.Discard,
	}
	defer func() { require.NoError(t, storage.EndRun(ctx, host, req.Namespace, req.Run, req.Attempt)) }()
	sb := open(t, req)
	mustSh(t, sb, "echo first > /root/file")
	require.NoError(t, sb.Close())

	req.Defaults.Image, req.Defaults.CPUs = busybox, defaults.CPUs+1
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "first", mustSh(t, sb, "cat /root/file"))
	image, _ := sb.Image()
	assert.Equal(t, alpine, image)
}

// TestMemoryLimit checks that a process that takes the sandbox over its
// memory is killed, that the error of its command names the limit, and
// that the sandbox ends when files in memory, which no kill frees, keep it
// over the limit, with its files saved but those in memory. The next
// command waits for the end.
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
	for _, text := range memoryKill {
		assert.Contains(t, exit.Error(), text)
	}
	assert.Equal(t, "alive", mustSh(t, sb, "echo alive"))

	// The sandbox saves first what no save holds yet: /root/file, and a
	// large file, which makes the save at the limit of gVisor last.
	mustSh(t, sb, "head -c 1048576000 /dev/urandom > /root/big && echo kept > /root/file")
	out, err = fillMemory(t, sb, 1, 300)
	require.Error(t, err, out)
	for _, text := range memoryEnd {
		assert.Contains(t, err.Error(), text)
	}
	awaitLimitEnd(t, dir)
	// The next command waits for the end, and starts the sandbox again
	// without the shared memory.
	assert.Equal(t, "kept 1048576000 "+noSharedMemory,
		mustSh(t, sb, "echo $(cat /root/file) $(stat -c %s /root/big) "+sharedMemory))
	assert.NotContains(t, log.String(), "may lack changes")
}

const (
	// shmMode runs the build of the tests for Linux as a program in a
	// sandbox that writes as many MiB of shared memory of System V as its
	// argument names. The memory outlasts the program, and no kill frees
	// it: only a program that removes it, or the end of the sandbox.
	shmMode = "sandbox-test-shm"
	// sharedMemory tells, in a script, how many segments of shared memory
	// of System V the sandbox has: noSharedMemory for none.
	sharedMemory   = "$(ipcs -m -u | grep 'segments allocated')"
	noSharedMemory = "segments allocated 0"
)

// fillMemory runs a command in sb whose writers each write mib MiB of
// shared memory of System V at once, and then sleeps. It returns the output
// and the error of the command.
func fillMemory(t *testing.T, sb *client.Sandbox, writers, mib int) (string, error) {
	t.Helper()
	program := guestTests(t)
	return sh(t, sb, fmt.Sprintf("for i in $(seq %d); do %s %s %d & done; wait; sleep 60", writers, program, shmMode, mib),
		t.TempDir(), program)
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
		cmd, err := sb.Command(context.Background(), client.Access{}, "/bin/sh", "-c", script)
		require.NoError(t, err)
		var out bytes.Buffer
		var limits []guest.Limit
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), "/", &out, &out
		cmd.Limited = func(l guest.Limit) { limits = append(limits, l) }
		require.Error(t, cmd.Run(), script)
		assert.Contains(t, out.String(), "No space left on device", script)
		require.Len(t, limits, 1, script)
		assert.Equal(t, wire.LimitDisk, limits[0].Kind, script)
		assert.Contains(t, limits[0].Text, "of its disk of 64MiB", script)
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
	_, err := client.Open(ctx, host, smaller)
	require.ErrorContains(t, err, "which stay for a later start")

	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "104857600", mustSh(t, sb, "stat -c %s /root/big"))
}

// TestLargerDisk checks that a sandbox restarted with a larger disk keeps
// its files, and writes past its disk before. The larger disk stays: the
// next start finds what the sandbox wrote on it.
func TestLargerDisk(t *testing.T) {
	requireHost(t)
	req := named("larger-disk")
	req.Sandbox.Disk = 128 << 20
	sb := open(t, req)
	mustSh(t, sb, "dd if=/dev/zero of=/root/big bs=1M count=64 2>/dev/null")
	require.NoError(t, sb.Close())

	req.Sandbox.Disk = 256 << 20
	sb = open(t, req)
	assert.Equal(t, "67108864", mustSh(t, sb, "stat -c %s /root/big && dd if=/dev/zero of=/root/more bs=1M count=128 2>/dev/null"))
	require.NoError(t, sb.Close())

	require.NoError(t, owner.StopAndWait(context.Background(), host, defaultNamespace, "larger-disk"))
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "67108864 134217728", mustSh(t, sb, "stat -c %s /root/big /root/more | xargs"))
}

// TestUnstartedCommand checks that a command that a step does not start
// keeps no other command from starting.
func TestUnstartedCommand(t *testing.T) {
	requireHost(t)
	sb := open(t, named("unstarted"))
	defer func() { _ = sb.Close() }()
	_, err := sb.Command(context.Background(), client.Access{}, "/bin/true")
	require.NoError(t, err)
	assert.Equal(t, "next", mustSh(t, sb, "echo next"))
}

// TestQuickCommands runs many commands that end at once, some while the
// client still sends them the end of their input. Each one reports how it
// ended.
func TestQuickCommands(t *testing.T) {
	requireHost(t)
	sb := open(t, named("quick"))
	defer func() { _ = sb.Close() }()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 150 {
				cmd, err := sb.Command(context.Background(), client.Access{}, "/bin/true")
				if err == nil {
					cmd.Dir = "/"
					err = cmd.Run()
				}
				if !assert.NoError(t, err, "command %d", i) {
					return
				}
			}
		})
	}
	wg.Wait()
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
	sb  *client.Sandbox
	err error
}

func (o opened) get(t *testing.T) *client.Sandbox {
	t.Helper()
	require.NoError(t, o.err)
	return o.sb
}

// openAsync opens the sandbox of req in another goroutine.
func openAsync(req client.Request) <-chan opened {
	ch := make(chan opened, 1)
	go func() {
		sb, err := client.Open(context.Background(), host, req)
		ch <- opened{sb, err}
	}()
	return ch
}

// startSh starts script, which prints a line once it runs, and returns the
// outcome of the command once it ends.
func startSh(t *testing.T, sb *client.Sandbox, script string, shares ...string) <-chan error {
	t.Helper()
	cmd, err := sb.Command(context.Background(), client.Access{Shares: writable(shares)}, "/bin/sh", "-c", script)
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

// closeAndStop ends the lease of sb on the sandbox in dir, and waits until
// the idle sandbox stopped.
func closeAndStop(t *testing.T, sb *client.Sandbox, dir string) {
	t.Helper()
	require.NoError(t, sb.Close())
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(dir)) == 0 },
		"the owner of an idle sandbox ended")
}
