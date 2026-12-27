// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// TestImage checks that a named sandbox keeps the image that it was made
// from: a step with another image fails and names both images and the
// command that deletes the sandbox, with its namespace while namespaces are
// on, and a step without an image uses the sandbox as it is. After a
// deletion, the next step makes the sandbox from its own image.
func TestImage(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	sb := open(t, named("image"))
	mustSh(t, sb, "echo kept > /root/file")
	require.NoError(t, sb.Close())

	other := named("image")
	other.Sandbox.Image = busybox
	_, err := client.Open(ctx, host, other)
	require.ErrorContains(t, err, "the sandbox image was made from the image "+alpine+", not "+busybox)
	require.ErrorContains(t, err, `"dagu sandbox rm image" deletes it`)
	namespaces := host
	namespaces.Namespaces = true
	_, err = client.Open(ctx, namespaces, other)
	require.ErrorContains(t, err, `"dagu sandbox rm --namespace default image" deletes it`)

	team := named("image")
	team.Namespace = storage.Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "team"}
	require.NoError(t, open(t, team).Close())
	team.Sandbox.Image = busybox
	_, err = client.Open(ctx, namespaces, team)
	require.ErrorContains(t, err, `"dagu sandbox rm --namespace team image" deletes it`)
	require.NoError(t, owner.DeleteAndWait(ctx, host, team.Namespace, "image"))

	imageless := named("image")
	imageless.Sandbox.Image = ""
	sb = open(t, imageless)
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"))
	require.NoError(t, sb.Close())

	require.NoError(t, owner.DeleteAndWait(ctx, host, defaultNamespace, "image"))
	sb = open(t, other)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "new\nbusybox", mustSh(t, sb, "test -e /root/file || echo new; test -e /etc/alpine-release || echo busybox"))
}

// TestNamespaceCreatedAgain checks that a namespace created again under the
// name of a deleted one, which has another ID, gets a sandbox of its own,
// without the files of the sandbox of the same name of the deleted one.
// List shows both. The name of the sandbox has the most characters, so that
// the path of a socket in its folder is longer than a Unix socket takes:
// 104 bytes on macOS and 108 on Linux.
func TestNamespaceCreatedAgain(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	name := strings.Repeat("n", 63)
	deleted, created := named(name), named(name)
	deleted.Namespace = storage.Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "team"}
	created.Namespace = storage.Namespace{ID: "7f3c2e10-9a4b-4c5d-8e6f-1a2b3c4d5e6f", Name: "team"}
	require.Greater(t, len(filepath.Join(host.Dir, "named", deleted.Namespace.ID, name, "owner.sock")), 108)

	sb := open(t, deleted)
	mustSh(t, sb, "echo secret > /root/token")
	require.NoError(t, sb.Close())
	sb = open(t, created)
	assert.Equal(t, "missing", mustSh(t, sb, "cat /root/token 2>/dev/null || echo missing"))
	require.NoError(t, sb.Close())

	infos, err := storage.List(ctx, host)
	require.NoError(t, err)
	var namespaces []storage.Namespace
	for _, info := range infos {
		if info.Name == name {
			namespaces = append(namespaces, info.Namespace)
		}
	}
	assert.Equal(t, []storage.Namespace{deleted.Namespace, created.Namespace}, namespaces)
	require.NoError(t, owner.DeleteAndWait(ctx, host, deleted.Namespace, name))
	require.NoError(t, owner.DeleteAndWait(ctx, host, created.Namespace, name))
}

// TestShell checks that a shell makes a sandbox that does not exist with
// the defaults of the host, and says so; that it runs the shell of root in
// /root, with a terminal of its size; that it finds the programs of tools
// after those of the image; that it takes a sandbox that a step uses with
// the settings that it has, without a restart; and that a shell of another
// image is refused.
func TestShell(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	var log syncBuffer
	sb, err := client.OpenShell(ctx, host, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "shell", Log: &log})
	require.NoError(t, err)
	assert.Contains(t, log.String(), "makes the sandbox from "+alpine)
	info := listed(t, "shell")
	assert.Equal(t, []int64{2, 4 << 30, 20 << 30}, []int64{int64(info.CPUs), info.Memory, info.Disk})

	cmd, err := sb.Shell(ctx, nil, []string{"TERM=dumb"}, "/bin/sh", "-c", "pwd; stty size; echo $IS_SANDBOX $TERM")
	require.NoError(t, err)
	cmd.Terminal = &guest.TerminalSize{Rows: 30, Cols: 100}
	var out bytes.Buffer
	cmd.Stdout = &out
	require.NoError(t, cmd.Run())
	assert.Equal(t, "/root\r\n30 100\r\n1 dumb\r\n", out.String())

	tools := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tools, "tool"), []byte("#!/bin/sh\necho tool ran\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tools, "ls"), []byte("#!/bin/sh\necho not the ls of the image\n"), 0o755))
	cmd, err = sb.Shell(ctx, []string{tools}, nil, "/bin/sh", "-c", "tool; ls -d /root")
	require.NoError(t, err)
	out.Reset()
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Run(), out.String())
	assert.Equal(t, "tool ran\n/root\n", out.String())

	// Without a command, it runs the shell that /etc/passwd names for root.
	mustSh(t, sb, "sed -i 's,^root:\\(.*\\):/bin/sh$,root:\\1:/bin/ash,' /etc/passwd")
	cmd, err = sb.Shell(ctx, nil, nil)
	require.NoError(t, err)
	out.Reset()
	cmd.Stdin, cmd.Stdout = strings.NewReader("echo $0\n"), &out
	require.NoError(t, cmd.Run())
	assert.Equal(t, "/bin/ash\n", out.String())
	require.NoError(t, sb.Close())

	// The disk of a sandbox on a Mac does not shrink, so the step leaves its
	// disk out and keeps the one of the shell.
	step := named("shell")
	step.Sandbox.CPUs, step.Sandbox.Disk = 1, 0
	step.Log = &log
	stepSandbox := open(t, step)
	defer func() { _ = stepSandbox.Close() }()
	log.Reset()
	sb, err = client.OpenShell(ctx, host, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "shell", Log: &log})
	require.NoError(t, err)
	defer func() { _ = sb.Close() }()
	assert.Empty(t, log.String())
	assert.Equal(t, "1", mustSh(t, sb, "nproc"))

	_, err = client.OpenShell(ctx, host, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "shell", Image: busybox, Log: &log})
	require.ErrorContains(t, err, "made from the image "+alpine+", not "+busybox)
}

// TestList checks that List shows a named sandbox as its folder tells,
// without an owner: running with the steps that use it, and stopped once
// its owner ended, also by a kill.
func TestList(t *testing.T) {
	requireHost(t)
	req := named("list")
	req.Use = storage.Use{DAG: "build", Run: ir.NewDAGRunRef("nightly", "run-1"), Step: "test"}
	sb := open(t, req)
	mustSh(t, sb, "true")

	info := listed(t, "list")
	assert.Equal(t, storage.StateRunning, info.State)
	assert.Equal(t, alpine, info.Image)
	assert.NotEmpty(t, info.Digest)
	assert.Equal(t, []int64{2, 1 << 30, 256 << 20}, []int64{int64(info.CPUs), info.Memory, info.Disk})
	assert.Equal(t, []storage.Use{req.Use}, info.Uses)

	require.NoError(t, sb.Close())
	eventually(t, time.Minute, func() bool { return len(listed(t, "list").Uses) == 0 }, "the step left the list")
	pids := owners(namedDir("list"))
	require.Len(t, pids, 1)
	kill9(t, pids[0])
	eventually(t, time.Minute, func() bool { return listed(t, "list").State == storage.StateStopped },
		"the sandbox of a killed owner is stopped")
	assert.Empty(t, owners(namedDir("list")), "List started no owner")
}

// TestStopAndDelete checks that a stop and a deletion leave a sandbox in
// use as it is, that a stop keeps the files, and that a deletion of a
// sandbox whose owner runs, and of a stopped one, removes its folder.
func TestStopAndDelete(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	dir := namedDir("manage")
	sb := open(t, named("manage"))
	mustSh(t, sb, "echo kept > /root/file")
	err := owner.StopAndWait(ctx, host, defaultNamespace, "manage")
	require.ErrorIs(t, err, client.ErrInUse)
	assert.EqualError(t, err, "the sandbox is in use: 1 step runs in it")
	require.ErrorIs(t, owner.DeleteAndWait(ctx, host, defaultNamespace, "manage"), client.ErrInUse)
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"), "the sandbox runs on")
	require.NoError(t, sb.Close())

	require.NoError(t, owner.StopAndWait(ctx, host, defaultNamespace, "manage"))
	// The owner ends after its answer.
	eventually(t, time.Minute, func() bool { return len(owners(dir)) == 0 }, "the owner ended")
	assert.Equal(t, storage.StateStopped, listed(t, "manage").State)
	require.NoError(t, owner.StopAndWait(ctx, host, defaultNamespace, "manage"), "a stopped sandbox stops")

	sb = open(t, named("manage"))
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"))
	require.NoError(t, sb.Close())
	require.NoError(t, owner.DeleteAndWait(ctx, host, defaultNamespace, "manage"))
	assert.NoDirExists(t, dir)
	require.ErrorIs(t, owner.DeleteAndWait(ctx, host, defaultNamespace, "manage"), storage.ErrNotFound)
	require.ErrorIs(t, owner.StopAndWait(ctx, host, defaultNamespace, "manage"), storage.ErrNotFound)

	require.NoError(t, open(t, named("manage")).Close())
	require.NoError(t, owner.StopAndWait(ctx, host, defaultNamespace, "manage"))
	require.NoError(t, owner.DeleteAndWait(ctx, host, defaultNamespace, "manage"))
	assert.NoDirExists(t, dir)
}

// TestDeleteRace checks that deletions that come while steps ask for the
// sandbox never take it from a step that got it: every command of the
// steps runs, and each deletion deletes the sandbox, finds it in use, or
// finds none.
func TestDeleteRace(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				sb, err := client.Open(ctx, host, named("race"))
				if !assert.NoError(t, err) {
					return
				}
				out, err := sh(t, sb, "echo ran > /root/file && cat /root/file")
				assert.NoError(t, err, out)
				assert.NoError(t, sb.Close())
				// The steps leave the sandbox idle at times.
				time.Sleep(200 * time.Millisecond)
			}
		})
	}
	deadline := time.Now().Add(3 * time.Minute)
	for deleted := 0; deleted < 3; {
		require.True(t, time.Now().Before(deadline), "3 deletions before the deadline, got %d", deleted)
		err := owner.DeleteAndWait(ctx, host, defaultNamespace, "race")
		switch {
		case err == nil:
			deleted++
		case errors.Is(err, client.ErrInUse), errors.Is(err, storage.ErrNotFound):
		default:
			require.NoError(t, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
}

// TestInUse checks that a stop and a deletion leave a sandbox as it is
// while a shell is open in it, or a step waits for it, and say what uses
// it.
func TestInUse(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	shell, err := client.OpenShell(ctx, host, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "in-use", Log: io.Discard})
	require.NoError(t, err)
	err = owner.StopAndWait(ctx, host, defaultNamespace, "in-use")
	require.ErrorIs(t, err, client.ErrInUse)
	assert.EqualError(t, err, "the sandbox is in use: 1 shell is open in it")

	// A step with other settings than the shell's waits until it ended.
	// The disk of a sandbox on a Mac does not shrink, so the step leaves its
	// disk out and keeps the one of the shell.
	var log syncBuffer
	step := named("in-use")
	step.Sandbox.CPUs, step.Sandbox.Disk = 1, 0
	step.Log = &log
	waiting := openAsync(step)
	eventually(t, time.Minute, func() bool { return strings.Contains(log.String(), "The step waits until it is idle.") },
		"the step heard that it waits")
	err = owner.DeleteAndWait(ctx, host, defaultNamespace, "in-use")
	require.ErrorIs(t, err, client.ErrInUse)
	assert.EqualError(t, err, "the sandbox is in use: 1 shell is open in it, 1 step waits for it")

	require.NoError(t, shell.Close())
	sb := (<-waiting).get(t)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "1", mustSh(t, sb, "nproc"), "the step got the sandbox")
}

// TestShellDeny checks that a shell takes sandbox.deny_network of the
// host, not the list that the sandbox has: one that runs with another list
// restarts with the host's, with its files, once the step that uses it
// ended, and a stopped one starts with it.
func TestShellDeny(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	denying := host
	denying.DenyNetwork = []string{"mirror.gcr.io"}
	reached := `for h in mirror.gcr.io gcr.io; do nc -z -w 5 $h 443 && echo $h; done`
	sb := open(t, named("shell-deny"))
	mustSh(t, sb, "echo kept > /root/file")

	var log syncBuffer
	shells := make(chan opened, 1)
	go func() {
		shell, err := client.OpenShell(ctx, denying, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "shell-deny", Log: &log})
		shells <- opened{shell, err}
	}()
	eventually(t, time.Minute, func() bool { return strings.Contains(log.String(), "The shell waits until it is idle.") },
		"the shell heard that it waits")
	require.NoError(t, sb.Close())
	shell := (<-shells).get(t)
	assert.Contains(t, log.String(), "Dagu restarts the sandbox with the sandbox.deny_network that this host has now, and keeps its files.")
	assert.Equal(t, "gcr.io\nkept", mustSh(t, shell, reached+"; cat /root/file"))
	require.NoError(t, shell.Close())

	require.NoError(t, owner.StopAndWait(ctx, host, defaultNamespace, "shell-deny"))
	shell, err := client.OpenShell(ctx, host, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "shell-deny", Log: io.Discard})
	require.NoError(t, err)
	defer func() { _ = shell.Close() }()
	assert.Equal(t, "mirror.gcr.io\ngcr.io", mustSh(t, shell, reached))
}

// TestMaxMemory checks that sandbox.max_memory bounds the memory of every
// sandbox, and that the error names the size, the limit, and its key: for a
// step that asks for more, before Dagu makes the sandbox, and for a shell of
// a sandbox that has more memory than the host allows now. A shell that
// makes a sandbox gets the default memory within the limit.
func TestMaxMemory(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	small := host
	small.Configured.MaxMemory = new(int64(512 << 20))
	_, err := client.Open(ctx, small, named("max-memory"))
	require.EqualError(t, err, "the sandbox asks for 1GiB of memory, over the 512MiB of sandbox.max_memory of this host")
	assert.NoFileExists(t, filepath.Join(namedDir("max-memory"), "settings.json"), "no sandbox was made")

	smallDefaults, err := small.Defaults()
	require.NoError(t, err)
	shell, err := client.OpenShell(ctx, small, client.ShellRequest{Namespace: defaultNamespace, Defaults: smallDefaults, Name: "max-memory-new", Log: io.Discard})
	require.NoError(t, err)
	require.NoError(t, shell.Close())
	assert.Equal(t, int64(512<<20), listed(t, "max-memory-new").Memory)

	require.NoError(t, open(t, named("max-memory")).Close())
	_, err = client.OpenShell(ctx, small, client.ShellRequest{Namespace: defaultNamespace, Defaults: defaults, Name: "max-memory", Log: io.Discard})
	require.EqualError(t, err, "the sandbox asks for 1GiB of memory, over the 512MiB of sandbox.max_memory of this host")
}

// TestDeleteStopped checks a step that asks for a stopped sandbox, whose
// owner ended, while a person deletes it: the step gets the sandbox with
// its files, which the deletion then finds in use, or a new sandbox after
// the deletion, and never a part of the deleted one.
func TestDeleteStopped(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	dir := namedDir("delete-stopped")
	for range 4 {
		sb := open(t, named("delete-stopped"))
		mustSh(t, sb, "echo kept > /root/file")
		require.NoError(t, sb.Close())
		require.NoError(t, owner.StopAndWait(ctx, host, defaultNamespace, "delete-stopped"))
		eventually(t, time.Minute, func() bool { return len(owners(dir)) == 0 }, "the owner ended")

		steps := openAsync(named("delete-stopped"))
		err := owner.DeleteAndWait(ctx, host, defaultNamespace, "delete-stopped")
		sb = (<-steps).get(t)
		files := mustSh(t, sb, "cat /root/file 2>/dev/null || echo new")
		switch {
		case err == nil:
			assert.Equal(t, "new", files, "the step came after the deletion")
		case errors.Is(err, client.ErrInUse):
			assert.Equal(t, "kept", files, "the step came before the deletion")
		default:
			require.NoError(t, err)
		}
		require.NoError(t, sb.Close())
	}
}

// listed returns the sandbox name of the namespace default as List shows
// it.
func listed(t *testing.T, name string) storage.Info {
	t.Helper()
	infos, err := storage.List(context.Background(), host)
	require.NoError(t, err)
	for _, info := range infos {
		if info.Namespace == defaultNamespace && info.Name == name {
			return info
		}
	}
	t.Fatalf("List does not show the sandbox %s", name)
	return storage.Info{}
}
