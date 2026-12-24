// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// TestImage checks that a named sandbox keeps the image that it was made
// from: a step with another image fails and names both images and the
// command that deletes the sandbox, with the namespace when it is not the
// default, and a step without an image uses the sandbox as it is. After a
// deletion, the next step makes the sandbox from its own image.
func TestImage(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	sb := open(t, named("image"))
	mustSh(t, sb, "echo kept > /root/file")
	require.NoError(t, sb.Close())

	other := named("image")
	other.Sandbox.Image = busybox
	_, err := owner.Open(ctx, host, other)
	require.ErrorContains(t, err, "the sandbox image was made from the image "+alpine+", not "+busybox)
	require.ErrorContains(t, err, `"dagu sandbox rm image" deletes it`)

	team := named("image")
	team.Namespace = "team"
	require.NoError(t, open(t, team).Close())
	team.Sandbox.Image = busybox
	_, err = owner.Open(ctx, host, team)
	require.ErrorContains(t, err, `"dagu sandbox rm --namespace team image" deletes it`)
	require.NoError(t, owner.Delete(ctx, host, "team", "image"))

	imageless := named("image")
	imageless.Sandbox.Image = ""
	sb = open(t, imageless)
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"))
	require.NoError(t, sb.Close())

	require.NoError(t, owner.Delete(ctx, host, "default", "image"))
	sb = open(t, other)
	defer func() { _ = sb.Close() }()
	assert.Equal(t, "new\nbusybox", mustSh(t, sb, "test -e /root/file || echo new; test -e /etc/alpine-release || echo busybox"))
}

// TestShell checks that a shell makes a sandbox that does not exist, says
// so, and marks it kept; that it runs the shell of root in /root, with a
// terminal of its size; that it takes a sandbox that a step uses with the
// settings that it has, without a restart; and that a shell of another
// image is refused.
func TestShell(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	var log syncBuffer
	sb, err := owner.OpenShell(ctx, host, owner.ShellRequest{Namespace: "default", Name: "shell", Log: &log})
	require.NoError(t, err)
	assert.Contains(t, log.String(), "makes the sandbox from "+alpine)
	assert.FileExists(t, filepath.Join(namedDir("shell"), "kept"))

	cmd, err := sb.Shell(ctx, []string{"TERM=dumb"}, "/bin/sh", "-c", "pwd; stty size; echo $IS_SANDBOX $TERM")
	require.NoError(t, err)
	cmd.Terminal = &guest.TerminalSize{Rows: 30, Cols: 100}
	var out bytes.Buffer
	cmd.Stdout = &out
	require.NoError(t, cmd.Run())
	assert.Equal(t, "/root\r\n30 100\r\n1 dumb\r\n", out.String())

	// Without a command, it runs the shell that /etc/passwd names for root.
	mustSh(t, sb, "sed -i 's,^root:\\(.*\\):/bin/sh$,root:\\1:/bin/ash,' /etc/passwd")
	cmd, err = sb.Shell(ctx, nil)
	require.NoError(t, err)
	out.Reset()
	cmd.Stdin, cmd.Stdout = strings.NewReader("echo $0\n"), &out
	require.NoError(t, cmd.Run())
	assert.Equal(t, "/bin/ash\n", out.String())
	require.NoError(t, sb.Close())

	// The disk of a sandbox on a Mac does not shrink, so the step keeps the
	// disk of the shell.
	step := named("shell")
	step.Sandbox.CPUs, step.Sandbox.Disk = 1, ir.DefaultSandbox().Disk
	step.Log = &log
	stepSandbox := open(t, step)
	defer func() { _ = stepSandbox.Close() }()
	log.Reset()
	sb, err = owner.OpenShell(ctx, host, owner.ShellRequest{Namespace: "default", Name: "shell", Log: &log})
	require.NoError(t, err)
	defer func() { _ = sb.Close() }()
	assert.Empty(t, log.String())
	assert.Equal(t, "1", mustSh(t, sb, "nproc"))

	_, err = owner.OpenShell(ctx, host, owner.ShellRequest{Namespace: "default", Name: "shell", Image: busybox, Log: &log})
	require.ErrorContains(t, err, "made from the image "+alpine+", not "+busybox)
}

// TestList checks that List shows a named sandbox as its folder tells,
// without an owner: running with the steps that use it, and stopped once
// its owner ended, also by a kill.
func TestList(t *testing.T) {
	requireHost(t)
	ctx := context.Background()
	req := named("list")
	req.Use = owner.Use{DAG: "build", Run: ir.NewDAGRunRef("nightly", "run-1"), Step: "test"}
	sb := open(t, req)
	mustSh(t, sb, "true")

	info := listed(t, "list")
	assert.Equal(t, owner.StateRunning, info.State)
	assert.Equal(t, alpine, info.Image)
	assert.NotEmpty(t, info.Digest)
	assert.False(t, info.Kept)
	assert.Equal(t, []owner.Use{req.Use}, info.Uses)

	require.NoError(t, sb.Close())
	eventually(t, time.Minute, func() bool { return len(listed(t, "list").Uses) == 0 }, "the step left the list")
	pids := owners(namedDir("list"))
	require.Len(t, pids, 1)
	kill9(t, pids[0])
	eventually(t, time.Minute, func() bool { return listed(t, "list").State == owner.StateStopped },
		"the sandbox of a killed owner is stopped")
	assert.Empty(t, owners(namedDir("list")), "List started no owner")

	infos, err := owner.List(ctx, host, "nowhere")
	require.NoError(t, err)
	assert.Empty(t, infos)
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
	err := owner.Stop(ctx, host, "default", "manage")
	require.ErrorIs(t, err, owner.ErrInUse)
	assert.EqualError(t, err, "the sandbox is in use by 1 step")
	require.ErrorIs(t, owner.Delete(ctx, host, "default", "manage"), owner.ErrInUse)
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"), "the sandbox runs on")
	require.NoError(t, sb.Close())

	require.NoError(t, owner.Stop(ctx, host, "default", "manage"))
	assert.Empty(t, owners(dir))
	assert.Equal(t, owner.StateStopped, listed(t, "manage").State)
	require.NoError(t, owner.Stop(ctx, host, "default", "manage"), "a stopped sandbox stops")

	sb = open(t, named("manage"))
	assert.Equal(t, "kept", mustSh(t, sb, "cat /root/file"))
	require.NoError(t, sb.Close())
	require.NoError(t, owner.Delete(ctx, host, "default", "manage"))
	assert.NoDirExists(t, dir)
	require.ErrorIs(t, owner.Delete(ctx, host, "default", "manage"), owner.ErrNotFound)
	require.ErrorIs(t, owner.Stop(ctx, host, "default", "manage"), owner.ErrNotFound)

	require.NoError(t, open(t, named("manage")).Close())
	require.NoError(t, owner.Stop(ctx, host, "default", "manage"))
	require.NoError(t, owner.Delete(ctx, host, "default", "manage"))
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
				sb, err := owner.Open(ctx, host, named("race"))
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
		err := owner.Delete(ctx, host, "default", "race")
		switch {
		case err == nil:
			deleted++
		case errors.Is(err, owner.ErrInUse), errors.Is(err, owner.ErrNotFound):
		default:
			require.NoError(t, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
}

// listed returns the sandbox name of the namespace default as List shows
// it.
func listed(t *testing.T, name string) owner.Info {
	t.Helper()
	infos, err := owner.List(context.Background(), host, "")
	require.NoError(t, err)
	for _, info := range infos {
		if info.Namespace == "default" && info.Name == name {
			return info
		}
	}
	t.Fatalf("List does not show the sandbox %s", name)
	return owner.Info{}
}
