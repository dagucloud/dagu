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
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// libraryInstall is a Dagu home with a library and a registered namespace
// weather besides the default namespace.
type libraryInstall struct {
	dagu    *harness.Runner
	home    string
	library string
	env     []string
}

func newLibraryInstall(t *testing.T) *libraryInstall {
	t.Helper()
	home := filepath.Join(t.TempDir(), "dagu")
	in := &libraryInstall{
		dagu:    harness.NewRunner(t),
		home:    home,
		library: filepath.Join(home, "library"),
	}
	in.env = []string{"DAGU_HOME=" + home, "DAGU_ALT_DAGS_DIR=" + in.library}
	// The registry is written as a release with projects wrote it; the first
	// command with namespaces on renames it.
	in.write(t, "data/projects.json", `{"schema_version":1,"projects":[`+
		`{"id":"5b0c43a2-5f0e-4f55-9d0a-4a8f3c1c2e11","name":"weather","display_name":"weather",`+
		`"created_at":"2026-01-01T00:00:00Z","slot_seed":"5b0c43a2-5f0e-4f55-9d0a-4a8f3c1c2e11"}]}`)
	return in
}

// write writes a file at rel below the Dagu home and returns its path.
func (in *libraryInstall) write(t *testing.T, rel, content string) string {
	t.Helper()
	path := filepath.Join(in.home, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// run runs dagu with the install's environment and extraEnv.
func (in *libraryInstall) run(extraEnv []string, args ...string) *harness.Result {
	return in.dagu.RunWithEnv(append(slices.Clone(in.env), extraEnv...), args...)
}

// requireOutput fails the test unless the command printed want.
func requireOutput(t *testing.T, result *harness.Result, want string) {
	t.Helper()
	require.Contains(t, result.Stdout()+result.Stderr(), want)
}

// callerOf returns a DAG whose one step runs target with dag.run.
func callerOf(target string) string {
	return fmt.Sprintf("steps:\n  - id: call\n    action: dag.run\n    with:\n      dag: %q\n", target)
}

// TestLibraryDAGRunsInCaller proves Spec 102 "Resolution" and "Base Config":
// dag.run finds a library DAG the caller's namespace lacks, and the child runs
// with the caller's namespace's base config.
func TestLibraryDAGRunsInCaller(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := filepath.Join(t.TempDir(), "child.txt")
	in.write(t, "base.yaml", "env:\n  - NAMESPACE_MARK: default-base\n")
	in.write(t, "library/ABC.yaml", fmt.Sprintf(
		"steps:\n  - id: mark\n    run: echo \"$NAMESPACE_MARK\" > %q\n", filepath.ToSlash(out)))
	caller := in.write(t, "dags/caller.yaml", callerOf("ABC"))

	in.run(nil, "start", caller).ExpectExitCode(0)
	content, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Equal(t, "default-base\n", string(content))
}

// TestDAGRunOutsideNamespace proves Spec 102 "Resolution" and "Loading": a
// target in neither the caller's namespace nor the library fails the step
// with a load error that names the caller's namespace and the library, and
// a path into another namespace names both namespaces.
func TestDAGRunOutsideNamespace(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	forecast := in.write(t, "namespaces/weather/forecast.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	byName := in.write(t, "dags/by-name.yaml", callerOf("forecast"))
	byPath := in.write(t, "dags/by-path.yaml", callerOf(filepath.ToSlash(forecast)))

	result := in.run(nil, "start", byName)
	result.ExpectNonZeroExitCode()
	requireOutput(t, result, `DAG forecast is in neither namespace "default" nor the library`)

	result = in.run(nil, "start", byPath)
	result.ExpectNonZeroExitCode()
	requireOutput(t, result, `belongs to namespace "weather"; namespace "default" runs only its own DAGs and library DAGs`)
}

// TestDAGRunSymlinkOutOfNamespace proves Spec 102 "Discovery": dag.run does
// not follow a file symlink out of the namespace's DAG directory, though
// dag_discovery.symlinks is on.
func TestDAGRunSymlinkOutOfNamespace(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	target := filepath.Join(t.TempDir(), "outside.yaml")
	require.NoError(t, os.WriteFile(target, []byte("steps:\n  - id: noop\n    run: \"true\"\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(in.home, "dags"), 0o750))
	if err := os.Symlink(target, filepath.Join(in.home, "dags", "linked.yaml")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	caller := in.write(t, "dags/caller.yaml", callerOf("linked"))
	symlinksOn := []string{"DAGU_DAG_DISCOVERY_SYMLINKS=true"}

	result := in.run(symlinksOn, "start", caller)
	result.ExpectNonZeroExitCode()
	requireOutput(t, result, "a namespace never follows a symbolic link out of its DAG directory")
}

// TestShadowedLibraryDAGStartRefused proves Spec 102 "Runs of Library DAGs":
// an explicit start of a library DAG is refused in a namespace that has a DAG
// of the same name, and starts in one that has none.
func TestShadowedLibraryDAGStartRefused(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	shared := in.write(t, "library/ABC.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	cleanup := in.write(t, "library/cleanup.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "dags/ABC.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")

	result := in.run(nil, "start", shared)
	result.ExpectNonZeroExitCode()
	requireOutput(t, result, `cannot start in namespace "default", which has a DAG named ABC`)
	in.run(nil, "start", cleanup).ExpectExitCode(0)
}

// TestLibraryScheduleWarning proves Spec 102 "Library Definitions":
// validation warns about the schedule of a library DAG.
func TestLibraryScheduleWarning(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	nightly := in.write(t, "library/nightly.yaml", "schedule: \"0 1 * * *\"\nsteps:\n  - id: noop\n    run: \"true\"\n")
	const warning = "Library DAGs are not scheduled"

	result := in.run(nil, "validate", nightly)
	result.ExpectExitCode(0)
	requireOutput(t, result, warning)
}

// TestLibraryNotListedOrScheduled proves Spec 102 "Library Definitions": a
// library DAG scheduled every minute is listed among the library's DAGs and
// among no namespace's, and the scheduler does not run it in the minute that
// it runs a namespace DAG of the same schedule.
func TestLibraryNotListedOrScheduled(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := t.TempDir()
	everyMinute := func(marker string) string {
		return fmt.Sprintf("schedule: \"* * * * *\"\nsteps:\n  - id: mark\n    run: printf ran > '%s'\n",
			filepath.ToSlash(filepath.Join(out, marker)))
	}
	in.write(t, "dags/tick.yaml", everyMinute("tick"))
	in.write(t, "library/nightly.yaml", everyMinute("nightly"))
	in.write(t, "namespaces/weather/forecast.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")

	in.serve(t, nil, func(base string) {
		require.Eventually(t, func() bool {
			code, _ := get(t, base+"/dags?namespace=weather")
			return code == http.StatusOK
		}, harness.WaitTimeout(t), 50*time.Millisecond)
		require.Equal(t, []string{"nightly"}, listedDAGs(t, base+"/dags?library=true"))
		require.Equal(t, []string{"tick"}, listedDAGs(t, base+"/dags"))
		require.Equal(t, []string{"forecast"}, listedDAGs(t, base+"/dags?namespace=weather"))
	})

	// The scheduler starts scheduled runs on the minute.
	startScheduler(t, in.dagu, in.env)
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(out, "tick"))
		return err == nil
	}, 70*time.Second, 200*time.Millisecond, "the namespace DAG did not run on its schedule")
	require.Never(t, func() bool {
		_, err := os.Stat(filepath.Join(out, "nightly"))
		return err == nil
	}, 3*time.Second, 200*time.Millisecond, "the library DAG ran on its schedule")
}

// stateDAG returns a DAG that writes the results of a state.get of key in
// each of scopes to out, as a JSON object keyed by scope.
func stateDAG(out, key string, scopes ...string) string {
	var b strings.Builder
	b.WriteString("steps:\n")
	var ids, fields []string
	for _, scope := range scopes {
		output := "GOT_" + strings.ToUpper(scope)
		fmt.Fprintf(&b, "  - id: get_%s\n    action: state.get\n    with:\n      scope: %s\n      key: %s\n    output: %s\n",
			scope, scope, key, output)
		ids = append(ids, "get_"+scope)
		fields = append(fields, fmt.Sprintf(`"%s": ${%s}`, scope, output))
	}
	fmt.Fprintf(&b, "  - id: save\n    depends: [%s]\n    action: file.write\n    with:\n      path: %q\n      content: '{%s}'\n",
		strings.Join(ids, ", "), filepath.ToSlash(out), strings.Join(fields, ", "))
	return b.String()
}

// setStateDAG returns a DAG that sets key to value in each of scopes and
// keeps an artifact.
func setStateDAG(key, value string, scopes ...string) string {
	var b strings.Builder
	b.WriteString("artifacts:\n  enabled: true\nsteps:\n")
	for _, scope := range scopes {
		fmt.Fprintf(&b, "  - id: set_%s\n    action: state.set\n    with:\n      scope: %s\n      key: %s\n      value: %s\n",
			scope, scope, key, value)
	}
	b.WriteString("  - id: keep\n    action: artifact.write\n    with:\n      path: kept.txt\n      content: kept\n")
	return b.String()
}

// stateFound reads what stateDAG wrote to out and returns the value found
// in each scope that has the key.
func stateFound(t *testing.T, out string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	var results map[string]struct {
		Found bool   `json:"found"`
		Value string `json:"value"`
	}
	require.NoError(t, json.Unmarshal(data, &results), string(data))
	found := map[string]string{}
	for scope, result := range results {
		if result.Found {
			found[scope] = result.Value
		}
	}
	return found
}

// requireFileUnder fails unless a file named name lies below dir.
func requireFileUnder(t *testing.T, dir, name string) {
	t.Helper()
	var found bool
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == name {
			found = true
		}
		return nil
	})
	require.True(t, found, "no %s under %s", name, dir)
}

// TestLibraryRunsApart proves Spec 102 "Runs of Library DAGs" for an
// explicit start: the run of the library DAG etl in weather, its log, its
// artifacts, and its DAG state with scope dag and root_dag stay in the
// library directories of weather. A namespace DAG etl added later starts with
// no runs and no such state, shares global state, and the library run stays
// reachable by its file.
func TestLibraryRunsApart(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := filepath.Join(t.TempDir(), "state.json")
	library := in.write(t, "library/etl.yaml", setStateDAG("owner", "library", "dag", "root_dag", "global"))
	in.run(nil, "start", "--namespace", "weather", "--run-id", "lib-1", library).ExpectExitCode(0)

	in.write(t, "namespaces/weather/etl.yaml", stateDAG(out, "owner", "dag", "root_dag", "global"))
	in.run(nil, "start", "--namespace", "weather", "--run-id", "own-1", "etl").ExpectExitCode(0)
	require.Equal(t, map[string]string{"global": "library"}, stateFound(t, out))

	in.run(nil, "status", "--namespace", "weather", "--run-id", "lib-1", library).ExpectExitCode(0)
	in.run(nil, "status", "--namespace", "weather", "--run-id", "lib-1", "etl").ExpectNonZeroExitCode()
	in.run(nil, "status", "--namespace", "weather", "--run-id", "own-1", library).ExpectNonZeroExitCode()
	in.run(nil, "retry", "--namespace", "weather", "--run-id", "lib-1", library).ExpectExitCode(0)

	weather := filepath.Join(in.home, "data", "namespaces", "weather")
	requireFileUnder(t, filepath.Join(weather, "library", "runs"), "status.jsonl")
	require.DirExists(t, filepath.Join(weather, "library", "logs", "etl"))
	requireFileUnder(t, filepath.Join(weather, "library", "artifacts"), "kept.txt")
	require.NoDirExists(t, filepath.Join(weather, "artifacts"))
}

// TestLibraryChildStateApart proves Spec 102 "Runs of Library DAGs" for a
// dag.run child: the library DAG ABC that a namespace DAG calls keeps its DAG
// state with scope dag in the library directories, and shares root_dag and
// global state with its caller.
func TestLibraryChildStateApart(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	callerOut := filepath.Join(t.TempDir(), "caller.json")
	ownOut := filepath.Join(t.TempDir(), "own.json")
	in.write(t, "library/ABC.yaml", setStateDAG("owner", "child", "dag", "root_dag", "global"))
	reads := strings.TrimPrefix(stateDAG(callerOut, "owner", "root_dag", "global"), "steps:\n")
	reads = strings.ReplaceAll(reads, "    action: state.get\n", "    depends: call\n    action: state.get\n")
	in.write(t, "namespaces/weather/caller.yaml", callerOf("ABC")+reads)
	in.run(nil, "start", "--namespace", "weather", "caller").ExpectExitCode(0)
	require.Equal(t, map[string]string{"root_dag": "child", "global": "child"}, stateFound(t, callerOut))

	in.write(t, "namespaces/weather/ABC.yaml", stateDAG(ownOut, "owner", "dag", "global"))
	in.run(nil, "start", "--namespace", "weather", "ABC").ExpectExitCode(0)
	require.Equal(t, map[string]string{"global": "child"}, stateFound(t, ownOut))
}

// TestLibraryRunsInDefaultNamespaceLibrary proves that the default namespace
// keeps a library DAG's runs and DAG state in its library directory, apart
// from its own DAG of the same name.
func TestLibraryRunsInDefaultNamespaceLibrary(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := filepath.Join(t.TempDir(), "state.json")
	library := in.write(t, "library/etl.yaml", setStateDAG("owner", "library", "dag"))
	in.run(nil, "start", library).ExpectExitCode(0)
	in.write(t, "dags/etl.yaml", stateDAG(out, "owner", "dag"))
	in.run(nil, "start", "etl").ExpectExitCode(0)

	require.Empty(t, stateFound(t, out))
	requireFileUnder(t, filepath.Join(in.home, "data", "namespaces", "default", "library", "runs"), "status.jsonl")
}

// TestLibraryQueueRefused proves that a library DAG's run is not queued, by
// `dagu enqueue` or by dag.enqueue, since no scheduler reads a namespace's
// library queues.
func TestLibraryQueueRefused(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	library := in.write(t, "library/etl.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	caller := in.write(t, "dags/caller.yaml", "steps:\n  - id: queue\n    action: dag.enqueue\n    with:\n      dag: etl\n")
	const refusal = "library DAGs cannot be queued; no scheduler reads a namespace's library queues; run it with dagu start instead"

	result := in.run(nil, "enqueue", library)
	result.ExpectNonZeroExitCode()
	requireOutput(t, result, refusal)
	in.run(nil, "start", caller).ExpectNonZeroExitCode()
}

// TestLibraryEnqueueOfNamespaceDAG proves that a namespace DAG that a library
// run queues with dag.enqueue is the namespace's: its queued run points its
// log into the namespace's logs, not the library's.
func TestLibraryEnqueueOfNamespaceDAG(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	library := in.write(t, "library/etl.yaml", "steps:\n  - id: queue\n    action: dag.enqueue\n    with:\n      dag: forecast\n")
	in.write(t, "dags/forecast.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.run(nil, "start", library).ExpectExitCode(0)

	result := in.run(nil, "status", "forecast")
	result.ExpectExitCode(0)
	require.NotContains(t, filepath.ToSlash(result.Stdout()), "/library/logs/")
	require.NoDirExists(t, filepath.Join(in.home, "data", "namespaces", "default", "library", "logs", "forecast"))
}

// TestLibraryLocalDAGState proves Spec 102 "Runs of Library DAGs" for a DAG
// defined in a library DAG's file: it is a library DAG too, so its DAG
// state with scope dag stays in the library directories.
func TestLibraryLocalDAGState(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := filepath.Join(t.TempDir(), "state.json")
	library := in.write(t, "library/etl.yaml", callerOf("sub")+"---\nname: sub\n"+setStateDAG("owner", "library-local", "dag"))
	in.run(nil, "start", library).ExpectExitCode(0)

	in.write(t, "dags/sub.yaml", stateDAG(out, "owner", "dag"))
	in.run(nil, "start", "sub").ExpectExitCode(0)
	require.Empty(t, stateFound(t, out))
}
