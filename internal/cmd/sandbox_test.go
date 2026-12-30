// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image/imagetest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/upgrade"
	"github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dagu sandbox offers check on every host, and the commands that manage
// sandboxes only on the platforms where sandboxes run (Spec 117, "Hosts"):
// Linux on x86-64 or ARM64, and macOS with the ARM64 build, outside a
// container.
func TestSandboxHelp(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)

	stdout, _, err := h.runDagu(t, []*cobra.Command{Sandbox()}, "sandbox", "--help")
	require.NoError(t, err)
	_, list, found := strings.Cut(stdout, "Available Commands:\n")
	require.True(t, found, stdout)
	list, _, _ = strings.Cut(list, "\n\n")
	var offered []string
	for line := range strings.Lines(list) {
		offered = append(offered, strings.Fields(line)[0])
	}
	want := []string{"check"}
	if slices.Contains([]string{"linux/amd64", "linux/arm64", "darwin/arm64"}, runtime.GOOS+"/"+runtime.GOARCH) && !upgrade.RunningInContainer() {
		want = []string{"cache", "check", "ls", "rm", "shell", "sign-in", "sign-out", "stop"}
	}
	assert.Equal(t, want, offered)
}

// TestSandboxDeletedNamespace checks that a namespace created again under
// the name of a deleted one has none of its sandboxes, and that ls, stop,
// and rm reach a sandbox of the deleted namespace, which a namespace delete
// leaves on the host, by the ID that ls shows, until its last sandbox is
// deleted. The ID of a namespace that exists reaches none, nor does the name
// of the deleted namespace, and a shell makes no sandbox in a namespace that
// does not exist.
func TestSandboxDeletedNamespace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sandbox exists on Windows, which moves no folder with a locked file in it")
	}
	t.Parallel()
	h := newNamespacesHome(t)
	// dagu runs fresh commands, whose flags start unset.
	dagu := func(args ...string) (string, error) {
		stdout, _, err := h.runDagu(t, []*cobra.Command{Sandbox(), Namespace()}, args...)
		return stdout, err
	}
	team := func() storage.Namespace {
		_, err := dagu("namespace", "create", "team")
		require.NoError(t, err)
		p, err := namespaceregistry.New(filepath.Join(h.home, "data")).Get(context.Background(), "team")
		require.NoError(t, err)
		return storage.NamespaceOf(p)
	}
	deleted := team()
	oldBox := makeSandbox(t, h, deleted, "dev")
	_, err := dagu("namespace", "delete", "--yes", "team")
	require.NoError(t, err)
	// The name of the deleted namespace reaches none of its sandboxes, and
	// the error tells where the ID that does is.
	_, err = dagu("sandbox", "rm", "--namespace", "team", "dev")
	require.EqualError(t, err, `namespace "team" does not exist; --namespace names it. A deleted namespace of that name has sandboxes on this host: run "dagu sandbox ls" to see its ID, which --namespace takes`)
	assert.DirExists(t, oldBox)
	created := team()
	require.NotEqual(t, deleted.ID, created.ID)
	newBox := makeSandbox(t, h, created, "dev")
	label := "team (deleted, ID " + deleted.ID + ")"

	stdout, err := dagu("sandbox", "ls")
	require.NoError(t, err)
	assert.Equal(t, []string{"team", label}, namespacesOf(t, stdout))
	stdout, err = dagu("sandbox", "ls", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"namespace": "team", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "uses": []},
		{"namespace": "team", "deletedNamespaceId": "`+deleted.ID+`", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "uses": []}
	]`, stdout)
	stdout, err = dagu("sandbox", "ls", "--namespace", "team")
	require.NoError(t, err)
	assert.Equal(t, []string{"team"}, namespacesOf(t, stdout))
	stdout, err = dagu("sandbox", "ls", "--namespace", deleted.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{label}, namespacesOf(t, stdout))
	_, err = dagu("sandbox", "rm", "--namespace", created.ID, "dev")
	require.ErrorContains(t, err, `namespace "`+created.ID+`" does not exist`)

	stdout, err = dagu("sandbox", "stop", "--namespace", deleted.ID, "dev")
	require.NoError(t, err)
	assert.Equal(t, "Stopped sandbox dev of namespace "+label+".\n", stdout)
	stdout, err = dagu("sandbox", "rm", "--namespace", deleted.ID, "dev")
	require.NoError(t, err)
	assert.Equal(t, "Deleted sandbox dev of namespace "+label+".\n", stdout)
	assert.NoDirExists(t, oldBox)
	assert.DirExists(t, newBox)
	_, err = dagu("sandbox", "ls", "--namespace", deleted.ID)
	assert.ErrorContains(t, err, `namespace "`+deleted.ID+`" does not exist`)

	folders := func() []string {
		entries, err := os.ReadDir(filepath.Join(h.home, "data", "sandboxes", "named"))
		require.NoError(t, err)
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names
	}
	before := folders()
	_, err = dagu("sandbox", "shell", "--namespace", deleted.ID, "dev", "--dagu-home="+h.home, "--config="+h.config, "--", "true")
	assert.ErrorContains(t, err, `namespace "`+deleted.ID+`" does not exist`)
	assert.Equal(t, before, folders(), "a shell makes no sandbox in a namespace that does not exist")
}

// TestSandboxWorkerNamespace checks that on the host of a worker, whose
// registry holds no namespace of the server, ls, stop, and rm reach the
// sandboxes of a namespace whose runs on the worker made them by its name, and
// do not call it deleted. A name of more than one such namespace, as a
// namespace created again under the name of a deleted one has, reaches none,
// and their IDs do.
func TestSandboxWorkerNamespace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sandbox exists on Windows, which moves no folder with a locked file in it")
	}
	t.Parallel()
	h := newNamespacesHome(t)
	dagu := func(args ...string) (string, error) {
		stdout, _, err := h.runDagu(t, []*cobra.Command{Sandbox()}, args...)
		return stdout, err
	}
	ops := storage.Namespace{ID: "0b6f8f53-6f0e-4c34-9d43-8d5b1c1c6b6e", Name: "ops", Remote: true}
	box := makeSandbox(t, h, ops, "dev")

	stdout, err := dagu("sandbox", "ls")
	require.NoError(t, err)
	assert.Equal(t, []string{"ops"}, namespacesOf(t, stdout))
	stdout, err = dagu("sandbox", "ls", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `[{"namespace": "ops", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "uses": []}]`, stdout)
	stdout, err = dagu("sandbox", "ls", "--namespace", "ops")
	require.NoError(t, err)
	assert.Equal(t, []string{"ops"}, namespacesOf(t, stdout))
	stdout, err = dagu("sandbox", "stop", "--namespace", "ops", "dev")
	require.NoError(t, err)
	assert.Equal(t, "Stopped sandbox dev of namespace ops.\n", stdout)
	stdout, err = dagu("sandbox", "rm", "--namespace", "ops", "dev")
	require.NoError(t, err)
	assert.Equal(t, "Deleted sandbox dev of namespace ops.\n", stdout)
	assert.NoDirExists(t, box)

	old := storage.Namespace{ID: "5d1c0d39-1d0e-4d8c-8f3e-0f4c7c1f9a21", Name: "web", Remote: true}
	current := storage.Namespace{ID: "9a7f3b9e-55c4-4f0e-a3f8-2c8d6d1b4e70", Name: "web", Remote: true}
	oldBox, currentBox := makeSandbox(t, h, old, "dev"), makeSandbox(t, h, current, "dev")
	_, err = dagu("sandbox", "rm", "--namespace", "web", "dev")
	require.ErrorContains(t, err, `namespace "web", which --namespace names, is the name of more than one namespace`)
	assert.DirExists(t, oldBox)
	_, err = dagu("sandbox", "rm", "--namespace", old.ID, "dev")
	require.NoError(t, err)
	assert.NoDirExists(t, oldBox)
	assert.DirExists(t, currentBox)
}

// namespacesOf returns the column NAMESPACE of the table that ls printed.
func namespacesOf(t *testing.T, table string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(table), "\n")
	require.True(t, strings.HasPrefix(lines[0], "NAMESPACE "), table)
	var namespaces []string
	for _, line := range lines[1:] {
		ns, _, found := strings.Cut(line, "  ")
		require.True(t, found, line)
		namespaces = append(namespaces, ns)
	}
	return namespaces
}

// TestSandboxCommands checks what the commands print for a host without
// sandboxes, and that they name the namespace.
func TestSandboxCommands(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	commands := []*cobra.Command{Sandbox()}
	const of = " of namespace default"

	stdout, _, err := h.runDagu(t, commands, "sandbox", "ls")
	require.NoError(t, err)
	assert.Equal(t, "No sandboxes\n", stdout)
	stdout, _, err = h.runDagu(t, commands, "sandbox", "ls", "--json")
	require.NoError(t, err)
	assert.Equal(t, "[]\n", stdout)
	_, _, err = h.runDagu(t, commands, "sandbox", "stop", "dev")
	assert.EqualError(t, err, "stop sandbox dev"+of+": the sandbox does not exist")
	_, _, err = h.runDagu(t, commands, "sandbox", "rm", "dev")
	assert.EqualError(t, err, "delete sandbox dev"+of+": the sandbox does not exist")
	_, _, err = h.runDagu(t, commands, "sandbox", "rm", "Dev")
	assert.ErrorContains(t, err, `the sandbox name "Dev" must have 1 to 63 lowercase letters`)
	// runDagu adds the flags of the home after the arguments, which
	// follow -- here.
	_, _, err = h.runDagu(t, commands, "sandbox", "shell", "--dagu-home="+h.home, "--config="+h.config, "--", "ls")
	assert.ErrorContains(t, err, "requires the name of the sandbox before the command")
	assert.NoDirExists(t, filepath.Join(h.home, "data", "sandboxes", "named", "default", "dev"),
		"a command for a sandbox that does not exist makes no folder")
}

// ls gives the sizes with which a sandbox started last, and says why the
// kept files of a stopped sandbox may lack changes that steps made, as
// after a save that failed.
func TestSandboxLsUnsaved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sandbox exists on Windows")
	}
	t.Parallel()
	h := newNamespacesHome(t)
	box := filepath.Join(h.home, "data", "sandboxes", "named", "default", "dev")
	require.NoError(t, os.MkdirAll(box, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(box, "settings.json"),
		[]byte(`{"image":"alpine","settings":{"image":"alpine","cpus":2,"memory":4294967296,"disk":21474836480}}`), 0o600))
	why := "save the files of the sandbox: no space left on device"
	require.NoError(t, os.WriteFile(filepath.Join(box, "unsaved"), []byte(why), 0o600))
	commands := []*cobra.Command{Sandbox()}

	stdout, _, err := h.runDagu(t, commands, "sandbox", "ls")
	require.NoError(t, err)
	assert.Equal(t, "NAMESPACE  NAME  STATE    IMAGE   CPUS  MEMORY  DISK   SIZE  LAST USED\n"+
		"default    dev   stopped  alpine  2     4GiB    20GiB  -     -\n"+
		"\nThe kept files of dev of namespace default may lack changes that steps made: "+why+".\n", stdout)
	stdout, _, err = h.runDagu(t, commands, "sandbox", "ls", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `[{"namespace": "default", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "cpus": 2, "memory": 4294967296, "disk": 21474836480, "uses": [], "unsaved": "`+why+`"}]`, stdout)
}

// dagu sandbox cache lists each image with its tags and the sandboxes that
// need it, and each agent CLI. rm takes an ID, or a start of it that no
// other ID has. It deletes what it can, tells why it does not delete each
// other one, and then exits with 1. --unused deletes what nothing needs.
func TestSandboxCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sandbox exists on Windows")
	}
	t.Parallel()
	h := newNamespacesHome(t)
	host := filepath.Join(h.home, "data", "sandboxes")
	store := filepath.Join(host, "images")
	needed, free := imagetest.Add(t, store, "node"), imagetest.Add(t, store, "free")
	imagetest.Tag(t, store, "node:26", needed)
	box := filepath.Join(host, "named", "default", "dev")
	require.NoError(t, os.MkdirAll(box, 0o700))
	record := fmt.Sprintf(`{"image":"node:26","digest":%q,"namespace":"default"}`, needed)
	require.NoError(t, os.WriteFile(filepath.Join(box, "settings.json"), []byte(record), 0o600))
	// Two builds whose IDs start alike.
	agentA, agentB := "aaaa1"+strings.Repeat("0", 59), "aaaa2"+strings.Repeat("0", 59)
	for _, sum := range []string{agentA, agentB} {
		require.NoError(t, os.MkdirAll(filepath.Join(host, "clis", sum), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(host, "clis", sum, "agent"), []byte("agent"), 0o755))
	}
	dagu := func(args ...string) (stdout, stderr string, err error) {
		return h.runDagu(t, []*cobra.Command{Sandbox()}, args...)
	}

	stdout, _, err := dagu("sandbox", "cache", "ls", "--json")
	require.NoError(t, err)
	// Sizes and times depend on the file system.
	stdout = regexp.MustCompile(`"(size|lastUsed)": [^,]+`).ReplaceAllString(stdout, `"$1": 0`)
	assert.JSONEq(t, `[
		{"id": "`+free.String()+`", "kind": "image", "names": [], "size": 0, "lastUsed": 0, "neededBy": []},
		{"id": "`+needed.String()+`", "kind": "image", "names": ["node:26"], "size": 0, "lastUsed": 0, "neededBy": [{"namespace": "default", "name": "dev"}]},
		{"id": "sha256:`+agentA+`", "kind": "cli", "names": ["agent"], "size": 0, "lastUsed": 0, "neededBy": []},
		{"id": "sha256:`+agentB+`", "kind": "cli", "names": ["agent"], "size": 0, "lastUsed": 0, "neededBy": []}
	]`, stdout)
	stdout, _, err = dagu("sandbox", "cache", "ls")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(stdout, "ID            KIND       NAMES    SIZE"), stdout)
	assert.Regexp(t, needed.Encoded()[:12]+`  image      node:26  .*  dev of namespace default\n`, stdout)

	short := func(d digest.Digest) string { return d.Encoded()[:12] }
	stdout, stderr, err := dagu("sandbox", "cache", "rm", short(needed), "aaaa", short(free), "bbbb")
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(stdout, "Deleted image "+short(free)+".\nFreed "), stdout)
	assert.Equal(t, "Error: delete image node:26 ("+short(needed)+"): in use by the sandbox dev of namespace default\n"+
		"Error: more than one ID starts with aaaa: agent CLI agent (aaaa10000000), agent CLI agent (aaaa20000000)\n"+
		"Error: no image or agent CLI has an ID that starts with bbbb\n", stderr)

	// The cache belongs to the host: a namespace given on the command line
	// is refused, and the help offers none.
	for _, command := range [][]string{{"ls"}, {"rm", "--unused"}} {
		_, _, err = dagu(slices.Concat([]string{"sandbox", "cache"}, command, []string{"--namespace", "default"})...)
		require.ErrorContains(t, err, "takes no --namespace: the cache belongs to the host", command)
		cmd, _, err := Sandbox().Find(append([]string{"cache"}, command[0]))
		require.NoError(t, err)
		assert.NotContains(t, cmd.UsageString(), "--namespace", command)
	}
	stdout, _, err = dagu("sandbox", "cache", "rm", "--unused")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(stdout, "Deleted agent CLI agent (aaaa10000000).\nDeleted agent CLI agent (aaaa20000000).\nFreed "), stdout)
	stdout, _, err = dagu("sandbox", "cache", "rm", "--unused")
	require.NoError(t, err)
	assert.Equal(t, "No image or agent CLI is unused.\n", stdout)
	_, _, err = dagu("sandbox", "cache", "rm", "--unused", short(needed))
	assert.EqualError(t, err, "--unused takes no ID")
}

// dagu sandbox stop and rm wait until the sandbox ended, and say why they
// wait once that takes a moment.
func TestAwaitSandboxEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		require.NoError(t, awaitSandboxEnd(t.Context(), endingAfter(0), &log, "Sandbox dev saves its files and stops."))
		assert.Empty(t, log.String())
		require.NoError(t, awaitSandboxEnd(t.Context(), endingAfter(time.Minute), &log, "Sandbox dev saves its files and stops."))
		assert.Equal(t, "Sandbox dev saves its files and stops.\n", log.String())
	})
}

// endingAfter is the end of a sandbox that comes after its time.
type endingAfter time.Duration

func (e endingAfter) Wait(ctx context.Context) error {
	select {
	case <-time.After(time.Duration(e)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// makeSandbox makes the folder of a stopped sandbox name of the namespace
// ns, other than the default one, in the home of h, and returns it.
func makeSandbox(t *testing.T, h namespacesHome, ns storage.Namespace, name string) string {
	t.Helper()
	box := filepath.Join(h.home, "data", "sandboxes", "named", ns.ID, name)
	require.NoError(t, os.MkdirAll(box, 0o700))
	record := fmt.Sprintf(`{"image":"alpine","namespace":%q,"remoteNamespace":%t}`, ns.Name, ns.Remote)
	require.NoError(t, os.WriteFile(filepath.Join(box, "settings.json"), []byte(record), 0o600))
	return box
}
