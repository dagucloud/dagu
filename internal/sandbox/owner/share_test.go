// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
)

// TestShareAlone checks that a command, which runs as root, reaches the
// folders of the host only at the paths of its own shares: not those of
// another command, not the host's folder below an excluded one, and not
// through the folder of shares, a mount, or init.
func TestShareAlone(t *testing.T) {
	requireHost(t)
	work, other := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(work, "node_modules"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "node_modules", "host-file"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(other, "secret"), nil, 0o600))
	sb := open(t, named("share-alone"))
	defer func() { _ = sb.Close() }()
	// Another step uses other meanwhile, until the sandbox closes.
	startSh(t, sb, "echo started; exec sleep 60", other)

	tries := []string{
		"ls -A /.dagu/shares | grep -q .",
		"ls /.dagu/shares/*/secret /.dagu/shares/*/node_modules/host-file",
		"ls " + other + "/secret",
		"umount /.dagu/shares",
		"umount -l /.dagu/shares",
		"mount -t tmpfs tmpfs /mnt",
		"mount -t virtiofs shares /mnt",
		"ls /proc/1/root/",
		"for f in /proc/1/fd/*; do readlink $f && exit 0; ls $f/ && exit 0; done; exit 1",
		// A user namespace of its own gives a command every capability, but
		// over a copy of its mounts that it cannot take apart.
		"unshare -Urm sh -c 'umount -l /.dagu/shares; ls -A /.dagu/shares | grep -q .'",
	}
	withShare := slices.Concat(tries, []string{
		"umount node_modules",
		"ls node_modules/host-file",
		"unshare -Urm sh -c 'umount -l node_modules; ls node_modules/host-file'",
	})
	assertUnreached(t, runSh(t, sb, triesScript(withShare), []string{work}, []string{"node_modules"}), withShare)
	assertUnreached(t, mustSh(t, sb, triesScript(tries)), tries)
}

// triesScript returns a script that runs each of tries, and prints the
// index of each one that succeeds, and the bounding set of capabilities of
// the command. The script fails unless the command can make a user
// namespace, so that its tries with one are not vain.
func triesScript(tries []string) string {
	var script strings.Builder
	script.WriteString("unshare -Urm true || exit 1\n")
	for i, try := range tries {
		fmt.Fprintf(&script, "if ( %s ) >/dev/null 2>&1; then echo reached %d; fi\n", try, i)
	}
	script.WriteString("grep CapBnd /proc/self/status\n")
	return script.String()
}

// assertUnreached checks the output of triesScript: that no try succeeded,
// and that the command has no capability by which it could undo a mount or
// reach a file through init.
func assertUnreached(t *testing.T, out string, tries []string) {
	t.Helper()
	for line := range strings.Lines(out) {
		if i, ok := strings.CutPrefix(strings.TrimSpace(line), "reached "); ok {
			n, err := strconv.Atoi(i)
			require.NoError(t, err)
			t.Errorf("a command reached the host: %s", tries[n])
		}
	}
	_, capText, ok := strings.Cut(out, "CapBnd:")
	require.True(t, ok, out)
	caps, err := strconv.ParseUint(strings.TrimSpace(capText), 16, 64)
	require.NoError(t, err, out)
	for name, bit := range map[string]uint{"CAP_DAC_READ_SEARCH": 2, "CAP_SYS_PTRACE": 19, "CAP_SYS_ADMIN": 21} {
		assert.Zero(t, caps&(1<<bit), "the commands have %s", name)
	}
}

// TestShareEnds checks that a share ends with the last command that uses
// it, in the sandbox and on the host, also when a process that a command
// left holds a file of it, and that the end of a share disturbs no file
// that another command holds open. Such a process, which holds the working
// directory of its command, finds the folder of the sandbox at an excluded
// path there, and not the host's.
func TestShareEnds(t *testing.T) {
	requireHost(t)
	dir, other := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in"), []byte("held"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "node_modules", "host-file"), nil, 0o600))
	output := filepath.Join(t.TempDir(), "output")
	require.NoError(t, os.WriteFile(output, nil, 0o600))
	var log syncBuffer
	req := named("share-ends")
	req.Log = &log
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	// made is the first folder on the way to dir that the sandbox lacks,
	// which init makes for the share.
	made := mustSh(t, sb, "p="+dir+"; while [ ! -e $p ]; do m=$p; p=$(dirname $p); done; echo $m")
	require.NotEmpty(t, made)

	// The first command holds a file of dir open while others use dir and
	// other, and end; it runs until the test makes the file end in dir.
	// The second, which excludes node_modules, leaves a process in dir that
	// holds a file of it. It ends once the process has the file at its
	// descriptor 3, where the shell opens other files before it detaches.
	first := startSh(t, sb, "exec 3<in; echo started; until [ -e end ]; do sleep 0.1; done; cat <&3 > seen", dir, output)
	start := time.Now()
	pid := strings.TrimSpace(runSh(t, sb, "setsid sh -c 'exec 3<in; exec sleep 60' </dev/null >/dev/null 2>&1 & "+
		"until readlink /proc/$!/fd/3 | grep -q /in$; do sleep 0.1; done; echo $!", []string{dir}, []string{"node_modules"}))
	assert.Less(t, time.Since(start), 5*time.Second, "the process that holds a file delayed the end of its command")
	mustSh(t, sb, "test -e /proc/"+pid+"/cwd/in")
	_, err := sh(t, sb, "test ! -e /proc/"+pid+"/cwd/node_modules/host-file")
	assert.NoError(t, err, "a process that a command left finds the host's folder at an excluded path")
	mustSh(t, sb, "true", other)
	assert.Positive(t, hostShares(t, namedDir("share-ends")), "the host shares nothing while a command uses dir")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "end"), nil, 0o600))
	require.NoError(t, <-first)
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	require.NoError(t, err)
	assert.Equal(t, "held", string(seen), "the end of a share disturbed a file that a command holds open")

	mustSh(t, sb, "test ! -e "+made)
	// The owner ends a share once the client heard that its command ended.
	eventually(t, 5*time.Second, func() bool { return hostShares(t, namedDir("share-ends")) == 0 },
		"the host stopped sharing what no command uses")
	assert.NotContains(t, log.String(), "end the share")
	assert.NotContains(t, log.String(), "remove the link")
	held, err := sh(t, sb, "cat /proc/"+pid+"/fd/3")
	if keepsEndedShares {
		assert.NoError(t, err)
		assert.Equal(t, "held", held)
	} else {
		assert.Error(t, err, "a process reads a file of a folder that the host no longer shares")
	}

	// A later command gets the folder anew.
	assert.Equal(t, "held", mustSh(t, sb, "cat in", dir))
}

// TestExcludedHeldOutside checks that a process outside the mount
// namespace of a command, which holds the working directory of the command,
// finds the folder of the sandbox at an excluded path there, and not the
// host's, also once no process is left in that namespace: a process that
// the command left in a mount namespace of its own, and one of another step
// that opened the folder through a process of the command.
func TestExcludedHeldOutside(t *testing.T) {
	requireHost(t)
	dir, other := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "node_modules", "host-file"), nil, 0o600))
	sb := open(t, named("excluded-held-outside"))
	defer func() { _ = sb.Close() }()
	// Another command uses dir meanwhile, so that the host still shares it:
	// on macOS, what a process holds of a folder fails once it does not.
	startSh(t, sb, "echo started; exec sleep 60", dir)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd, err := sb.Command(ctx, client.Access{Shares: writable([]string{dir})}, "/bin/sh", "-c",
		"touch node_modules/sandbox-file && exec 3<. && "+
			"setsid unshare -Urm sleep 60 </dev/null >/dev/null 2>&1 & "+
			`while [ "$(readlink /proc/$!/ns/mnt)" = "$(readlink /proc/$$/ns/mnt)" ]; do sleep 0.1; done; `+
			"echo $! $$ > pids; until [ -e opened ]; do sleep 0.1; done")
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Exclude, cmd.Stdout, cmd.Stderr = sb.Env(), dir, []string{"node_modules"}, &out, &out
	require.NoError(t, cmd.Start())
	var left, command string
	eventually(t, 30*time.Second, func() bool {
		pids, err := os.ReadFile(filepath.Join(dir, "pids"))
		if err != nil {
			return false
		}
		_, err = fmt.Sscan(string(pids), &left, &command)
		return err == nil
	}, "the command left its process")
	startSh(t, sb, "exec 4</proc/"+command+"/cwd && echo $$ > pid && echo started && exec sleep 60", other)
	pid, err := os.ReadFile(filepath.Join(other, "pid"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "opened"), nil, 0o600))
	require.NoError(t, cmd.Wait(), out.String())

	for name, held := range map[string]string{
		"a process that the command left": "/proc/" + left + "/fd/3",
		"a process of another step":       "/proc/" + strings.TrimSpace(string(pid)) + "/fd/4",
	} {
		// The sleep gives the mount namespace of the command time to end
		// with its last thread, which init ends after the command.
		assert.Equal(t, "sandbox-file", mustSh(t, sb, "sleep 1; ls "+held+"/node_modules"),
			"%s finds another folder than the sandbox's at an excluded path", name)
	}
}

// TestReadOnlyShareRenewed checks that a command sees the file that the
// host puts in place of one of a read-only share while the command runs,
// as Dagu renews the files of identities.
func TestReadOnlyShareRenewed(t *testing.T) {
	requireHost(t)
	dir, files := t.TempDir(), t.TempDir()
	token := filepath.Join(files, "token")
	require.NoError(t, os.WriteFile(token, []byte("old"), 0o600))
	sb := open(t, named("read-only-renewed"))
	defer func() { _ = sb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	script := "cat " + token + " > read; until [ \"$(cat " + token + ")\" = new ]; do sleep 0.1; done"
	cmd, err := sb.Command(ctx, client.Access{Shares: []client.Share{{Path: dir}, {Path: files, ReadOnly: true}}}, "/bin/sh", "-c", script)
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), dir, &out, &out
	require.NoError(t, cmd.Start())
	eventually(t, 30*time.Second, func() bool {
		read, err := os.ReadFile(filepath.Join(dir, "read"))
		return err == nil && string(read) == "old"
	}, "the command read the file")
	require.NoError(t, os.WriteFile(token+".new", []byte("new"), 0o600))
	require.NoError(t, os.Rename(token+".new", token))
	require.NoError(t, cmd.Wait(), "the command did not see the new file: %s", out.String())
}

// runSh runs script with shares, where dir is the first of them, and the
// excluded folders of dir, and returns its output. It must succeed.
func runSh(t *testing.T, sb *client.Sandbox, script string, shares, exclude []string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd, err := sb.Command(ctx, client.Access{Shares: writable(shares)}, "/bin/sh", "-c", script)
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Exclude = sb.Env(), shares[0], exclude
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Run(), out.String())
	return out.String()
}
