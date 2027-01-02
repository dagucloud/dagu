// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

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

// runDirs are the directories that a run gives its steps.
type runDirs struct{ recordings, namespaceData string }

// runDirsExecutor keeps the directories that the run of each DAG gives its
// steps.
type runDirsExecutor struct{ seen *sync.Map }

func (runDirsExecutor) SetStdout(io.Writer) {}

func (runDirsExecutor) SetStderr(io.Writer) {}

func (runDirsExecutor) Kill(os.Signal) error { return nil }

func (e runDirsExecutor) Run(ctx context.Context) error {
	env := runtime.GetEnv(ctx)
	e.seen.Store(env.DAG.Name, runDirs{env.RecordingsDir, env.NamespaceDataDir})
	return nil
}

// Steps get the recordings of the DAG that they belong to, and the data
// directory of the namespace that they run in (Spec 102). A library DAG uses
// the recordings of the library and the namespace's data directory also when
// a DAG of the namespace calls it, and when only that child is retried.
func TestRunDirs(t *testing.T) {
	t.Parallel()
	action := "test-recordings-dir-" + t.Name()
	var seen sync.Map
	runtimeexec.RegisterExecutor(action, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return runDirsExecutor{seen: &seen}, nil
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
	run := func(args ...string) map[string]runDirs {
		t.Helper()
		seen.Clear()
		_, stderr, err := h.runDagu(t, []*cobra.Command{Start(), Retry()}, args...)
		require.NoError(t, err, stderr)
		got := map[string]runDirs{}
		seen.Range(func(name, dirs any) bool {
			got[name.(string)] = dirs.(runDirs)
			return true
		})
		return got
	}

	dataDir := ctx.Config.Paths.DataDir
	assert.Equal(t, map[string]runDirs{"caller": {dataDir, dataDir}},
		run("start", "caller"))
	weather := recordings("weather", false)
	inLibrary := runDirs{recordings("weather", true), weather}
	assert.Equal(t, map[string]runDirs{"caller": {weather, weather}, "shared": inLibrary, "inner": inLibrary},
		run("start", "--namespace", "weather", "--run-id=root-1", "caller"))
	assert.Equal(t, map[string]runDirs{"shared": inLibrary, "inner": inLibrary},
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
		assert.Equal(t, map[string]runDirs{name: inLibrary},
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

// session open takes the profile of the namespace that it addresses: one of
// this host, one that only a worker of this host knows, or the default one
// (Spec 102). A session of each namespace holds the profile there, so each
// open stops before a browser starts, naming the session of its namespace.
// The commands on a session take the namespace as open does, so
// DAGU_NAMESPACE, which the session's watchdog inherits, may name one that
// only a worker knows.
func TestBrowserSessionOfNamespace(t *testing.T) {
	h := newNamespacesHome(t)
	ctx, err := NewContext(h.command(t, "test", ""), nil)
	require.NoError(t, err)
	dataDir := ctx.Config.Paths.DataDir
	weather, err := ctx.Config.RecordingsDir("weather", false)
	require.NoError(t, err)
	ops := worker.RemoteNamespace{ID: "ops-id", Name: "ops"}.RecordingsDir(dataDir, false)
	require.NoError(t, os.MkdirAll(ops, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ops, "@name"), []byte("ops"), 0o600))
	sessions := browserhost.NewInteractiveStore(filepath.Join(dataDir, browserhost.DataDirName))
	opens := []struct {
		args    []string
		dir     string
		session string
	}{
		{nil, dataDir, "defaultses"},
		{[]string{"--namespace", "weather"}, weather, "weatherses"},
		{[]string{"--namespace", "ops"}, ops, "opssession"},
	}
	for _, open := range opens {
		profile := filepath.Join(open.dir, "browser", "profiles", "shop")
		require.NoError(t, os.MkdirAll(profile, 0o700))
		require.NoError(t, sessions.Save(browserhost.Record{
			ID: open.session, State: browserhost.StateInteractive, Profile: "shop", UserDataDir: profile, Deadline: time.Now().Add(time.Hour),
		}))
	}

	for _, open := range opens {
		args := append([]string{"browser", "session", "open", "--profile", "shop"}, open.args...)
		_, _, err := h.runDagu(t, []*cobra.Command{Browser()}, args...)
		require.ErrorContains(t, err, `browser profile "shop" is held by browser session `+open.session+";", args)
	}

	t.Setenv("DAGU_NAMESPACE", "ops")
	_, _, err = h.runDagu(t, []*cobra.Command{Browser()}, "browser", "session", "close", "opssession")
	require.NoError(t, err)
	_, err = sessions.Load("opssession")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// On the host of a worker, the commands on recordings also take a namespace
// that only the worker knows (Spec 102).
func TestRecordingsCommandsOfRemoteNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	library := h.file(t, "library/orders.yaml")
	host := h.write(t, "orders.yaml", "name: shipments\nsteps:\n  - run: echo ok\n")
	dataDir := filepath.Join(h.home, "data")
	// remote makes the directory that a worker keeps for a namespace. An empty
	// name is one that the coordinator did not send.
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

	export := func(dag string) error {
		return run("session", "export", "ab2cd3ef4g", "--namespace", "ops", "--dag", dag, "--step", "fetch")
	}

	t.Run("CacheClear", func(t *testing.T) {
		// Each command clears the recordings at its position and keeps those
		// after it.
		commands := []struct {
			args []string
			dir  string
		}{
			{[]string{"--namespace", "ops", "orders"}, ops.RecordingsDir(dataDir, false)},
			{[]string{"--namespace", "ops", library}, ops.RecordingsDir(dataDir, true)},
			{[]string{"--namespace", "older-id", "orders"}, older.RecordingsDir(dataDir, false)},
			// This ID is also the name of the next namespace.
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
	})

	t.Run("WritesApproveAndRevoke", func(t *testing.T) {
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
	})

	// The export gets as far as looking for the session.
	t.Run("SessionExport", func(t *testing.T) {
		require.ErrorContains(t, export("orders"), `no browser session "ab2cd3ef4g" on this host`)
	})

	t.Run("AmbiguousOrUnknownName", func(t *testing.T) {
		require.ErrorContains(t, run("cache", "clear", "--namespace", "billing", "orders"), "with the IDs billing-1, billing-2")
		require.ErrorContains(t, run("cache", "clear", "--namespace", "nowhere", "orders"), `namespace "nowhere" does not exist`)
	})

	// A DAG file of this host belongs to another DAG than the one meant.
	t.Run("FileOfThisHost", func(t *testing.T) {
		const refused = "is not the file of a library DAG"
		require.ErrorContains(t, run("cache", "clear", "--namespace", "ops", host), refused)
		require.ErrorContains(t, run("writes", "approve", "--namespace", "ops", "orders", "--from-dag", host), refused)
		require.ErrorContains(t, export(host), refused)
	})
}

// Recording commands accept a bare DAG name ending in .yaml or .yml when no
// such DAG file exists on the host (for example a sub-DAG called on a worker
// as "child-file.yaml").
func TestRecordingCommandsAcceptYAMLNamedDAG(t *testing.T) {
	t.Parallel()

	h := newNamespacesHome(t)
	dataDir := filepath.Join(h.home, "data")
	ops := worker.RemoteNamespace{ID: "ops-id", Name: "ops"}
	opsDir := ops.RecordingsDir(dataDir, false)
	require.NoError(t, os.MkdirAll(opsDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(opsDir, "@name"), []byte("ops"), 0o600))

	for _, tc := range []struct {
		name string
		dir  string
		ns   []string
		// refused is the error of a missing path with a directory separator.
		refused string
	}{
		{name: "DefaultNamespace", dir: dataDir, refused: "exists neither in the current directory"},
		{name: "RemoteNamespace", dir: opsDir, ns: []string{"--namespace", "ops"}, refused: "is not the file of a library DAG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const dagName = "child-file.yaml"
			for _, subDir := range []string{browserhost.DataDirName, computerhost.DataDirName, workbook.DataDirName} {
				path := replaycache.New(filepath.Join(tc.dir, subDir)).Path(dagName, "step1")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
			}
			store := writegate.NewCommitStore(filepath.Join(tc.dir, browserhost.DataDirName))
			save := writegate.CommitPoint{Key: "k1", Op: 1, Operation: "Click Save", Signature: "POST https://books.example.com/api/deals? {amount}"}
			require.NoError(t, store.Note(t.Context(), dagName, "enter", save))

			runDagu := func(cmd *cobra.Command, args ...string) (string, error) {
				stdout, _, err := h.runDagu(t, []*cobra.Command{cmd}, slices.Concat(args, tc.ns)...)
				return stdout, err
			}
			run := func(cmd *cobra.Command, args ...string) string {
				t.Helper()
				stdout, err := runDagu(cmd, args...)
				require.NoError(t, err, args)
				return stdout
			}

			run(Browser(), "browser", "cache", "clear", dagName)
			steps, err := replaycache.New(filepath.Join(tc.dir, browserhost.DataDirName)).Steps(dagName)
			require.NoError(t, err)
			assert.Empty(t, steps)

			out := run(Computer(), "computer", "cache", "show", dagName, "--format", "json")
			assert.Contains(t, out, `"operations"`)
			run(Computer(), "computer", "cache", "clear", dagName)
			steps, err = replaycache.New(filepath.Join(tc.dir, computerhost.DataDirName)).Steps(dagName)
			require.NoError(t, err)
			assert.Empty(t, steps)

			run(Xlsx(), "xlsx", "cache", "clear", dagName)
			steps, err = replaycache.New(filepath.Join(tc.dir, workbook.DataDirName)).Steps(dagName)
			require.NoError(t, err)
			assert.Empty(t, steps)

			out = run(Browser(), "browser", "writes", "list", dagName)
			assert.Contains(t, out, dagName)
			run(Browser(), "browser", "writes", "approve", dagName)
			points, err := store.Load(dagName, "enter")
			require.NoError(t, err)
			assert.Equal(t, []string{save.Signature}, writegate.Allowed(points, "k1"))
			run(Browser(), "browser", "writes", "revoke", dagName)
			points, err = store.Load(dagName, "enter")
			require.NoError(t, err)
			assert.Empty(t, writegate.Allowed(points, "k1"))

			// A path with a directory separator is still rejected when missing.
			_, err = runDagu(Browser(), "browser", "cache", "clear", "missing/child-file.yaml")
			require.ErrorContains(t, err, tc.refused)
		})
	}
}
