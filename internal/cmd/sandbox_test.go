// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSandboxCommandOff checks that with experimental_sandbox off, dagu
// sandbox and its commands, their help included, print what an unknown
// command prints. It replaces how help ends the process, so it does not
// run in parallel.
func TestSandboxCommandOff(t *testing.T) {
	h := newNamespacesHome(t, false)
	exitCode := 0
	exitHiddenHelp = func(code int) { exitCode = code }
	t.Cleanup(func() { exitHiddenHelp = os.Exit })

	_, before, beforeErr := h.runDagu(t, []*cobra.Command{Version()}, "sandbox", "ls")
	require.Error(t, beforeErr)
	require.Contains(t, before, `unknown command "sandbox" for "dagu"`)
	for _, args := range [][]string{{"sandbox"}, {"sandbox", "check"}, {"sandbox", "ls", "--json"}, {"sandbox", "shell", "dev"}, {"sandbox", "stop", "dev"}, {"sandbox", "rm", "dev"}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Version(), Sandbox()}, args...)
		require.EqualError(t, err, beforeErr.Error(), args)
		assert.Equal(t, before, stderr, args)
	}
	for _, args := range [][]string{{"sandbox", "--help"}, {"sandbox", "shell", "--help"}} {
		exitCode = 0
		stdout, stderr, _ := h.runDagu(t, []*cobra.Command{Version(), Sandbox()}, args...)
		assert.Equal(t, 1, exitCode, args)
		assert.Equal(t, before, stderr, args)
		assert.Empty(t, stdout, args)
	}
	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(Version(), Sandbox())
	assert.NotContains(t, root.UsageString(), sandboxCommandName)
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
	h := newSandboxesHome(t, true)
	// dagu runs fresh commands, whose flags start unset.
	dagu := func(args ...string) (string, error) {
		stdout, _, err := h.runDagu(t, []*cobra.Command{Sandbox(), Namespace()}, args...)
		return stdout, err
	}
	team := func() owner.Namespace {
		_, err := dagu("namespace", "create", "team")
		require.NoError(t, err)
		p, err := namespaceregistry.New(filepath.Join(h.home, "data")).Get(context.Background(), "team")
		require.NoError(t, err)
		return owner.NamespaceOf(p)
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
		{"namespace": "team", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "kept": false, "uses": []},
		{"namespace": "team", "deletedNamespaceId": "`+deleted.ID+`", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "kept": false, "uses": []}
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
	h := newSandboxesHome(t, true)
	dagu := func(args ...string) (string, error) {
		stdout, _, err := h.runDagu(t, []*cobra.Command{Sandbox()}, args...)
		return stdout, err
	}
	ops := owner.Namespace{ID: "0b6f8f53-6f0e-4c34-9d43-8d5b1c1c6b6e", Name: "ops", Remote: true}
	box := makeSandbox(t, h, ops, "dev")

	stdout, err := dagu("sandbox", "ls")
	require.NoError(t, err)
	assert.Equal(t, []string{"ops"}, namespacesOf(t, stdout))
	stdout, err = dagu("sandbox", "ls", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `[{"namespace": "ops", "name": "dev", "state": "stopped", "image": "alpine", "digest": "", "kept": false, "uses": []}]`, stdout)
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

	old := owner.Namespace{ID: "5d1c0d39-1d0e-4d8c-8f3e-0f4c7c1f9a21", Name: "web", Remote: true}
	current := owner.Namespace{ID: "9a7f3b9e-55c4-4f0e-a3f8-2c8d6d1b4e70", Name: "web", Remote: true}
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
// sandboxes, and that they name the namespace while namespaces are on.
func TestSandboxCommands(t *testing.T) {
	t.Parallel()
	for _, namespaces := range []bool{false, true} {
		h := newSandboxesHome(t, namespaces)
		commands := []*cobra.Command{Sandbox()}
		of := ""
		if namespaces {
			of = " of namespace default"
		}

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
}

// newSandboxesHome returns a home with experimental_sandbox on, and with
// namespaces on if namespaces is set.
func newSandboxesHome(t *testing.T, namespaces bool) namespacesHome {
	t.Helper()
	h := newNamespacesHome(t, namespaces)
	content, err := os.ReadFile(h.config)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(h.config, append(content, "experimental_sandbox: true\n"...), 0o600))
	return h
}

// makeSandbox makes the folder of a stopped sandbox name of the namespace
// ns, other than the default one, in the home of h, and returns it.
func makeSandbox(t *testing.T, h namespacesHome, ns owner.Namespace, name string) string {
	t.Helper()
	box := filepath.Join(h.home, "data", "sandboxes", "named", ns.ID, name)
	require.NoError(t, os.MkdirAll(box, 0o700))
	record := fmt.Sprintf(`{"settings":{"image":"alpine"},"namespace":%q,"remoteNamespace":%t}`, ns.Name, ns.Remote)
	require.NoError(t, os.WriteFile(filepath.Join(box, "settings.json"), []byte(record), 0o600))
	return box
}
