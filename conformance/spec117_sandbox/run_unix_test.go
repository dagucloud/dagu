// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v3/conformance/harness"
)

// The tests of this file run real sandboxes. They need a host that can
// start them, and DAGU_BIN built by make sandbox, with the programs of
// sandboxes beside it. They run when DAGU_SANDBOX_TEST is 1, as in the
// Sandbox workflow, and skip otherwise.

const (
	// sandboxCommandTimeout is the budget of a run, which can pull an image.
	sandboxCommandTimeout = 3 * time.Minute
	// refusedLine starts each line of a step's log about a refused
	// connection.
	refusedLine = "The sandbox refused a connection to "
	// thisHost begins the reason for a connection to the host, which says
	// how to reach it.
	thisHost = "it leads to this host, which a sandbox reaches only as host.internal on a port that network lists with it"
	// linkAddress is the reason for a connection to an address that no entry
	// of network allows, such as a cloud metadata address.
	linkAddress = "it leads to this host, or to a loopback, link-local, multicast, or cloud metadata address"
	// ownerWait bounds the wait for the processes of sandboxes to end.
	ownerWait = 30 * time.Second
	// alpine is the image of the sandboxes of these tests.
	alpine = "mirror.gcr.io/library/alpine:3.22"
	// smallSandboxes is the environment of a test whose sandboxes run at
	// once: they get 512MiB unless they say otherwise, so that they fit
	// together also where half the memory of the host, the default of
	// sandbox.max_memory, holds a single one of the default memory.
	smallSandboxes = "DAGU_SANDBOX_DEFAULT_MEMORY=512MiB"
)

// sandboxHost runs DAGs on this host with one data directory.
type sandboxHost struct {
	dagu *harness.Runner
	env  []string
}

// step is a step of a run, with the contents of its logs.
type step struct {
	Status, Error, Stdout, Stderr string
}

func newSandboxHost(t *testing.T, env ...string) sandboxHost {
	t.Helper()
	if os.Getenv("DAGU_SANDBOX_TEST") != "1" {
		t.Skip("set DAGU_SANDBOX_TEST=1 on a host that runs sandboxes, with DAGU_BIN built by make sandbox")
	}
	home := filepath.Join(t.TempDir(), "dagu")
	// Registered after the folder, so that it runs before its removal.
	t.Cleanup(func() { stopOwners(t, home) })
	return sandboxHost{
		dagu: harness.NewRunner(t).WithCommandTimeout(sandboxCommandTimeout),
		env:  append([]string{"DAGU_HOME=" + home}, env...),
	}
}

// run starts file with params, expects code as its exit code, and returns
// the steps of the run by name.
func (h sandboxHost) run(t *testing.T, code int, file string, params ...string) map[string]step {
	t.Helper()

	args := []string{"start", file}
	if len(params) > 0 {
		args = append(append(args, "--"), params...)
	}
	result := h.dagu.RunWithEnv(h.env, args...)
	require.Equal(t, code, result.ExitCode(), "stdout:\n%s\nstderr:\n%s", result.Stdout(), result.Stderr())
	return h.steps(t, file)
}

// steps returns the steps of the latest run of file by name.
func (h sandboxHost) steps(t *testing.T, file string) map[string]step {
	t.Helper()

	status := h.dagu.RunWithEnv(h.env, "status", "--format", "json", file)
	status.ExpectExitCode(0)
	var run struct {
		Steps []struct{ Name, Status, Error, Stdout, Stderr string }
	}
	require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
	steps := map[string]step{}
	for _, s := range run.Steps {
		steps[s.Name] = step{Status: s.Status, Error: s.Error, Stdout: readLog(t, s.Stdout), Stderr: readLog(t, s.Stderr)}
	}
	return steps
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path) //nolint:gosec // a log of the run
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}

// A sandboxed step works in the shared working directory as the user that
// runs Dagu, sees no other file of the host, and gets none of the variables
// of the Dagu process. A later step on the host reads its output and
// artifact. The exit code of a step is that of its command.
func TestSandboxRun(t *testing.T) {
	t.Parallel()

	const hostVar = "from-the-dagu-process"
	h := newSandboxHost(t, "SANDBOX_TEST_HOST_VAR="+hostVar, "DAGU_ENV_PASSTHROUGH=SANDBOX_TEST_HOST_VAR")
	hostFile := filepath.Join(t.TempDir(), "host-file")
	require.NoError(t, os.WriteFile(hostFile, nil, 0o600))

	steps := h.run(t, 1, "run_files.yaml", "HOST_FILE="+hostFile)

	write := steps["write"]
	require.Equal(t, "succeeded", write.Status, write.Error)
	require.Contains(t, write.Stdout, "host file not found")
	require.Contains(t, write.Stdout, "IS_SANDBOX=1\n")
	require.Contains(t, write.Stdout, "FROM_DAG=dag-value\n")
	require.Contains(t, write.Stdout, "HOME=/root\n")
	require.NotContains(t, write.Stdout, hostVar)

	info, err := os.Stat(h.dagu.ProjectPath("made.txt"))
	require.NoError(t, err)
	require.Equal(t, uint32(os.Getuid()), info.Sys().(*syscall.Stat_t).Uid) //nolint:gosec // a uid fits

	read := steps["read"]
	require.Equal(t, "succeeded", read.Status, read.Error)
	require.Equal(t, "report\ntag=v1\nhost var="+hostVar+"\n", read.Stdout)

	exit := steps["exit"]
	require.Equal(t, "failed", exit.Status)
	require.Contains(t, exit.Error, "exit status 3")
}

// Two DAGs that name one sandbox share its files, also when another process
// runs the second.
func TestSandboxNamed(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.run(t, 0, "run_named_install.yaml")
	steps := h.run(t, 0, "run_named_use.yaml")
	require.Equal(t, "tool-v1\n", steps["use"].Stdout)
}

// The commands of a named sandbox that a step made: check finds the host
// fit, ls lists the sandbox, a step of another image fails and names the
// command that deletes it, shell runs a command with the input of dagu and
// exits with its exit code, or 128 and the number of the signal that ended
// it, a stop keeps the files, and after rm the next step makes the sandbox
// from its own image.
func TestSandboxCommands(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	check := h.dagu.RunWithEnv(h.env, "sandbox", "check")
	check.ExpectExitCode(0)
	check.ExpectStdout("This host can run sandboxes.\n")
	h.run(t, 0, "run_named_install.yaml")

	table := h.dagu.RunWithEnv(h.env, "sandbox", "ls")
	table.ExpectExitCode(0)
	rows := tableRows(t, table.Stdout())
	require.Len(t, rows, 2, table.Stdout())
	require.Equal(t, []string{"NAMESPACE", "NAME", "STATE", "IMAGE", "CPUS", "MEMORY", "DISK", "SIZE", "LAST", "USED"}, rows[0])
	require.Equal(t, []string{"default", "conformance-tool", "running", alpine}, rows[1][:4])

	ls := h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	var sandboxes []struct {
		Name, Image string
		Uses        []json.RawMessage
	}
	require.NoError(t, json.Unmarshal([]byte(ls.Stdout()), &sandboxes))
	require.Len(t, sandboxes, 1)
	require.Equal(t, "conformance-tool", sandboxes[0].Name)
	require.Equal(t, alpine, sandboxes[0].Image)
	require.Empty(t, sandboxes[0].Uses)

	steps := h.run(t, 1, "run_named_other_image.yaml")
	require.Contains(t, steps["look"].Error, "made from the image "+alpine+", not mirror.gcr.io/library/busybox:1.37")
	require.Contains(t, steps["look"].Error, `"dagu sandbox rm --namespace default conformance-tool"`)

	shell := h.dagu.RunWithStdin(h.env, strings.NewReader("input\n"), "sandbox", "shell", "conformance-tool", "--",
		"sh", "-c", `read -r line && echo "$line" && cat /opt/tool && exit 3`)
	shell.ExpectExitCode(3)
	shell.ExpectStdout("input\ntool-v1\n")
	killed := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "conformance-tool", "--", "sh", "-c", "kill -TERM $$")
	killed.ExpectExitCode(128 + int(syscall.SIGTERM))

	stop := h.dagu.RunWithEnv(h.env, "sandbox", "stop", "conformance-tool")
	stop.ExpectExitCode(0)
	stop.ExpectStdout("Stopped sandbox conformance-tool of namespace default.\n")
	steps = h.run(t, 0, "run_named_use.yaml")
	require.Equal(t, "tool-v1\n", steps["use"].Stdout)

	rm := h.dagu.RunWithEnv(h.env, "sandbox", "rm", "conformance-tool")
	rm.ExpectExitCode(0)
	rm.ExpectStdout("Deleted sandbox conformance-tool of namespace default.\n")
	steps = h.run(t, 0, "run_named_other_image.yaml")
	require.Equal(t, "new\n", steps["look"].Stdout)
}

// dagu sandbox shell passes on to its command a signal that would end it
// on the host.
func TestSandboxShellSignal(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	shell := h.dagu.StartWithEnv(h.env, "sandbox", "shell", "dev", "--image", alpine, "--",
		"sh", "-c", `trap "echo got TERM; exit 9" TERM; echo ready; while :; do sleep 0.1; done`)
	awaitStdout(t, shell, "ready\n")
	require.NoError(t, syscall.Kill(shell.PID(), syscall.SIGTERM))
	require.Equal(t, 9, shell.ExitCode(), shell.FailureOutput())
	require.Equal(t, "ready\ngot TERM\n", shell.Stdout())
}

// On a terminal, dagu sandbox shell gives its command a terminal of the
// same size, which follows a change of the size, and holds its own terminal
// in raw mode while the command runs, and as it was afterwards.
func TestSandboxShellTerminal(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	terminal, tty, err := pty.Open()
	require.NoError(t, err)
	defer func() { _ = terminal.Close() }()
	defer func() { _ = tty.Close() }()
	require.NoError(t, pty.Setsize(terminal, &pty.Winsize{Rows: 24, Cols: 80}))
	// The modes are read at this end: macOS takes the other one away once the
	// command that has it as its terminal ends.
	before, err := unix.IoctlGetTermios(int(terminal.Fd()), getTermios)
	require.NoError(t, err)

	cmd := h.dagu.Command(h.env, "sandbox", "shell", "dev", "--image", alpine, "--",
		"sh", "-c", `stty size; while [ "$(stty size)" = "24 80" ]; do sleep 0.1; done; stty size`)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	require.NoError(t, cmd.Start())
	var out lockedBuffer
	go func() { _, _ = io.Copy(&out, terminal) }()
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()

	awaitText(t, out.String, "24 80\r\n", exited)
	raw, err := unix.IoctlGetTermios(int(terminal.Fd()), getTermios)
	require.NoError(t, err)
	require.Zero(t, raw.Lflag&(unix.ECHO|unix.ICANON), "the terminal of dagu is raw while the command runs")
	require.NoError(t, pty.Setsize(terminal, &pty.Winsize{Rows: 50, Cols: 132}))
	awaitText(t, out.String, "50 132\r\n", exited)
	<-exited
	require.NoError(t, waitErr, out.String())
	after, err := unix.IoctlGetTermios(int(terminal.Fd()), getTermios)
	require.NoError(t, err)
	require.Equal(t, *before, *after, "the terminal of dagu is as it was")
}

// While a shell is open in a named sandbox, or a step runs in it, dagu
// sandbox stop and rm fail, say what uses the sandbox, and leave it as it
// is. dagu sandbox ls --json lists the step that uses it, with its DAG and
// its root run.
func TestSandboxInUse(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	shell := h.dagu.StartWithEnv(h.env, "sandbox", "shell", "conformance-tool", "--image", alpine, "--",
		"sh", "-c", "echo ready; sleep 600")
	awaitStdout(t, shell, "ready\n")
	for _, command := range []string{"stop", "rm"} {
		result := h.dagu.RunWithEnv(h.env, "sandbox", command, "conformance-tool")
		result.ExpectExitCode(1)
		result.ExpectStderrContains("sandbox conformance-tool of namespace default: the sandbox is in use: 1 shell is open in it")
	}
	shell.Stop()

	run := h.dagu.StartWithEnv(h.env, "start", "run_named_wait.yaml")
	awaitText(t, func() string {
		data, _ := os.ReadFile(h.dagu.ProjectPath("started")) //nolint:gosec // a file of the run
		return string(data)
	}, "started", run.Done())
	ls := h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	var sandboxes []struct {
		Name string
		Uses []struct{ DAG, Step, RootDAG, RootDAGRunID string }
	}
	require.NoError(t, json.Unmarshal([]byte(ls.Stdout()), &sandboxes))
	require.Len(t, sandboxes, 1, ls.Stdout())
	require.Len(t, sandboxes[0].Uses, 1, ls.Stdout())
	use := sandboxes[0].Uses[0]
	require.Equal(t, "run_named_wait", use.DAG)
	require.Equal(t, "wait", use.Step)
	require.Equal(t, "run_named_wait", use.RootDAG)
	require.NotEmpty(t, use.RootDAGRunID)
	stop := h.dagu.RunWithEnv(h.env, "sandbox", "stop", "conformance-tool")
	stop.ExpectExitCode(1)
	stop.ExpectStderrContains("the sandbox is in use: 1 step runs in it")

	h.dagu.WriteFile("done", "")
	require.Equal(t, 0, run.ExitCode(), run.FailureOutput())
}

// dagu sandbox ls lists the named sandboxes of every namespace, with a column
// NAMESPACE, and --namespace narrows the list to one namespace. A namespace created again under the name of a
// deleted one starts with no sandbox, for its shells and its steps alike.
// The deleted namespace keeps its sandboxes, which ls shows with the ID of
// the namespace, and which ls and rm reach by that ID.
func TestSandboxNamespaces(t *testing.T) {
	t.Parallel()

	namespaces := t.TempDir()
	h := newSandboxHost(t, "DAGU_NAMESPACES_DIR="+namespaces, smallSandboxes)
	h.dagu.RunWithEnv(h.env, "namespace", "create", "team").ExpectExitCode(0)
	for _, ns := range []string{"default", "team"} {
		shell := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "--namespace", ns, "--image", alpine, "dev", "--",
			"sh", "-c", "echo secret > /root/token")
		shell.ExpectExitCode(0)
	}

	ls := h.dagu.RunWithEnv(h.env, "sandbox", "ls")
	ls.ExpectExitCode(0)
	rows := tableRows(t, ls.Stdout())
	require.Len(t, rows, 3, ls.Stdout())
	require.Equal(t, []string{"NAMESPACE", "NAME", "STATE", "IMAGE", "CPUS", "MEMORY", "DISK", "SIZE", "LAST", "USED"}, rows[0])
	require.Equal(t, []string{"default", "dev", "running", alpine}, rows[1][:4])
	require.Equal(t, []string{"team", "dev", "running", alpine}, rows[2][:4])

	ls = h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--namespace", "team")
	ls.ExpectExitCode(0)
	rows = tableRows(t, ls.Stdout())
	require.Len(t, rows, 2, ls.Stdout())
	require.Equal(t, []string{"team", "dev", "running", alpine}, rows[1][:4])

	h.dagu.RunWithEnv(h.env, "namespace", "delete", "--yes", "team").ExpectExitCode(0)
	h.dagu.RunWithEnv(h.env, "namespace", "create", "team").ExpectExitCode(0)
	shell := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "--namespace", "team", "--image", alpine, "dev", "--",
		"sh", "-c", "cat /root/token 2>/dev/null || echo missing")
	shell.ExpectExitCode(0)
	shell.ExpectStdout("missing\n")
	require.NoError(t, os.MkdirAll(filepath.Join(namespaces, "team"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", "look.yaml"),
		[]byte("sandbox: { name: dev, image: "+alpine+" }\nsteps:\n  - id: look\n    run: test ! -e /root/token\n"), 0o600))
	look := h.dagu.RunWithEnv(h.env, "start", "--namespace", "team", "look")
	require.Equal(t, 0, look.ExitCode(), "stdout:\n%s\nstderr:\n%s", look.Stdout(), look.Stderr())

	ls = h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	var sandboxes []struct{ Namespace, DeletedNamespaceID, Name string }
	require.NoError(t, json.Unmarshal([]byte(ls.Stdout()), &sandboxes))
	require.Len(t, sandboxes, 3, ls.Stdout())
	deleted := sandboxes[2].DeletedNamespaceID
	require.NotEmpty(t, deleted, ls.Stdout())
	require.Equal(t, []struct{ Namespace, DeletedNamespaceID, Name string }{
		{"default", "", "dev"}, {"team", "", "dev"}, {"team", deleted, "dev"},
	}, sandboxes)
	label := "team (deleted, ID " + deleted + ")"
	ls = h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--namespace", deleted)
	ls.ExpectExitCode(0)
	require.Contains(t, ls.Stdout(), label)
	rm := h.dagu.RunWithEnv(h.env, "sandbox", "rm", "--namespace", deleted, "dev")
	rm.ExpectExitCode(0)
	rm.ExpectStdout("Deleted sandbox dev of namespace " + label + ".\n")
	// Once its last sandbox is deleted, the namespace is unknown.
	ls = h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--namespace", deleted)
	ls.ExpectNonZeroExitCode()
	ls.ExpectStderrContains(`namespace "` + deleted + `" does not exist`)
}

// The sandbox of a run without a name is its own.
func TestSandboxOfRun(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	for range 2 {
		steps := h.run(t, 0, "run_unnamed.yaml")
		require.Equal(t, "missing\n", steps["look"].Stdout)
	}
}

// withDependencies is a package.json that declares dependencies, beside
// which an install makes node_modules.
const withDependencies = `{"dependencies": {"esbuild": "^0.25.0"}}`

// An excluded folder of the working directory is the sandbox's own: the host
// keeps its files, which the step finds nowhere in the sandbox, and the next
// step sees what the sandbox wrote. node_modules names such a folder at any
// depth, also beside a package.json that declares dependencies and has none
// on the host yet, where Dagu makes an empty one. A step in web sees the
// same web/node_modules.
func TestSandboxExclude(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.Mkdir("node_modules/a")
	h.dagu.Mkdir("web/node_modules/a")
	h.dagu.WriteFile("web/package.json", withDependencies)
	h.dagu.WriteFile("api/package.json", withDependencies)

	steps := h.run(t, 0, "run_exclude.yaml")
	require.Empty(t, steps["write"].Stdout)
	require.Equal(t, "node_modules: b\nweb/node_modules: b\napi/node_modules: b\n", steps["next"].Stdout)
	require.Equal(t, "b\n", steps["inner"].Stdout)
	for folder, names := range map[string][]string{"node_modules": {"a"}, "web/node_modules": {"a"}, "api/node_modules": nil} {
		require.Equal(t, names, folderNames(t, h.dagu.ProjectPath(folder)), folder)
	}
}

// An entry with a slash names one folder: ./node_modules is the one at the
// top only, and the host shares the others.
func TestSandboxExcludeTopOnly(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.Mkdir("web/node_modules")

	h.run(t, 0, "run_exclude_top.yaml")
	require.Nil(t, folderNames(t, h.dagu.ProjectPath("node_modules")))
	require.Equal(t, []string{"b"}, folderNames(t, h.dagu.ProjectPath("web/node_modules")))
}

// A workspace of hundreds of packages below the working directory gets an
// excluded folder at its root, whose package.json declares only the
// workspace, and beside the package.json of each package.
func TestSandboxExcludePackages(t *testing.T) {
	t.Parallel()

	const packages = 300
	h := newSandboxHost(t)
	h.dagu.WriteFile("web/package.json", `{"private": true, "workspaces": ["packages/*"]}`)
	for i := range packages {
		pkg := fmt.Sprintf("web/packages/p%03d", i)
		h.dagu.WriteFile(pkg+"/package.json", withDependencies)
		h.dagu.WriteFile(pkg+"/src/index.js", "")
	}

	steps := h.run(t, 0, "run_exclude_packages.yaml")
	require.Equal(t, strconv.Itoa(packages), strings.TrimSpace(steps["install"].Stdout))
	require.Nil(t, folderNames(t, h.dagu.ProjectPath("web/node_modules")))
	for i := range packages {
		require.Nil(t, folderNames(t, h.dagu.ProjectPath(fmt.Sprintf("web/packages/p%03d/node_modules", i))))
	}
}

// A symbolic link where an excluded folder must be, here beside a
// package.json, fails the step before its command runs, and nothing is
// made where the link leads.
func TestSandboxExcludeLink(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.WriteFile("web/package.json", withDependencies)
	target := t.TempDir()
	require.NoError(t, os.Symlink(target, h.dagu.ProjectPath("web/node_modules")))

	steps := h.run(t, 1, "run_exclude_link.yaml")
	require.Equal(t, "failed", steps["install"].Status)
	require.Contains(t, steps["install"].Error, h.dagu.ProjectPath("web/node_modules")+" is a symbolic link, not a folder")
	require.Nil(t, folderNames(t, target))
}

// A package.json that declares no dependencies, as a build writes into its
// output to set the module type, gets no excluded folder, so that a later
// step can remove the output.
func TestSandboxExcludeClean(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	steps := h.run(t, 0, "run_exclude_clean.yaml")
	require.Equal(t, "cleaned\n", steps["rebuild"].Stdout)
	require.NoDirExists(t, h.dagu.ProjectPath("dist"))
}

// Without exclude, the sandbox keeps node_modules apart from the host's on
// macOS, whose packages do not run in it, and shares it on Linux, where
// Dagu makes no folder for the default.
func TestSandboxExcludeDefault(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.Mkdir("node_modules/a")

	h.run(t, 0, "run_exclude_default.yaml")
	if runtime.GOOS == "darwin" {
		require.Equal(t, []string{"a"}, folderNames(t, h.dagu.ProjectPath("node_modules")))
		return
	}
	require.Equal(t, []string{"a", "b"}, folderNames(t, h.dagu.ProjectPath("node_modules")))
	require.NoDirExists(t, h.dagu.ProjectPath(".venv"))
}

// On macOS, a command removes an excluded folder, which stays the
// sandbox's, and a folder that holds nothing but empty ones, the host's
// with it, but not one where the host keeps packages. On Linux, it can only
// empty them. The host's packages stay either way.
func TestSandboxExcludeRemove(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	for _, dir := range []string{"node_modules/a", "wt/node_modules", "pkgs/node_modules/a"} {
		h.dagu.Mkdir(dir)
	}

	steps := h.run(t, 0, "run_exclude_remove.yaml")
	if runtime.GOOS == "darwin" {
		require.Equal(t, "node_modules: removed\nwt: removed\npkgs: Directory not empty\nnode_modules: []\n", steps["remove"].Stdout)
		require.NoDirExists(t, h.dagu.ProjectPath("wt"))
	} else {
		require.Equal(t, "node_modules: Resource busy\nwt: Resource busy\npkgs: Resource busy\nnode_modules: []\n", steps["remove"].Stdout)
		require.DirExists(t, h.dagu.ProjectPath("wt/node_modules"))
	}
	require.Equal(t, []string{"a"}, folderNames(t, h.dagu.ProjectPath("node_modules")))
	require.Equal(t, []string{"a"}, folderNames(t, h.dagu.ProjectPath("pkgs/node_modules")))
}

// A named sandbox deletes what it kept in the excluded folders of a folder
// that the host removed as it starts next, so that a step in a folder made
// again at that place finds them empty. On Linux, it keeps them for a
// removed folder whose nearest folder above on the host is empty, as the
// mount point of a volume that is not mounted is.
func TestSandboxExcludeGone(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	folders := []string{"wt", "mnt/wt"}
	for _, dir := range folders {
		h.dagu.Mkdir(dir)
	}
	steps := h.run(t, 0, "run_exclude_gone.yaml")
	require.Empty(t, steps["wt"].Stdout)
	require.Empty(t, steps["mnt"].Stdout)

	for _, dir := range folders {
		require.NoError(t, os.RemoveAll(h.dagu.ProjectPath(dir)))
	}
	h.dagu.RunWithEnv(h.env, "sandbox", "stop", "conformance-gone").ExpectExitCode(0)
	h.run(t, 0, "run_exclude_gone_start.yaml")
	for _, dir := range folders {
		h.dagu.Mkdir(dir)
	}

	steps = h.run(t, 0, "run_exclude_gone.yaml")
	require.Empty(t, steps["wt"].Stdout)
	if runtime.GOOS == "darwin" {
		require.Empty(t, steps["mnt"].Stdout)
	} else {
		require.Equal(t, "a\n", steps["mnt"].Stdout)
	}
}

// folderNames returns the names in the folder dir, or nil when it is empty.
func folderNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A sandbox refuses the metadata address, private addresses and the host,
// and with network: [] every destination. The step's log names each refused
// destination once, with a reason that an entry of network removes only
// where one does. The REST API gives that entry for each such destination,
// and none that holds a secret.
func TestSandboxNetwork(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t, "SPEC117_SECRET_LABEL=Hidden-Label")
	hostIP := hostAddress(t)
	hostDest := net.JoinHostPort(hostIP, "8080")
	steps := h.run(t, 0, "run_network.yaml", "HOST_IP="+hostIP)

	refused := steps["refused"]
	require.Equal(t, "metadata refused\nmetadata refused again\nprivate refused\nhost refused\n", refused.Stdout)
	require.Equal(t, 1, strings.Count(refused.Stderr, refusedLine+"169.254.169.254:80: "))
	require.Contains(t, refused.Stderr, refusedLine+"10.255.255.1:8080: ")
	require.Contains(t, refused.Stderr, refusedLine+hostDest+": "+thisHost)

	none := steps["none"]
	require.Equal(t, "name refused\naddress refused\nmetadata refused\nhost refused\nsecret refused\n", none.Stdout)
	require.Contains(t, none.Stderr, refusedLine+"example.com:443: ")
	require.Contains(t, none.Stderr, refusedLine+"1.1.1.1:443: ")
	require.Contains(t, none.Stderr, refusedLine+"169.254.169.254:80: "+linkAddress)
	require.Contains(t, none.Stderr, refusedLine+hostDest+": "+thisHost)
	require.Contains(t, none.Stderr, refusedLine+"*******.example.com:443: ")
	require.NotContains(t, none.Stderr, "hidden-label")

	allowedBy := h.allowedBy(t, "run_network")
	require.Equal(t, map[string]string{
		"10.255.255.1:8080": "10.255.255.1:8080",
		hostDest:            "host.internal:8080",
	}, allowedBy["refused"])
	require.Equal(t, map[string]string{
		"example.com:443": "example.com",
		"1.1.1.1:443":     "1.1.1.1",
		hostDest:          "host.internal:8080",
	}, allowedBy["none"])
}

// allowedBy returns what the REST API of a server of h gives, for each step
// of the latest run of the DAG name, of the entries that allow the
// destinations that its sandbox refused.
func (h sandboxHost) allowedBy(t *testing.T, name string) map[string]map[string]string {
	t.Helper()
	port := strconv.Itoa(harness.FreePort(t))
	address := net.JoinHostPort("127.0.0.1", port)
	server := h.dagu.StartWithEnv(append(slices.Clone(h.env), "DAGU_AUTH_MODE=none"),
		"server", "--host=127.0.0.1", "--port="+port)
	defer server.Stop()
	waitForService(t, server, address)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+address+"/api/v1/dag-runs/"+name+"/latest", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	var details struct {
		DagRunDetails struct {
			Nodes []struct {
				Step    struct{ Name string }
				Sandbox struct{ AllowedBy map[string]string }
			}
		}
	}
	require.NoError(t, json.Unmarshal(body, &details))
	allowed := map[string]map[string]string{}
	for _, node := range details.DagRunDetails.Nodes {
		allowed[node.Step.Name] = node.Sandbox.AllowedBy
	}
	return allowed
}

// host.internal leads to the port of the loopback interface of the host that
// network lists, and to no other port. "*" beside it reaches public
// addresses.
func TestSandboxHostInternal(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	listed, other := listenLoopback(t), listenLoopback(t)
	h.dagu.WriteFile("run_host_internal.yaml", `type: chain
working_dir: .
sandbox:
  image: mirror.gcr.io/library/alpine:3.22
  network: ["*", "host.internal:`+listed+`"]
steps:
  - id: reach
    run: |
      nc -z -w 5 host.internal `+listed+` && echo listed
      nc -z -w 5 host.internal `+other+` || echo other refused
      nc -z -w 5 mirror.gcr.io 443 && echo public
`)

	reach := h.run(t, 0, "run_host_internal.yaml")["reach"]
	require.Equal(t, "listed\nother refused\npublic\n", reach.Stdout, reach.Stderr)
	require.Contains(t, reach.Stderr, refusedLine+"host.internal:"+other+": "+thisHost)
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

// A script with a shebang, a list of commands, stdin and timeouts work as on
// the host. A command without stdin reads a device, /dev/null, and not a pipe,
// by which a program such as rg tells that it has no input to search. The
// shell is looked up in the sandbox.
func TestSandboxRunForms(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	steps := h.run(t, 1, "run_forms.yaml")

	require.Equal(t, "shebang ran\n", steps["shebang"].Stdout)
	require.Equal(t, "one\ntwo\n", steps["list"].Stdout)
	require.Equal(t, "from the stdin file\n", steps["stdin"].Stdout)
	require.Equal(t, "no input\n", steps["no_stdin"].Stdout)
	require.Equal(t, "failed", steps["timeout"].Status)
	require.Contains(t, steps["timeout"].Error, "timed out")
	require.Equal(t, "failed", steps["bash"].Status)
	require.Contains(t, steps["bash"].Error, `"bash" is not in the PATH`)
}

// A step cannot use a symbolic link that a sandboxed step made in the shared
// working directory to reach a file of the host. The step whose stdin file or
// stdout file is such a link fails, and the host's file stays as it was.
func TestSandboxPlantedLinks(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	hostFile := filepath.Join(t.TempDir(), "host-file")
	require.NoError(t, os.WriteFile(hostFile, []byte("host\n"), 0o600))

	steps := h.run(t, 1, "run_links.yaml", "HOST_FILE="+hostFile)

	require.Equal(t, "succeeded", steps["plant"].Status, steps["plant"].Error)
	for _, name := range []string{"stdin", "redirect"} {
		require.Equal(t, "failed", steps[name].Status, name)
		require.Contains(t, steps[name].Error, "is a symbolic link", name)
	}
	require.NotContains(t, steps["stdin"].Stdout, "host")
	data, err := os.ReadFile(hostFile) //nolint:gosec // a file of the test
	require.NoError(t, err)
	require.Equal(t, "host\n", string(data))
}

// hostAddress returns an IPv4 address of this host that is not a loopback
// one.
func hostAddress(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && !ipNet.IP.IsLoopback() && ipNet.IP.To4() != nil {
			return ipNet.IP.String()
		}
	}
	t.Fatal("this host has no IPv4 address but loopback ones")
	return ""
}

// tableRows returns the fields of each line of a table that a command
// printed.
func tableRows(t *testing.T, out string) [][]string {
	t.Helper()
	var rows [][]string
	for line := range strings.Lines(strings.TrimSpace(out)) {
		rows = append(rows, strings.Fields(line))
	}
	return rows
}

// awaitStdout waits until p printed want to its stdout.
func awaitStdout(t *testing.T, p *harness.Process, want string) {
	t.Helper()
	awaitText(t, p.Stdout, want, p.Done())
}

// awaitText waits until what text returns contains want. It fails once
// ended is closed, as when the command that would write it ended.
func awaitText(t *testing.T, text func() string, want string, ended <-chan struct{}) {
	t.Helper()
	deadline := time.After(sandboxCommandTimeout)
	for !strings.Contains(text(), want) {
		select {
		case <-ended:
			if !strings.Contains(text(), want) {
				t.Fatalf("the command ended, and %q holds no %q", text(), want)
			}
		case <-deadline:
			t.Fatalf("after %s, %q holds no %q", sandboxCommandTimeout, text(), want)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// lockedBuffer is a buffer that a test reads while a command writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// stopOwners ends the owners of the sandboxes in home, which outlive the
// runs that use a named sandbox, and waits until no process holds a file in
// home.
func stopOwners(t *testing.T, home string) {
	t.Helper()
	deadline := time.Now().Add(ownerWait)
	for {
		holders := processesIn(home)
		if len(holders) == 0 {
			return
		}
		for _, pid := range holders {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if time.Now().After(deadline) {
			t.Errorf("processes %v still hold files in %s", holders, home)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
