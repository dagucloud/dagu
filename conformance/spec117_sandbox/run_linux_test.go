// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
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
	// ownerWait bounds the wait for the processes of sandboxes to end.
	ownerWait = 30 * time.Second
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
		env:  append([]string{switchOn, "DAGU_HOME=" + home}, env...),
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

// The commands of a named sandbox that a step made: ls lists it, a step
// of another image fails and names the command that deletes the sandbox,
// shell runs a command with the input of dagu and exits with its exit
// code, a stop keeps the files, and after rm the next step makes the
// sandbox from its own image.
func TestSandboxCommands(t *testing.T) {
	t.Parallel()

	const alpine = "mirror.gcr.io/library/alpine:3.22"
	h := newSandboxHost(t)
	h.run(t, 0, "run_named_install.yaml")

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
	require.Contains(t, steps["look"].Error, `"dagu sandbox rm conformance-tool"`)

	shell := h.dagu.RunWithStdin(h.env, strings.NewReader("input\n"), "sandbox", "shell", "conformance-tool", "--",
		"sh", "-c", `read -r line && echo "$line" && cat /opt/tool && exit 3`)
	shell.ExpectExitCode(3)
	shell.ExpectStdout("input\ntool-v1\n")

	stop := h.dagu.RunWithEnv(h.env, "sandbox", "stop", "conformance-tool")
	stop.ExpectExitCode(0)
	stop.ExpectStdout("Stopped sandbox conformance-tool.\n")
	steps = h.run(t, 0, "run_named_use.yaml")
	require.Equal(t, "tool-v1\n", steps["use"].Stdout)

	rm := h.dagu.RunWithEnv(h.env, "sandbox", "rm", "conformance-tool")
	rm.ExpectExitCode(0)
	rm.ExpectStdout("Deleted sandbox conformance-tool.\n")
	steps = h.run(t, 0, "run_named_other_image.yaml")
	require.Equal(t, "new\n", steps["look"].Stdout)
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

// An excluded folder of the working directory is the sandbox's own: the host
// keeps its files, and the next step sees what the sandbox wrote.
func TestSandboxExclude(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.Mkdir("node_modules/a")

	steps := h.run(t, 0, "run_exclude.yaml")
	require.Empty(t, steps["write"].Stdout)
	require.Equal(t, "b\n", steps["next"].Stdout)
	entries, err := os.ReadDir(h.dagu.ProjectPath("node_modules"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "a", entries[0].Name())
}

// A sandbox refuses the metadata address, private addresses and the host,
// and with network: [] every destination. The step's log names each refused
// destination once.
func TestSandboxNetwork(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	hostIP := hostAddress(t)
	steps := h.run(t, 0, "run_network.yaml", "HOST_IP="+hostIP)

	refused := steps["refused"]
	require.Equal(t, "metadata refused\nmetadata refused again\nprivate refused\nhost refused\n", refused.Stdout)
	require.Equal(t, 1, strings.Count(refused.Stderr, refusedLine+"169.254.169.254:80: "))
	require.Contains(t, refused.Stderr, refusedLine+"10.255.255.1:8080: ")
	require.Contains(t, refused.Stderr, refusedLine+net.JoinHostPort(hostIP, "8080")+": "+thisHost)

	none := steps["none"]
	require.Equal(t, "name refused\naddress refused\n", none.Stdout)
	require.Contains(t, none.Stderr, refusedLine+"example.com:443: ")
	require.Contains(t, none.Stderr, refusedLine+"1.1.1.1:443: ")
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
// the host. The shell is looked up in the sandbox.
func TestSandboxRunForms(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	steps := h.run(t, 1, "run_forms.yaml")

	require.Equal(t, "shebang ran\n", steps["shebang"].Stdout)
	require.Equal(t, "one\ntwo\n", steps["list"].Stdout)
	require.Equal(t, "from the stdin file\n", steps["stdin"].Stdout)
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

// processesIn returns the processes that have a file in dir open.
func processesIn(dir string) []int {
	procs, _ := os.ReadDir("/proc")
	var pids []int
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		fds, _ := os.ReadDir(filepath.Join("/proc", p.Name(), "fd"))
		for _, fd := range fds {
			target, _ := os.Readlink(filepath.Join("/proc", p.Name(), "fd", fd.Name()))
			if strings.HasPrefix(target, dir+"/") {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}
