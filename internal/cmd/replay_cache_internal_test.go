// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/browserhost/writegate"
	"github.com/dagucloud/dagu/v3/internal/cmn/replaycache"
	"github.com/dagucloud/dagu/v3/internal/cmn/workbook"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/service/worker"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A cache command clears the recordings of the DAG in the namespace it
// addresses, or of the namespace's library DAG when given its file, and
// keeps those of the DAGs of the same name elsewhere (Spec 102).
func TestReplayCacheClearInNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	h.file(t, "namespaces/weather/forecast.yaml")
	h.file(t, "namespaces/intraday/forecast.yaml")
	library := h.file(t, "library/forecast.yaml")
	ctx, err := NewContext(h.command(t, "test", ""), nil)
	require.NoError(t, err)

	type scope struct {
		namespace string
		library   bool
	}
	// Each command clears the scope at its position and those before it.
	commands := []struct {
		args  []string
		clear scope
	}{
		{[]string{"--namespace", "weather", "forecast"}, scope{"weather", false}},
		{[]string{"--namespace", "weather", library}, scope{"weather", true}},
		{[]string{"--namespace", "intraday", "forecast"}, scope{"intraday", false}},
		{[]string{"forecast"}, scope{"", false}},
	}
	for _, kind := range []struct {
		command func() *cobra.Command
		dir     string
	}{
		{Browser, browserhost.DataDirName},
		{Computer, computerhost.DataDirName},
		{Xlsx, workbook.DataDirName},
	} {
		store := func(s scope) *replaycache.Store {
			dir, err := ctx.Config.RecordingsDir(s.namespace, s.library)
			require.NoError(t, err)
			return replaycache.New(filepath.Join(dir, kind.dir))
		}
		for _, command := range commands {
			path := store(command.clear).Path("forecast", "login")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
		}
		for i, command := range commands {
			args := append([]string{kind.dir, "cache", "clear"}, command.args...)
			_, _, err := h.runDagu(t, []*cobra.Command{kind.command()}, args...)
			require.NoError(t, err, args)
			for j, other := range commands {
				steps, err := store(other.clear).Steps("forecast")
				require.NoError(t, err)
				assert.Equal(t, j > i, len(steps) == 1, "after %v, %+v", args, other.clear)
			}
		}
	}
}

// recordingsDirExecutor keeps the recordings directory that the run of each
// DAG gives its steps.
type recordingsDirExecutor struct{ seen *sync.Map }

func (recordingsDirExecutor) SetStdout(io.Writer) {}

func (recordingsDirExecutor) SetStderr(io.Writer) {}

func (recordingsDirExecutor) Kill(os.Signal) error { return nil }

func (e recordingsDirExecutor) Run(ctx context.Context) error {
	env := runtime.GetEnv(ctx)
	e.seen.Store(env.DAG.Name, env.RecordingsDir)
	return nil
}

// A run's steps get the recordings of their own DAG: its namespace's for a
// DAG of the namespace, and its library's for a library DAG, also as a child
// that dag.run starts, as a DAG defined in a library file, and when such a
// child is retried (Spec 102).
func TestRunRecordingsDir(t *testing.T) {
	t.Parallel()
	action := "test-recordings-dir-" + t.Name()
	var seen sync.Map
	runtimeexec.RegisterExecutor(action, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return recordingsDirExecutor{seen: &seen}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(action) })

	h := newNamespacesHome(t)
	step := "steps:\n  - name: capture\n    action: " + action + "\n"
	h.write(t, "caller.yaml", step)
	h.write(t, "namespaces/weather/caller.yaml", step+"  - action: dag.run\n    with:\n      dag: shared\n")
	library := h.write(t, "library/shared.yaml", step+"  - action: dag.run\n    with:\n      dag: inner\n---\nname: inner\n"+step)
	ctx, err := NewContext(h.command(t, "status", "weather"), nil)
	require.NoError(t, err)
	recordings := func(name string, library bool) string {
		dir, err := ctx.Config.RecordingsDir(name, library)
		require.NoError(t, err)
		return dir
	}
	run := func(args ...string) map[string]string {
		t.Helper()
		seen.Clear()
		_, stderr, err := h.runDagu(t, []*cobra.Command{Start(), Retry()}, args...)
		require.NoError(t, err, stderr)
		got := map[string]string{}
		seen.Range(func(name, dir any) bool {
			got[name.(string)] = dir.(string)
			return true
		})
		return got
	}

	assert.Equal(t, map[string]string{"caller": ctx.Config.Paths.DataDir},
		run("start", "caller"))
	inLibrary := recordings("weather", true)
	assert.Equal(t, map[string]string{"caller": recordings("weather", false), "shared": inLibrary, "inner": inLibrary},
		run("start", "--namespace", "weather", "--run-id=root-1", "caller"))
	assert.Equal(t, map[string]string{"shared": inLibrary, "inner": inLibrary},
		run("start", "--namespace", "weather", library))

	// A retry of a child alone runs it in a process of its own.
	root := ir.NewDAGRunRef("caller", "root-1")
	childRun := func(attempt dagrun.Attempt, err error) string {
		t.Helper()
		require.NoError(t, err)
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Len(t, status.Nodes[1].SubRuns, 1)
		return status.Nodes[1].SubRuns[0].DAGRunID
	}
	shared := childRun(ctx.Persistence.DAGRunRepository.FindAttempt(ctx, root))
	inner := childRun(ctx.Persistence.DAGRunRepository.FindSubAttempt(ctx, root, shared))
	for name, id := range map[string]string{"shared": shared, "inner": inner} {
		assert.Equal(t, map[string]string{name: inLibrary},
			run("retry", "--namespace", "weather", "--root="+root.String(), "--run-id="+id, "--step=capture", name))
	}
}

// Deleting a library DAG's definition by a bare name, which the lookup finds
// in the library, clears that DAG's recordings in the namespace and keeps
// those of the namespace's own DAG of the same name.
func TestRmLibraryDefinitionClearsItsRecordings(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	h.file(t, "namespaces/weather/orders.yaml")
	library := h.write(t, "library/trial.yaml", "name: orders\nsteps:\n  - run: echo ok\n")
	store := ordersRecordings(t, h)

	_, stderr, err := h.runDagu(t, []*cobra.Command{Rm()}, "rm", "-H", "-d", "-f", "--namespace", "weather", "trial")
	require.NoError(t, err, stderr)

	assert.NoFileExists(t, library)
	steps, err := store(true).Steps("orders")
	require.NoError(t, err)
	assert.Empty(t, steps, "the library DAG's recordings")
	steps, err = store(false).Steps("orders")
	require.NoError(t, err)
	assert.Equal(t, []string{"login"}, steps, "the namespace's DAG's recordings")
}

// rm -d removes the recordings of the definition that the file name finds
// in the namespace, also when the working directory holds a library DAG's
// file of that name. It changes the working directory, so it does not run
// in parallel.
func TestRmDefinitionOfNamespaceFromLibraryDir(t *testing.T) {
	h := newNamespacesHome(t)
	own := h.file(t, "namespaces/weather/orders.yaml")
	library := h.file(t, "library/orders.yaml")
	store := ordersRecordings(t, h)
	t.Chdir(filepath.Dir(library))

	_, stderr, err := h.runDagu(t, []*cobra.Command{Rm()}, "rm", "-H", "-d", "-f", "--namespace", "weather", "orders.yaml")
	require.NoError(t, err, stderr)

	assert.NoFileExists(t, own)
	assert.FileExists(t, library)
	steps, err := store(false).Steps("orders")
	require.NoError(t, err)
	assert.Empty(t, steps, "the namespace's DAG's recordings")
	steps, err = store(true).Steps("orders")
	require.NoError(t, err)
	assert.Equal(t, []string{"login"}, steps, "the library DAG's recordings")
}

// ordersRecordings records step login of DAG orders in both the own and the
// library recordings of namespace weather, and returns the browser
// recordings of either.
func ordersRecordings(t *testing.T, h namespacesHome) func(library bool) *replaycache.Store {
	t.Helper()
	ctx, err := NewContext(h.command(t, "test", ""), nil)
	require.NoError(t, err)
	store := func(library bool) *replaycache.Store {
		dir, err := ctx.Config.RecordingsDir("weather", library)
		require.NoError(t, err)
		return replaycache.New(filepath.Join(dir, browserhost.DataDirName))
	}
	for _, inLibrary := range []bool{false, true} {
		path := store(inLibrary).Path("orders", "login")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	}
	return store
}

// --from-dag names the DAG whose commit points are approved, by its file too:
// a library DAG of the same name is another DAG, so only its points are
// approved. The file of another namespace's DAG is refused.
func TestBrowserWritesApproveFromLibraryDAG(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	h.file(t, "namespaces/weather/books.yaml")
	other := h.file(t, "namespaces/intraday/books.yaml")
	library := h.file(t, "library/books.yaml")
	ctx, err := NewContext(h.command(t, "test", ""), nil)
	require.NoError(t, err)
	store := func(library bool) *writegate.CommitStore {
		dir, err := ctx.Config.RecordingsDir("weather", library)
		require.NoError(t, err)
		return writegate.NewCommitStore(filepath.Join(dir, browserhost.DataDirName))
	}
	save := writegate.CommitPoint{Key: "k1", Op: 1, Operation: "Click Save", Signature: "POST https://books.example.com/api/deals? {amount}"}
	attach := writegate.CommitPoint{Key: "k2", Op: 2, Operation: "Click Attach", Signature: "POST https://books.example.com/api/files? {file(file)}"}
	require.NoError(t, store(true).Note(t.Context(), "books", "enter", save))
	require.NoError(t, store(false).Note(t.Context(), "books", "enter", save, attach))
	approve := func(from string) error {
		_, _, err := h.runDagu(t, []*cobra.Command{Browser()}, "browser", "writes", "approve", "--namespace", "weather", "books", "--from-dag", from)
		return err
	}

	require.ErrorContains(t, approve(other), "belongs to namespace intraday")
	require.NoError(t, approve(library))
	points, err := store(false).Load("books", "enter")
	require.NoError(t, err)
	assert.Equal(t, []string{save.Signature}, writegate.Allowed(points, "k1"))
	assert.Empty(t, writegate.Allowed(points, "k2"), "a point that the library DAG does not have")
}

// session export refuses a --dag file of another namespace's DAG, whose runs
// would not find what it records.
func TestBrowserSessionExportRefusesDAGOfOtherNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	h.file(t, "namespaces/weather/orders.yaml")
	other := h.file(t, "namespaces/intraday/orders.yaml")

	_, _, err := h.runDagu(t, []*cobra.Command{Browser()},
		"browser", "session", "export", "ab2cd3ef4g", "--namespace", "weather", "--dag", other, "--step", "fetch")
	require.ErrorContains(t, err, "belongs to namespace intraday")
}

// On a worker host, the commands of recordings reach a namespace that the
// registry of the host does not hold by its name or its ID, from what a
// worker keeps for its runs there, and each its own DAGs' or its library
// DAGs' recordings. An ID comes before a name, a name that two such
// namespaces have is refused with their IDs, and a name that none has with
// the error of any command.
// Such a namespace takes a DAG by its name, which a file of the host's own
// DAGs, here one that names another DAG, does not stand in for.
func TestRecordingsCommandsOfRemoteNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	library := h.file(t, "library/orders.yaml")
	host := h.write(t, "orders.yaml", "name: shipments\nsteps:\n  - run: echo ok\n")
	dataDir := filepath.Join(h.home, "data")
	// remote keeps a namespace's recordings as a worker does when the
	// coordinator gives the namespace's name, or none.
	remote := func(id, name string) worker.RemoteNamespace {
		ns := worker.RemoteNamespace{ID: id, Name: name}
		dir := ns.RecordingsDir(dataDir, false)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		if name != "" {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "@name"), []byte(name), 0o600))
		}
		return ns
	}
	ops, older := remote("ops-id", "ops"), remote("older-id", "")
	billing := remote("billing-1", "billing")
	remote("billing-2", "billing")
	upper := remote("upper-id", "BILLING-1")
	run := func(args ...string) error {
		_, _, err := h.runDagu(t, []*cobra.Command{Browser()}, append([]string{"browser"}, args...)...)
		return err
	}

	// Each command clears the recordings at its position and those before it.
	commands := []struct {
		args []string
		dir  string
	}{
		{[]string{"--namespace", "ops", "orders"}, ops.RecordingsDir(dataDir, false)},
		{[]string{"--namespace", "ops", library}, ops.RecordingsDir(dataDir, true)},
		{[]string{"--namespace", "older-id", "orders"}, older.RecordingsDir(dataDir, false)},
		{[]string{"--namespace", "billing-1", "orders"}, billing.RecordingsDir(dataDir, false)},
		{[]string{"--namespace", "upper-id", "orders"}, upper.RecordingsDir(dataDir, false)},
		{[]string{"orders"}, dataDir},
	}
	cache := func(dir string) *replaycache.Store {
		return replaycache.New(filepath.Join(dir, browserhost.DataDirName))
	}
	for _, command := range commands {
		path := cache(command.dir).Path("orders", "login")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	}
	for i, command := range commands {
		require.NoError(t, run(append([]string{"cache", "clear"}, command.args...)...), command.args)
		for j, other := range commands {
			steps, err := cache(other.dir).Steps("orders")
			require.NoError(t, err)
			assert.Equal(t, j > i, len(steps) == 1, "after %v, %s", command.args, other.dir)
		}
	}
	require.ErrorContains(t, run("cache", "clear", "--namespace", "billing", "orders"), "with the IDs billing-1, billing-2")
	require.ErrorContains(t, run("cache", "clear", "--namespace", "nowhere", "orders"), `namespace "nowhere" does not exist`)
	require.ErrorContains(t, run("cache", "clear", "--namespace", "ops", host), "is not the file of a library DAG")
	require.ErrorContains(t, run("writes", "approve", "--namespace", "ops", "orders", "--from-dag", host), "is not the file of a library DAG")
	export := func(dag string) error {
		return run("session", "export", "ab2cd3ef4g", "--namespace", "ops", "--dag", dag, "--step", "fetch")
	}
	require.ErrorContains(t, export(host), "is not the file of a library DAG")
	require.ErrorContains(t, export("orders"), `no browser session "ab2cd3ef4g" on this host`)

	store := writegate.NewCommitStore(filepath.Join(ops.RecordingsDir(dataDir, false), browserhost.DataDirName))
	save := writegate.CommitPoint{Key: "k1", Op: 1, Operation: "Click Save", Signature: "POST https://books.example.com/api/deals? {amount}"}
	require.NoError(t, store.Note(t.Context(), "orders", "enter", save))
	allowed := func() []string {
		points, err := store.Load("orders", "enter")
		require.NoError(t, err)
		return writegate.Allowed(points, "k1")
	}
	require.NoError(t, run("writes", "approve", "--namespace", "ops", "orders"))
	assert.Equal(t, []string{save.Signature}, allowed())
	require.NoError(t, run("writes", "revoke", "--namespace", "ops-id", "orders"))
	assert.Empty(t, allowed())
}
