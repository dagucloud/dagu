// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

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

// projectsInstall is the install of Spec 102 "Examples": the default
// project, intraday, and day-ahead, with a library. Each DAG writes the
// DAGU_PROJECT its step gets to a file named after the DAG.
type projectsInstall struct {
	dagu *harness.Runner
	home string
	out  string
	env  []string
}

func newProjectsInstall(t *testing.T) projectsInstall {
	t.Helper()
	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	in := projectsInstall{
		dagu: dagu,
		home: home,
		out:  t.TempDir(),
		env: []string{
			"DAGU_HOME=" + home,
			"DAGU_ALT_DAGS_DIR=" + filepath.Join(home, "library"),
		},
	}
	for _, name := range []string{"intraday", "day-ahead"} {
		in.run(t, "project", "create", name).ExpectExitCode(0)
	}
	in.writeDAG(t, "dags/cleanup.yaml")
	in.writeDAG(t, "projects/intraday/forecast.yaml")
	in.writeDAG(t, "projects/day-ahead/auction.yaml")
	return in
}

func (in projectsInstall) writeDAG(t *testing.T, rel string) {
	t.Helper()
	name := strings.TrimSuffix(filepath.Base(rel), ".yaml")
	out := filepath.ToSlash(filepath.Join(in.out, name))
	path := filepath.Join(in.home, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil,
		"steps:\n  - id: record\n    run: printf '%%s' \"$DAGU_PROJECT\" > '%s'\n", out), 0o600))
}

func (in projectsInstall) run(t *testing.T, args ...string) *harness.Result {
	t.Helper()
	return in.dagu.RunWithEnv(in.env, args...)
}

// projectOf returns the DAGU_PROJECT that the last run of the DAG name got,
// or "" when it did not run.
func (in projectsInstall) projectOf(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(in.out, name))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(in.out, name)))
	return string(data)
}

// TestCLIChoosesProject proves Spec 102 "Choosing a Project in the CLI" and
// "Steps": a command addresses --project, else DAGU_PROJECT, else the
// project of the current directory, else the default project, and each
// step of the run gets DAGU_PROJECT set to its run's project.
func TestCLIChoosesProject(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	projects := filepath.Join(in.home, "projects")

	tests := []struct {
		dir     string
		env     []string
		args    []string
		dag     string
		project string
	}{
		{dir: filepath.Join(projects, "intraday"), args: []string{"start", "forecast"}, dag: "forecast", project: "intraday"},
		{dir: filepath.Join(projects, "intraday"), args: []string{"start", "--project", "day-ahead", "auction"}, dag: "auction", project: "day-ahead"},
		{env: []string{"DAGU_PROJECT=Intraday"}, args: []string{"start", "forecast"}, dag: "forecast", project: "intraday"},
		{args: []string{"start", "cleanup"}, dag: "cleanup", project: "default"},
		{dir: projects, args: []string{"start", "cleanup"}, dag: "cleanup", project: "default"},
	}
	for _, tt := range tests {
		dagu := in.dagu
		if tt.dir != "" {
			dagu = dagu.InDir(tt.dir)
		}
		dagu.RunWithEnv(append(slices.Clone(in.env), tt.env...), tt.args...).ExpectExitCode(0)
		require.Equal(t, tt.project, in.projectOf(t, tt.dag), "%v in %s", tt.args, tt.dir)
	}

	forecast := filepath.Join(projects, "intraday", "forecast.yaml")
	result := in.run(t, "start", "--project", "day-ahead", forecast)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("belongs to project intraday")
	require.Empty(t, in.projectOf(t, "forecast"))

	result = in.run(t, "start", "--project", "nowhere", "cleanup")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`project "nowhere" does not exist`)
	require.Empty(t, in.projectOf(t, "cleanup"), "starts no run")
}

// TestCLIProjectCommands proves Spec 102 "CLI": dagu project create and
// dagu project list, and that create refuses a name that is taken.
func TestCLIProjectCommands(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)

	result := in.run(t, "project", "list")
	result.ExpectExitCode(0)
	lines := strings.Split(strings.TrimSpace(result.Stdout()), "\n")
	require.Len(t, lines, 4, result.Stdout())
	for i, name := range []string{"default", "day-ahead", "intraday"} {
		require.Equal(t, name, strings.Fields(lines[i+1])[0])
	}

	result = in.run(t, "project", "create", "Intraday")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("already exists")
}

// TestCLICreateRefusesBadNames proves Spec 102 "Names": dagu project create
// refuses each name that breaks the name rules and stores nothing, and
// takes a name of 64 characters.
func TestCLICreateRefusesBadNames(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)

	for _, name := range []string{
		"Bad Name", "-ops", "_internal", "my.project", "天気予報", "Default", "COM1", "lpt9", strings.Repeat("a", 65),
	} {
		// "--" passes a name that starts with "-" as the argument.
		result := in.run(t, "project", "create", "--", name)
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains("invalid project name")
		require.NoDirExists(t, filepath.Join(in.home, "projects", name))
	}
	require.Equal(t, []string{"default", "day-ahead", "intraday"}, in.projectNames(t))

	in.run(t, "project", "create", strings.Repeat("a", 64)).ExpectExitCode(0)
}

// TestStrayDirectoryNotProject proves Spec 102 "Registry": a directory
// under paths.projects_dir that no registered project uses is not a
// project, though it holds a DAG, a base.yaml, and a dagu.json. Neither
// dagu project list nor /projects lists it, neither a command nor the API
// addresses it, and no search finds its DAG.
func TestStrayDirectoryNotProject(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	in.writeDAG(t, "projects/stray/nowcast.yaml")
	stray := filepath.Join(in.home, "projects", "stray")
	require.NoError(t, os.WriteFile(filepath.Join(stray, "base.yaml"), []byte("env:\n  - REGION: eu\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(stray, "dagu.json"), []byte(`{"name":"stray"}`), 0o600))

	require.Equal(t, []string{"default", "day-ahead", "intraday"}, in.projectNames(t))
	result := in.run(t, "start", "--project", "stray", "nowcast")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`project "stray" does not exist`)
	require.Empty(t, in.projectOf(t, "nowcast"))

	server, base := startProjectsServer(t, in)
	defer server.Stop()
	list := listedProjects(t, base, "")
	require.Equal(t, map[string]string{"default": "active", "day-ahead": "active", "intraday": "active"}, list.states())
	require.Empty(t, list.UnattachedStateDirs)
	code, body := get(t, base+"/dags?project=stray")
	require.Equal(t, http.StatusNotFound, code, body)
	require.Equal(t, []string{"day-ahead/auction", "default/cleanup", "intraday/forecast"},
		searchHits(t, base+"/search/dags?q=DAGU_PROJECT"))
}

// projectNames returns the names that dagu project list prints.
func (in projectsInstall) projectNames(t *testing.T) []string {
	t.Helper()
	result := in.run(t, "project", "list")
	result.ExpectExitCode(0)
	lines := strings.Split(strings.TrimSpace(result.Stdout()), "\n")
	names := make([]string, 0, len(lines))
	for _, line := range lines[1:] {
		names = append(names, strings.Fields(line)[0])
	}
	return names
}

// TestCLITestSelectsProject proves Spec 102 criterion 47: dagu test with no
// argument inside a project's DAG directory runs that project's test files
// and no other project's.
func TestCLITestSelectsProject(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	testFile := "cases:\n  - name: records\n    mocks:\n      record: {}\n    expect:\n      status: succeeded\n"
	for _, rel := range []string{"dags/cleanup.test.yaml", "projects/intraday/forecast.test.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(in.home, filepath.FromSlash(rel)), []byte(testFile), 0o600))
	}

	result := in.dagu.InDir(filepath.Join(in.home, "projects", "intraday")).RunWithEnv(in.env, "test")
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
// as project billing's, which v2 workspace billing became: a command finds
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
		"steps:\n  - id: record\n    run: printf '%%s' \"$DAGU_PROJECT\" > '%s'\n", filepath.ToSlash(filepath.Join(out, "invoices"))))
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
		"projects": []map[string]any{{
			"id": "0f6c2a71-3b9e-4c55-8d0e-6a1f2b3c4d5e", "name": "billing", "display_name": "billing",
			"created_at": "2026-01-01T00:00:00Z", "migrated_from": "billing",
			"slot_seed": filepath.Join(home, "data"), "in_place_files": []string{invoices, payments, refunds},
		}},
	})
	require.NoError(t, err)
	write("data/projects.json", string(registry))

	dagu.RunWithEnv(env, "start", "--project", "billing", "invoices").ExpectExitCode(0)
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
	got := report("--project", "billing")
	require.Len(t, got.Cases, 2)
	require.Equal(t, "dags/checks.test.yaml", got.Cases[0].File)
	require.Equal(t, "dags/invoices.test.yaml", got.Cases[1].File)
	require.Equal(t, []string{"dags/refunds.yaml"}, got.UntestedDAGs)

	got = report()
	require.Empty(t, got.Cases, "the default project selects no test of billing's")
	require.Empty(t, got.UntestedDAGs)

	for _, arg := range [][]string{{"dags/invoices.test.yaml"}, {"--project", "billing", "invoices"}} {
		got = report(arg...)
		require.Len(t, got.Cases, 1, arg)
		require.Equal(t, "pass", got.Cases[0].Result, arg)
	}

	// A test file of billing's whose DAG file is gone is reported, not left out.
	write("projects/billing/ledger.test.yaml", "dag: ../../dags/ledger.yaml\n"+billingCase("record"))
	result := inHome.RunWithEnv(env, "test", "--format=json", "--project", "billing")
	result.ExpectExitCode(2)
	require.Contains(t, result.Stdout(), "projects/billing/ledger.test.yaml")
}

// TestCLIFileOutsideDAGs proves Spec 102 "CLI" for a DAG file that belongs to
// no project: it runs in the addressed project, and each command given the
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

// TestCLIFilesOutsideProjects proves Spec 102 for DAG files that belong to
// no project, which run as in v2: a dag.run child beside its caller resolves
// in the caller's directory, dagu validate of such a directory checks the
// children its DAGs call, and dagu test runs a test file of the DAGs
// directory whose DAG lies outside every project.
func TestCLIFilesOutsideProjects(t *testing.T) {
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
