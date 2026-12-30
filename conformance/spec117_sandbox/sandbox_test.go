// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/upgrade"
)

const (
	// inheritHint ends the refusal of a step that would run in the sandbox
	// of the DAG.
	inheritHint = "set sandbox: false on the step to run it without the sandbox of the DAG"
	// inContainer is the error of each sandbox of a Dagu in a container.
	inContainer = "this host cannot start a sandbox:\n" +
		"- Dagu runs in a container, where no sandbox runs, whatever the container allows.\n" +
		"  Run the sandboxed steps with Dagu installed on a Linux host or a Mac, as the server or as a worker."
)

func TestSandboxErrors(t *testing.T) {
	t.Parallel()

	const (
		remote = "its provider or a fallback entry is a remote agent, which runs on another host"
		acp    = "its provider or a fallback entry is an ACP agent, which does not support it yet"
	)
	for _, tc := range []struct {
		file  string
		parts []string
	}{
		{"invalid_null.yaml", []string{"sandbox", "must be an object, true, false, or the name of a sandbox"}},
		{"invalid_unknown_key.yaml", []string{"sandbox.img", "unknown key"}},
		{"invalid_name.yaml", []string{"sandbox.name", `"Dev_1"`}},
		{"invalid_undescribed.yaml", []string{"steps[0].sandbox", `no sandbox "dev" is described`}},
		{"invalid_described_twice.yaml", []string{`the sandbox "dev" is described two times`}},
		{"invalid_described_twice_sizes.yaml", []string{`the sandbox "dev" is described two times`}},
		// The default of exclude depends on the host, so one that is left
		// out differs from every list, also the default of a Mac.
		{"invalid_described_twice_exclude.yaml", []string{`the sandbox "dev" is described two times`}},
		{"invalid_setup_empty.yaml", []string{"sandbox.setup", "is empty; remove the key if the sandbox needs no setup"}},
		{"invalid_exclude.yaml", []string{"sandbox.exclude", `"../other"`}},
		{"invalid_exclude_absolute.yaml", []string{"sandbox.exclude", `"/etc"`, "relative path"}},
		// A slash names one path, so a slash at the end is refused rather than
		// read as the folder at the top only.
		{"invalid_exclude_trailing_slash.yaml", []string{"sandbox.exclude", `"node_modules/"`, "no slash at the end"}},
		{"invalid_network.yaml", []string{"sandbox.network", `"https://example.com"`}},
		{"invalid_network_list.yaml", []string{"sandbox.network", `"a.com,b.com"`, `expected "*", a host name`}},
		{"invalid_network_reference.yaml", []string{"sandbox.network", `"${params.host}"`, "network takes no reference"}},
		{"invalid_network_port.yaml", []string{"sandbox.network", "from 1 to 65535"}},
		{"invalid_network_host_internal.yaml", []string{"sandbox.network", `"host.internal"`, "host.internal needs a port"}},
		{"invalid_memory.yaml", []string{"sandbox.memory", "MiB or GiB"}},
		{"invalid_memory_small.yaml", []string{"sandbox.memory", "must be at least 64MiB, got 32MiB"}},
		{"invalid_cpus.yaml", []string{"sandbox.cpus", "must be at least 1, got 0"}},
		{"invalid_cpus_text.yaml", []string{"sandbox.cpus", `must be a whole number, got "2" of type string`}},
		{"invalid_cpus_large.yaml", []string{"sandbox.cpus", "2147483648 is too large"}},
		{"invalid_disk_large.yaml", []string{"sandbox.disk", "4294967297GiB is too large"}},
		{"invalid_dag_false.yaml", []string{"sandbox", "false is valid only on a step"}},
		// A dollar that starts no reference is a character of the name.
		{"invalid_name_dollar.yaml", []string{"sandbox.name", `"Bad Name_$"`}},
		// The string form is literal.
		{"invalid_string_name_reference.yaml", []string{"field 'sandbox'", `"dev-${params.env}"`}},
		{"invalid_http.yaml", []string{`step "a"`, `only run, harness.run, and agent.run steps can, not action "http.request"`}},
		{"invalid_human_task.yaml", []string{`step "a"`, `only run, harness.run, and agent.run steps can, not action "human.task"`}},
		{"invalid_step_container.yaml", []string{`step "a"`, "it has a container"}},
		{"invalid_dag_step_container.yaml", []string{`step "a"`, "it has a container", inheritHint}},
		{"invalid_dag_container.yaml", []string{"a DAG cannot have both sandbox and container"}},
		{"invalid_step_in_dag_container.yaml", []string{`step "a"`, "it runs in the container of the DAG"}},
		{"invalid_ssh.yaml", []string{`step "a"`, "it runs its command over SSH on another host"}},
		{"invalid_nodes.yaml", []string{`step "a"`, "a step with nodes runs on other hosts"}},
		{"invalid_node_required.yaml", []string{`step "a"`, "it runs on the node that the run is bound to"}},
		{"invalid_acp_agent.yaml", []string{`step "a"`, acp}},
		{"invalid_agent_run_acp.yaml", []string{`step "a"`, acp}},
		{"invalid_dag_agent_run_acp_fallback.yaml", []string{`step "a"`, acp, inheritHint}},
		{"invalid_managed_opencode.yaml", []string{`step "a"`, "managed: true runs OpenCode in the managed server of the host"}},
		{"invalid_remote_agent.yaml", []string{`step "a"`, remote}},
		{"invalid_agent_run_remote.yaml", []string{`step "a"`, remote}},
		{"invalid_remote_fallback.yaml", []string{`step "a"`, remote}},
		{"invalid_dag_remote_fallback.yaml", []string{`step "a"`, remote, inheritHint}},
		{"invalid_handler.yaml", []string{"handler_on.exit.sandbox", `no sandbox "dev" is described`}},
		// The key of the handler in another letter case still names it.
		{"invalid_handler_letter_case.yaml", []string{"handler_on.exit.sandbox", `no sandbox "dev" is described`}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).Run("validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.parts...)
		})
	}
}

// The sandbox of the DAG skips the steps it is not meant for: an action
// other than run, harness.run, and agent.run, human.task included, a
// harness.run or agent.run step whose agents all run on another host, a step
// with nodes, and a run step of a DAG with ssh or node: required. It is the
// default of an agent.run step that runs on this host. A size that one
// description of a name leaves out agrees with any other.
func TestSandboxForms(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"valid_forms.yaml", "valid_dag.yaml", "valid_dag_true.yaml", "valid_node_required.yaml", "valid_ssh.yaml", "valid_described_sizes.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			harness.NewRunner(t).Run("validate", file).ExpectExitCode(0)
		})
	}
}

// A command fails before it does anything when a variable gives a setting
// of the host a value that breaks its rule, and the error names the key.
func TestSandboxSettingRefused(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).RunWithEnv([]string{"DAGU_SANDBOX_DEFAULT_MEMORY=32MiB"}, "validate", "valid_dag.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("sandbox.default_memory must be at least 64MiB, got 32MiB")
}

// A base config cannot have the key, sandbox: false included: not on the DAG,
// a step, or a handler.
func TestSandboxInBaseConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ base, field string }{
		{"dag.yaml", "sandbox"},
		{"step.yaml", "steps[0].sandbox"},
		{"step_off.yaml", "steps[0].sandbox"},
		{"handler.yaml", "handler_on.exit.sandbox"},
		{"handler_off.yaml", "handler_on.exit.sandbox"},
	} {
		t.Run(tc.base, func(t *testing.T) {
			t.Parallel()

			base, err := filepath.Abs(filepath.Join("testdata", "base", tc.base))
			require.NoError(t, err)
			result := harness.NewRunner(t).RunWithEnv([]string{"DAGU_BASE_CONFIG=" + base}, "validate", filepath.Join("base", "plain.yaml"))
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.field, "a base config cannot have a sandbox")
		})
	}
}

// A host that cannot start a sandbox refuses each sandboxed step, a step of a
// foreach body, a handler, a harness.run step, and an agent.run step
// included, and runs none of their commands. On Linux, a dagu without the
// programs of sandboxes beside it is such a host.
func TestSandboxFailsClosed(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu = dagu.WithBinary(harness.CopyBinary(t, t.TempDir()))
	requireFailsClosed(t, dagu, unfitHost())
}

// A Dagu in a container runs no sandbox, whatever the container allows, and
// on every system: dagu sandbox offers only check, which says only that,
// each sandboxed step fails with it, and no command of a step runs.
// Kubernetes sets KUBERNETES_SERVICE_HOST in each container of a pod.
func TestSandboxInContainer(t *testing.T) {
	t.Parallel()

	const pod = "KUBERNETES_SERVICE_HOST=10.96.0.1"
	dagu := harness.NewRunner(t)
	require.Equal(t, []string{"check"}, offeredCommands(t, dagu.RunWithEnv([]string{pod}, "sandbox", "--help")))
	check := dagu.RunWithEnv([]string{pod}, "sandbox", "check")
	check.ExpectExitCode(1)
	check.ExpectStderr("Error: " + inContainer + "\n")
	requireFailsClosed(t, dagu, inContainer, pod)
}

// requireFailsClosed starts fails_closed.yaml with the variables in env,
// and checks that each of its steps failed with an error that contains
// want, and that none of their commands ran.
func requireFailsClosed(t *testing.T, dagu *harness.Runner, want string, env ...string) {
	t.Helper()

	trace := t.TempDir()
	env = append(env, "TRACE="+trace, "DAGU_ENV_PASSTHROUGH=TRACE",
		"DAGU_HOME="+filepath.Join(t.TempDir(), "dagu"))
	dagu.RunWithEnv(env, "start", "fails_closed.yaml").ExpectExitCode(1)

	status := dagu.RunWithEnv(env, "status", "--format", "json", "fails_closed.yaml")
	status.ExpectExitCode(0)
	var run struct {
		Steps []struct{ Name, Status, Error string }
	}
	require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
	errs := map[string]string{}
	for _, step := range run.Steps {
		require.Equal(t, "failed", step.Status, step.Name)
		errs[step.Name] = step.Error
	}
	require.Len(t, errs, 5)
	require.Contains(t, errs["write"], want)
	require.Contains(t, errs["each"], want)
	require.Contains(t, errs["onExit"], want)
	require.Contains(t, errs["agent"], want)
	require.Contains(t, errs["review"], want)

	entries, err := os.ReadDir(trace)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// unfitHost is part of the error of a step on a host that cannot start a
// sandbox: inContainer in a container, on Windows that none runs there, and
// elsewhere the head of the list of what the host lacks. The list itself
// depends on whether the build of dagu pins the programs of sandboxes, and
// on how dagu was installed. The dagu of a test runs in the container of the
// test, if any.
func unfitHost() string {
	switch {
	case upgrade.RunningInContainer():
		return inContainer
	case goruntime.GOOS == "windows":
		return unsupportedSystem
	default:
		return "this host cannot start a sandbox:"
	}
}

// unsupportedSystem is part of what a host says on which no sandbox runs.
const unsupportedSystem = "Sandboxes do not run on windows."

// dagu dry does not look up the commands of sandboxed run steps, nor the CLI
// of sandboxed harness.run and agent.run steps, on this host.
func TestSandboxDryRun(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).Run("dry", "--format", "json", "fails_closed.yaml")
	result.ExpectExitCode(0)
	var report struct {
		Checks []struct{ Step, Field, Message string }
	}
	require.NoError(t, json.Unmarshal([]byte(result.Stdout()), &report))
	require.Empty(t, report.Checks)
}

// sandboxesRun reports whether Dagu ever starts a sandbox on the platform of
// this test: Linux on x86-64 or ARM64, and macOS with the ARM64 build,
// outside a container.
func sandboxesRun() bool {
	return slices.Contains([]string{"linux/amd64", "linux/arm64", "darwin/arm64"}, goruntime.GOOS+"/"+goruntime.GOARCH) &&
		!upgrade.RunningInContainer()
}

// dagu sandbox offers check on every host, and the commands that manage
// sandboxes only on the platforms where sandboxes run.
func TestSandboxHelp(t *testing.T) {
	t.Parallel()

	want := []string{"check"}
	if sandboxesRun() {
		want = []string{"cache", "check", "ls", "rm", "shell", "sign-in", "sign-out", "stop"}
	}
	require.Equal(t, want, offeredCommands(t, harness.NewRunner(t).Run("sandbox", "--help")))
}

// offeredCommands returns the commands that help, the result of dagu
// sandbox --help, lists.
func offeredCommands(t *testing.T, help *harness.Result) []string {
	t.Helper()

	help.ExpectExitCode(0)
	_, list, found := strings.Cut(help.Stdout(), "Available Commands:\n")
	require.True(t, found, help.Stdout())
	list, _, _ = strings.Cut(list, "\n\n")
	var offered []string
	for line := range strings.Lines(list) {
		offered = append(offered, strings.Fields(line)[0])
	}
	return offered
}

// A host without named sandboxes lists none, and a stop or a deletion of
// one fails.
func TestSandboxCommandsNone(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	ls := dagu.RunWithEnv(env, "sandbox", "ls")
	ls.ExpectExitCode(0)
	ls.ExpectStdout("No sandboxes\n")
	ls = dagu.RunWithEnv(env, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	ls.ExpectStdout("[]\n")
	for _, command := range []string{"stop", "rm"} {
		result := dagu.RunWithEnv(env, "sandbox", command, "dev")
		result.ExpectExitCode(1)
		result.ExpectStderrContains("sandbox dev of namespace default: the sandbox does not exist")
	}
}

// A host that never ran a sandbox keeps no image or agent CLI: the cache
// lists none, a deletion of an ID fails, and one of what nothing needs
// deletes nothing. None of them makes the folder of the sandboxes.
func TestSandboxCacheNone(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home}
	ls := dagu.RunWithEnv(env, "sandbox", "cache", "ls")
	ls.ExpectExitCode(0)
	ls.ExpectStdout("No images or agent CLIs\n")
	ls = dagu.RunWithEnv(env, "sandbox", "cache", "ls", "--json")
	ls.ExpectExitCode(0)
	ls.ExpectStdout("[]\n")
	rm := dagu.RunWithEnv(env, "sandbox", "cache", "rm", "3f9a1c2b7d4e")
	rm.ExpectExitCode(1)
	rm.ExpectStderr("Error: no image or agent CLI has an ID that starts with 3f9a1c2b7d4e\n")
	rm = dagu.RunWithEnv(env, "sandbox", "cache", "rm", "--unused")
	rm.ExpectExitCode(0)
	rm.ExpectStdout("No image or agent CLI is unused.\n")
	require.NoDirExists(t, filepath.Join(home, "data", "sandboxes"))
}

// A host without sign-ins lists each agent CLI that a person can sign in as
// not signed in, and a sign-out of one fails. A sign-in of a CLI that Dagu
// does not sign in fails and names those that it does.
func TestSandboxSignInsNone(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	list := dagu.RunWithEnv(env, "sandbox", "sign-in")
	list.ExpectExitCode(0)
	list.ExpectStdout("CLI     SIGNED IN\nclaude  no\ncodex   no\n")
	signOut := dagu.RunWithEnv(env, "sandbox", "sign-out", "claude")
	signOut.ExpectExitCode(1)
	signOut.ExpectStderrContains("claude has no sign-in")
	unknown := dagu.RunWithEnv(env, "sandbox", "sign-in", "amp")
	unknown.ExpectExitCode(1)
	unknown.ExpectStderrContains(`"amp" is no agent CLI that Dagu signs in; these are claude, codex`)
}

// On an install of Dagu that does not carry the programs of sandboxes, here
// the npm package, dagu sandbox check says that the install lacks them and
// how to get them, and exits with 1. The fix for npm does not depend on
// whether the build of dagu pins the programs, so it is the same for every
// build that the test runs. In a container and on Windows, the check refuses
// before it looks at the install.
func TestSandboxCheckLacking(t *testing.T) {
	t.Parallel()

	// npm installs dagu in node_modules.
	pkg := filepath.Join(t.TempDir(), "node_modules", "@dagucloud", "dagu")
	require.NoError(t, os.MkdirAll(pkg, 0o700))
	npm := harness.NewRunner(t).WithBinary(harness.CopyBinary(t, pkg))
	result := npm.Run("sandbox", "check")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(unfitHost())
	if upgrade.RunningInContainer() || goruntime.GOOS == "windows" {
		return
	}
	result.ExpectStderrContains(
		"The npm package of Dagu does not carry them. Install Dagu with the installer script, which does:",
		"curl -fsSL https://raw.githubusercontent.com/dagucloud/dagu/main/scripts/installer.sh | bash")
}
