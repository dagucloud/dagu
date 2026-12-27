// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// namespacesInstall is the install of Spec 102 "Examples": the default
// namespace, intraday, and day-ahead, with a library. Each DAG writes the
// DAGU_NAMESPACE its step gets to a file named after the DAG.
type namespacesInstall struct {
	dagu *harness.Runner
	home string
	out  string
	env  []string
}

func newNamespacesInstall(t *testing.T) namespacesInstall {
	t.Helper()
	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	in := namespacesInstall{
		dagu: dagu,
		home: home,
		out:  t.TempDir(),
		env: []string{
			"DAGU_HOME=" + home,
			"DAGU_ALT_DAGS_DIR=" + filepath.Join(home, "library"),
		},
	}
	for _, name := range []string{"intraday", "day-ahead"} {
		in.run(t, "namespace", "create", name).ExpectExitCode(0)
	}
	in.writeDAG(t, "dags/cleanup.yaml")
	in.writeDAG(t, "namespaces/intraday/forecast.yaml")
	in.writeDAG(t, "namespaces/day-ahead/auction.yaml")
	return in
}

func (in namespacesInstall) writeDAG(t *testing.T, rel string) {
	t.Helper()
	name := strings.TrimSuffix(filepath.Base(rel), ".yaml")
	out := filepath.ToSlash(filepath.Join(in.out, name))
	path := filepath.Join(in.home, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil,
		"steps:\n  - id: record\n    run: printf '%%s' \"$DAGU_NAMESPACE\" > '%s'\n", out), 0o600))
}

func (in namespacesInstall) run(t *testing.T, args ...string) *harness.Result {
	t.Helper()
	return in.dagu.RunWithEnv(in.env, args...)
}

// namespaceOf returns the DAGU_NAMESPACE that the last run of the DAG name
// got, or "" when it did not run.
func (in namespacesInstall) namespaceOf(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(in.out, name))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(in.out, name)))
	return string(data)
}

// TestCLIChoosesNamespace proves Spec 102 "Choosing a Namespace in the CLI"
// and "Steps": a command addresses --namespace, else DAGU_NAMESPACE, else
// the namespace of the current directory, else the default namespace, and
// each step of the run gets DAGU_NAMESPACE set to its run's namespace. The
// old --project and DAGU_PROJECT still address one, with a warning.
func TestCLIChoosesNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	namespaces := filepath.Join(in.home, "namespaces")

	tests := []struct {
		dir       string
		env       []string
		args      []string
		dag       string
		namespace string
		warning   string
	}{
		{dir: filepath.Join(namespaces, "intraday"), args: []string{"start", "forecast"}, dag: "forecast", namespace: "intraday"},
		{dir: filepath.Join(namespaces, "intraday"), args: []string{"start", "--namespace", "day-ahead", "auction"}, dag: "auction", namespace: "day-ahead"},
		{env: []string{"DAGU_NAMESPACE=Intraday"}, args: []string{"start", "forecast"}, dag: "forecast", namespace: "intraday"},
		{args: []string{"start", "cleanup"}, dag: "cleanup", namespace: "default"},
		{dir: namespaces, args: []string{"start", "cleanup"}, dag: "cleanup", namespace: "default"},
		{args: []string{"start", "--project", "day-ahead", "auction"}, dag: "auction", namespace: "day-ahead",
			warning: "--project is read as --namespace until v3.1; rename it"},
		{env: []string{"DAGU_PROJECT=Intraday"}, args: []string{"start", "forecast"}, dag: "forecast", namespace: "intraday",
			warning: "DAGU_PROJECT is read as DAGU_NAMESPACE until v3.1; rename it"},
	}
	for _, tt := range tests {
		dagu := in.dagu
		if tt.dir != "" {
			dagu = dagu.InDir(tt.dir)
		}
		result := dagu.RunWithEnv(append(slices.Clone(in.env), tt.env...), tt.args...)
		result.ExpectExitCode(0)
		if tt.warning != "" {
			result.ExpectStderrContains(tt.warning)
		}
		require.Equal(t, tt.namespace, in.namespaceOf(t, tt.dag), "%v in %s", tt.args, tt.dir)
	}

	forecast := filepath.Join(namespaces, "intraday", "forecast.yaml")
	result := in.run(t, "start", "--namespace", "day-ahead", forecast)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("belongs to namespace intraday")
	require.Empty(t, in.namespaceOf(t, "forecast"))

	result = in.run(t, "start", "--namespace", "nowhere", "cleanup")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`namespace "nowhere" does not exist; --namespace names it`)
	require.Empty(t, in.namespaceOf(t, "cleanup"), "starts no run")
}

// TestCLINamespaceCommands proves Spec 102 "CLI": dagu namespace create and
// dagu namespace list, and that create refuses a name that is taken. The old
// dagu project still lists them, with a warning.
func TestCLINamespaceCommands(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)

	result := in.run(t, "namespace", "list")
	result.ExpectExitCode(0)
	lines := strings.Split(strings.TrimSpace(result.Stdout()), "\n")
	require.Len(t, lines, 4, result.Stdout())
	for i, name := range []string{"default", "day-ahead", "intraday"} {
		require.Equal(t, name, strings.Fields(lines[i+1])[0])
	}
	legacy := in.run(t, "project", "list")
	legacy.ExpectExitCode(0)
	legacy.ExpectStderrContains("dagu project is read as dagu namespace until v3.1; rename it")
	require.Equal(t, result.Stdout(), legacy.Stdout())

	result = in.run(t, "namespace", "create", "Intraday")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("a namespace with this name already exists")
}

// TestCLICreateRefusesBadNames proves Spec 102 "Names": dagu namespace create
// refuses each name that breaks the name rules and stores nothing, and
// takes a name of 64 characters.
func TestCLICreateRefusesBadNames(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)

	for _, name := range []string{
		"Bad Name", "-ops", "_internal", "my.namespace", "天気予報", "Default", "COM1", "lpt9", strings.Repeat("a", 65),
	} {
		// "--" passes a name that starts with "-" as the argument.
		result := in.run(t, "namespace", "create", "--", name)
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains("invalid namespace name")
		require.NoDirExists(t, filepath.Join(in.home, "namespaces", name))
	}
	require.Equal(t, []string{"default", "day-ahead", "intraday"}, in.namespaceNames(t))

	in.run(t, "namespace", "create", strings.Repeat("a", 64)).ExpectExitCode(0)
}

// TestStrayDirectoryNotNamespace proves Spec 102 "Registry": a directory
// under paths.namespaces_dir that no registered namespace uses is not a
// namespace, though it holds a DAG, a base.yaml, and a dagu.json. Neither
// dagu namespace list nor /namespaces lists it, neither a command nor the API
// addresses it, and no search finds its DAG.
func TestStrayDirectoryNotNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	in.writeDAG(t, "namespaces/stray/nowcast.yaml")
	stray := filepath.Join(in.home, "namespaces", "stray")
	require.NoError(t, os.WriteFile(filepath.Join(stray, "base.yaml"), []byte("env:\n  - REGION: eu\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stray, "dagu.json"), []byte(`{"name":"stray"}`), 0o600))

	require.Equal(t, []string{"default", "day-ahead", "intraday"}, in.namespaceNames(t))
	result := in.run(t, "start", "--namespace", "stray", "nowcast")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`namespace "stray" does not exist`)
	require.Empty(t, in.namespaceOf(t, "nowcast"))

	server, base := startNamespacesServer(t, in)
	defer server.Stop()
	list := listedNamespaces(t, base, "")
	require.Equal(t, map[string]string{"default": "active", "day-ahead": "active", "intraday": "active"}, list.states())
	require.Empty(t, list.UnattachedStateDirs)
	code, body := get(t, base+"/dags?namespace=stray")
	require.Equal(t, http.StatusNotFound, code, body)
	require.Equal(t, []string{"day-ahead/auction", "default/cleanup", "intraday/forecast"},
		searchHits(t, base+"/search/dags?q=DAGU_NAMESPACE"))
}

// namespaceNames returns the names that dagu namespace list prints.
func (in namespacesInstall) namespaceNames(t *testing.T) []string {
	t.Helper()
	result := in.run(t, "namespace", "list")
	result.ExpectExitCode(0)
	lines := strings.Split(strings.TrimSpace(result.Stdout()), "\n")
	names := make([]string, 0, len(lines))
	for _, line := range lines[1:] {
		names = append(names, strings.Fields(line)[0])
	}
	return names
}

// TestCLITestSelectsNamespace proves Spec 102 criterion 47: dagu test with no
// argument inside a namespace's DAG directory runs that namespace's test files
// and no other namespace's.
func TestCLITestSelectsNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	testFile := "cases:\n  - name: records\n    mocks:\n      record: {}\n    expect:\n      status: succeeded\n"
	for _, rel := range []string{"dags/cleanup.test.yaml", "namespaces/intraday/forecast.test.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(in.home, filepath.FromSlash(rel)), []byte(testFile), 0o600))
	}

	result := in.dagu.InDir(filepath.Join(in.home, "namespaces", "intraday")).RunWithEnv(in.env, "test")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "forecast.test.yaml")
	require.NotContains(t, result.Stdout(), "cleanup.test.yaml")
}

// inPlaceTestReport is the JSON report of dagu test (Spec 101).
type inPlaceTestReport struct {
	Cases []struct {
		File   string `json:"file"`
		Result string `json:"result"`
	} `json:"cases"`
	UntestedDAGs []string `json:"untested_dags"`
}

// TestCLIFilesInPlace proves Spec 102 "CLI" for the files that run in place
// as namespace billing's, which v2 workspace billing became: a command finds
// such a file by its DAG name in billing, and dagu test with no argument
// selects it and the test files beside it that test it, by name or by their
// dag key, in billing alone. A test file, given by path or by its DAG's
// name, runs in billing, with billing's base config.
func TestCLIFilesInPlace(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	// Migration records each path absolute, with its symbolic links
	// resolved, so the home is spelled that way.
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	out := t.TempDir()
	env := []string{"DAGU_HOME=" + home}
	write := func(rel, content string) string {
		path := filepath.Join(home, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	write("base.yaml", "env:\n  - MARK: default\n")
	write("dags/workspaces/billing/base.yaml", "env:\n  - MARK: billing\n")
	invoices := write("dags/invoices.yaml", fmt.Sprintf(
		"steps:\n  - id: record\n    run: printf '%%s' \"$DAGU_NAMESPACE\" > '%s'\n", filepath.ToSlash(filepath.Join(out, "invoices"))))
	payments := write("dags/payments.yaml", "steps:\n  - id: settle\n    run: \"true\"\n")
	refunds := write("dags/refunds.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	billingCase := func(step string) string {
		return "cases:\n  - name: billing settings\n    mocks:\n      " + step + ": {}\n" +
			"    expect:\n      steps:\n        " + step + ":\n          called_with:\n            env:\n              MARK: billing\n"
	}
	write("dags/invoices.test.yaml", billingCase("record"))
	write("dags/checks.test.yaml", "dag: payments.yaml\n"+billingCase("settle"))

	// The registry is written as migration writes it.
	registry, err := json.Marshal(map[string]any{
		"schema_version": 1,
		"namespaces": []map[string]any{{
			"id": "0f6c2a71-3b9e-4c55-8d0e-6a1f2b3c4d5e", "name": "billing", "display_name": "billing",
			"created_at": "2026-01-01T00:00:00Z", "migrated_from": "billing",
			"slot_seed": filepath.Join(home, "data"), "in_place_files": []string{invoices, payments, refunds},
		}},
	})
	require.NoError(t, err)
	write("data/namespaces.json", string(registry))

	dagu.RunWithEnv(env, "start", "--namespace", "billing", "invoices").ExpectExitCode(0)
	data, err := os.ReadFile(filepath.Join(out, "invoices"))
	require.NoError(t, err)
	require.Equal(t, "billing", string(data))

	inHome := dagu.InDir(home)
	report := func(args ...string) inPlaceTestReport {
		t.Helper()
		result := inHome.RunWithEnv(env, append([]string{"test", "--format=json"}, args...)...)
		result.ExpectExitCode(0)
		var got inPlaceTestReport
		require.NoError(t, json.Unmarshal([]byte(result.Stdout()), &got), result.Stdout())
		return got
	}
	got := report("--namespace", "billing")
	require.Len(t, got.Cases, 2)
	require.Equal(t, "dags/checks.test.yaml", got.Cases[0].File)
	require.Equal(t, "dags/invoices.test.yaml", got.Cases[1].File)
	require.Equal(t, []string{"dags/refunds.yaml"}, got.UntestedDAGs)

	got = report()
	require.Empty(t, got.Cases, "the default namespace selects no test of billing's")
	require.Empty(t, got.UntestedDAGs)

	for _, arg := range [][]string{{"dags/invoices.test.yaml"}, {"--namespace", "billing", "invoices"}} {
		got = report(arg...)
		require.Len(t, got.Cases, 1, arg)
		require.Equal(t, "pass", got.Cases[0].Result, arg)
	}

	// A test file of billing's whose DAG file is gone is reported, not left out.
	write("namespaces/billing/ledger.test.yaml", "dag: ../../dags/ledger.yaml\n"+billingCase("record"))
	result := inHome.RunWithEnv(env, "test", "--format=json", "--namespace", "billing")
	result.ExpectExitCode(2)
	require.Contains(t, result.Stdout(), "namespaces/billing/ledger.test.yaml")
}

// TestCLIFileOutsideDAGs proves Spec 102 "CLI" for a DAG file that belongs to
// no namespace: it runs in the addressed namespace, and each command given the
// file that dagu start ran finds that run under the DAG's name.
func TestCLIFileOutsideDAGs(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	env := []string{"DAGU_HOME=" + t.TempDir()}
	require.NoError(t, os.WriteFile(filepath.Join(work, "hello.yaml"), []byte("name: greeting\nsteps:\n  - id: greet\n    run: echo hello\n"), 0o600))
	dagu := harness.NewRunner(t).InDir(work)

	const runID = "hello-run"
	dagu.RunWithEnv(env, "start", "--run-id="+runID, "hello.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "hello.yaml", "Succeeded")
	dagu.RunWithEnv(env, "retry", "--run-id="+runID, "hello.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "./hello.yaml", "Succeeded")
	// restart refuses a run that ended, and its refusal names the run it found.
	restart := dagu.RunWithEnv(env, "restart", "hello.yaml")
	restart.ExpectNonZeroExitCode()
	require.Contains(t, restart.Stderr(), "DAG greeting is not running")
}

// TestCLIFilesOutsideNamespaces proves Spec 102 for DAG files that belong to
// no namespace, which run as in v2: a dag.run child beside its caller
// resolves in the caller's directory, dagu validate of such a directory
// checks the children its DAGs call, and dagu test runs a test file of the
// DAGs directory whose DAG lies outside every namespace.
func TestCLIFilesOutsideNamespaces(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	env := []string{"DAGU_HOME=" + t.TempDir()}
	write := func(rel, content string) {
		path := filepath.Join(work, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	write("calls/parent.yaml", "steps:\n  - id: call\n    action: dag.run\n    with:\n      dag: child\n")
	write("calls/child.yaml", "steps:\n  - id: work\n    run: echo child\n")
	write("checks/release.yaml", "steps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n")
	write("checks/etl/daily.yaml", "steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n")
	write("suite/child.test.yaml", "dag: ../calls/child.yaml\ndefault_mock: {}\ncases:\n  - name: runs\n    expect:\n      status: succeeded\n")
	dagu := harness.NewRunner(t).InDir(work)

	dagu.RunWithEnv(env, "start", "calls/parent.yaml").ExpectExitCode(0)

	validate := dagu.RunWithEnv(env, "validate", "checks")
	validate.ExpectExitCode(1)
	require.Contains(t, validate.Stderr(), filepath.FromSlash("checks/etl/daily.yaml")+": field 'depends'")

	test := dagu.RunWithEnv(append(env, "DAGU_DAGS_DIR="+filepath.Join(work, "suite")), "test")
	test.ExpectExitCode(0)
	require.Contains(t, test.Stdout(), "PASS   suite/child.test.yaml: runs")
}
