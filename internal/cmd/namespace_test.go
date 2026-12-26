// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namespacesHome is a Dagu home whose namespaces_dir and alt_dags_dir lie in its
// dags directory, with the namespaces weather and intraday registered.
type namespacesHome struct {
	home   string
	config string
	dags   string
}

func newNamespacesHome(t *testing.T, switchOn bool) namespacesHome {
	t.Helper()
	home := t.TempDir()
	dags := filepath.Join(home, "dags")
	content := "paths:\n" +
		"  dags_dir: " + strconv.Quote(dags) + "\n" +
		"  namespaces_dir: " + strconv.Quote(filepath.Join(dags, "namespaces")) + "\n" +
		"  alt_dags_dir: " + strconv.Quote(filepath.Join(dags, "library")) + "\n"
	if switchOn {
		content += "experimental_namespaces: true\n"
	}
	configPath := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))
	registry := namespaceregistry.New(filepath.Join(home, "data"))
	for _, name := range []string{"weather", "intraday"} {
		_, err := registry.Create(context.Background(), namespace.CreateInput{Name: name})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(dags, "namespaces", name), 0o750))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(dags, "library"), 0o750))
	return namespacesHome{home: home, config: configPath, dags: dags}
}

// command returns the command called name with the home's flags set, and
// --namespace when namespaceName is set.
func (h namespacesHome) command(t *testing.T, name, namespaceName string) *cobra.Command {
	t.Helper()
	command := &cobra.Command{Use: name}
	initFlags(command)
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", h.home))
	require.NoError(t, command.Flags().Set("config", h.config))
	if namespaceName != "" {
		require.NoError(t, command.Flags().Set(namespaceFlag.name, namespaceName))
	}
	return command
}

func (h namespacesHome) file(t *testing.T, rel string) string {
	t.Helper()
	return h.write(t, rel, "steps:\n  - run: echo ok\n")
}

// write writes content to the file at rel in the dags directory.
func (h namespacesHome) write(t *testing.T, rel, content string) string {
	t.Helper()
	path := filepath.Join(h.dags, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// TestAddressedNamespace proves the order of Spec 102 "CLI": --namespace, then
// DAGU_NAMESPACE, then the namespace whose DAG directory holds the current
// directory, then the default namespace. It sets the environment and the
// working directory, so it does not run in parallel.
func TestAddressedNamespace(t *testing.T) {
	h := newNamespacesHome(t, true)
	weatherDir := filepath.Join(h.dags, "namespaces", "weather")
	require.NoError(t, os.MkdirAll(filepath.Join(weatherDir, "etl"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(h.dags, "namespaces", "stray"), 0o750))

	tests := []struct {
		name      string
		flag      string
		env       string
		dir       string
		namespace string
		dagsDir   string
	}{
		{name: "Default", dir: h.home, namespace: "default", dagsDir: h.dags},
		{name: "Flag", flag: "weather", dir: h.home, namespace: "weather", dagsDir: weatherDir},
		{name: "FlagAnyCase", flag: "WEATHER", dir: h.home, namespace: "weather", dagsDir: weatherDir},
		{name: "FlagDefault", flag: "Default", dir: weatherDir, namespace: "default", dagsDir: h.dags},
		{name: "Env", env: "weather", dir: h.home, namespace: "weather", dagsDir: weatherDir},
		{name: "FlagBeforeEnv", flag: "intraday", env: "weather", dir: h.home, namespace: "intraday",
			dagsDir: filepath.Join(h.dags, "namespaces", "intraday")},
		{name: "EnvBeforeDirectory", env: "intraday", dir: weatherDir, namespace: "intraday",
			dagsDir: filepath.Join(h.dags, "namespaces", "intraday")},
		{name: "Directory", dir: filepath.Join(weatherDir, "etl"), namespace: "weather", dagsDir: weatherDir},
		{name: "UnregisteredDirectory", dir: filepath.Join(h.dags, "namespaces", "stray"), namespace: "default", dagsDir: h.dags},
		{name: "DefaultDirectory", dir: h.dags, namespace: "default", dagsDir: h.dags},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(runenv.EnvKeyNamespace, tt.env)
			t.Chdir(tt.dir)

			ctx, err := NewContext(h.command(t, "status", tt.flag), nil)
			require.NoError(t, err)
			assert.Equal(t, tt.namespace, ctx.namespace.Name)
			assert.Equal(t, tt.namespace, ctx.DAGRunMgr.Namespace())
			assert.Equal(t, tt.dagsDir, ctx.namespacePaths().DAGsDir)
		})
	}

	// The error names where the name came from and how to see the namespaces.
	t.Run("Unknown", func(t *testing.T) {
		for _, tt := range []struct{ flag, env, source string }{
			{flag: "nowhere", source: "--namespace"},
			{env: "nowhere", source: "DAGU_NAMESPACE"},
		} {
			t.Setenv(runenv.EnvKeyNamespace, tt.env)
			_, err := NewContext(h.command(t, "status", tt.flag), nil)
			require.ErrorContains(t, err,
				`namespace "nowhere" does not exist; `+tt.source+` names it. Run "dagu namespace list" to see the namespaces`)
		}
	})
}

// TestPsEveryNamespace proves that dagu ps covers the host while namespaces are
// on: the runs of every namespace and of the library DAGs that run in each,
// whatever the current directory. --namespace or DAGU_NAMESPACE narrows it to
// one namespace. It sets the environment and the working directory, so it
// does not run in parallel.
func TestPsEveryNamespace(t *testing.T) {
	h := newNamespacesHome(t, true)
	t.Setenv(runenv.EnvKeyNamespace, "")
	acquire := func(namespaceName string, library bool, dagName string) {
		t.Helper()
		c, err := NewContext(h.command(t, "ps", namespaceName), nil)
		require.NoError(t, err)
		procs := c.namespaceStores.ProcRepository
		if library {
			_, procs = c.namespaceStores.LibraryRuns()
		}
		handle, err := procs.Acquire(context.Background(), dagName, proc.ProcMeta{
			Name: dagName, DAGRunID: dagName + "-run", AttemptID: "attempt-1",
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = handle.Stop(context.Background()) })
	}
	acquire("default", false, "cleanup")
	acquire("weather", false, "forecast")
	acquire("intraday", true, "score")
	ps := func(args ...string) string {
		t.Helper()
		stdout, _, err := h.runDagu(t, []*cobra.Command{Ps()}, append([]string{"ps"}, args...)...)
		require.NoError(t, err)
		return stdout
	}

	t.Chdir(filepath.Join(h.dags, "namespaces", "weather"))
	all := ps()
	assert.Regexp(t, `(?m)^NAMESPACE +DAG +RUN_ID `, all)
	assert.Regexp(t, `(?m)^default +cleanup +cleanup-run `, all)
	assert.Regexp(t, `(?m)^weather +forecast +forecast-run `, all)
	assert.Regexp(t, `(?m)^intraday +score \(library\) +score-run `, all)

	var listed []struct {
		Namespace string `json:"namespace"`
		Library   bool   `json:"library"`
		Name      string `json:"name"`
	}
	require.NoError(t, json.Unmarshal([]byte(ps("--format", "json")), &listed))
	var rows []string
	for _, l := range listed {
		rows = append(rows, l.Namespace+"/"+l.Name+"/"+strconv.FormatBool(l.Library))
	}
	assert.ElementsMatch(t, []string{"default/cleanup/false", "intraday/score/true", "weather/forecast/false"}, rows)

	weather := ps("--namespace", "weather")
	assert.Contains(t, weather, "forecast-run")
	assert.NotContains(t, weather, "score-run")
	assert.NotContains(t, weather, "cleanup-run")
	t.Setenv(runenv.EnvKeyNamespace, "intraday")
	intraday := ps()
	assert.Contains(t, intraday, "score-run")
	assert.NotContains(t, intraday, "forecast-run")
	t.Setenv(runenv.EnvKeyNamespace, "")
	assert.Equal(t, "No running processes in namespace weather\n", ps("--namespace", "weather", "--dag", "nowhere"))
}

// TestNamespacesOff proves the dark rule: with namespaces off, --namespace is the
// unknown flag it was, DAGU_NAMESPACE and the current directory change
// nothing, and runs bind to no namespace.
func TestNamespacesOff(t *testing.T) {
	h := newNamespacesHome(t, false)
	t.Setenv(runenv.EnvKeyNamespace, "nowhere")
	t.Chdir(filepath.Join(h.dags, "namespaces", "weather"))

	_, err := NewContext(h.command(t, "status", "weather"), nil)
	require.ErrorIs(t, err, errNamespaceFlagUnknown)
	assert.EqualError(t, err, "unknown flag: --namespace")

	ctx, err := NewContext(h.command(t, "status", ""), nil)
	require.NoError(t, err)
	assert.Empty(t, ctx.DAGRunMgr.Namespace())
	assert.Equal(t, h.dags, ctx.namespacePaths().DAGsDir)
	require.NoError(t, ctx.checkDAGFile([]string{h.file(t, "namespaces/weather/forecast.yaml")}))

	// A child that a parent started while namespaces were on still names the
	// default namespace.
	ctx, err = NewContext(h.command(t, "status", "default"), nil)
	require.NoError(t, err)
	assert.Empty(t, ctx.DAGRunMgr.Namespace())

	// Each command keeps its own handling of a flag error.
	_, _, err = h.runDagu(t, []*cobra.Command{Test()}, "test", "--namespace", "weather")
	var exit *exitStatusError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, testExitInvalid, exit.ExitStatus())
}

// TestNamespaceCommandsAddressNoNamespace proves that DAGU_NAMESPACE naming a
// namespace not created yet does not keep dagu namespace from creating it. It
// sets the environment, so it does not run in parallel.
func TestNamespaceCommandsAddressNoNamespace(t *testing.T) {
	h := newNamespacesHome(t, true)
	t.Setenv(runenv.EnvKeyNamespace, "ops")

	for _, args := range [][]string{{"namespace", "create", "ops"}, {"namespace", "list"}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Namespace()}, args...)
		require.NoError(t, err, "%v: %s", args, stderr)
	}
	stdout, _, err := h.runDagu(t, []*cobra.Command{Namespace()}, "namespace", "--help")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Create, list, and delete namespaces")
}

// TestLegacyNamespaceNames proves that --project, DAGU_PROJECT, and dagu
// project keep their meaning while namespaces are on, each with a warning,
// and that --project beside --namespace is refused. It sets the
// environment, so it does not run in parallel.
func TestLegacyNamespaceNames(t *testing.T) {
	h := newNamespacesHome(t, true)
	legacyFlag := func(t *testing.T, value string) *cobra.Command {
		t.Helper()
		command := h.command(t, "status", "")
		require.NoError(t, command.Flags().Set(legacyNamespaceFlag.name, value))
		return command
	}

	ctx, err := NewContext(legacyFlag(t, "weather"), nil)
	require.NoError(t, err)
	assert.Equal(t, "weather", ctx.namespace.Name)
	assert.Contains(t, ctx.Config.Warnings, "--project is read as --namespace until v3.1; rename it")

	command := legacyFlag(t, "weather")
	require.NoError(t, command.Flags().Set(namespaceFlag.name, "intraday"))
	_, err = NewContext(command, nil)
	require.EqualError(t, err, "--project and --namespace are both set; remove --project")

	t.Setenv(runenv.EnvKeyProject, "intraday")
	ctx, err = NewContext(h.command(t, "status", ""), nil)
	require.NoError(t, err)
	assert.Equal(t, "intraday", ctx.namespace.Name)
	assert.Contains(t, ctx.Config.Warnings, "DAGU_PROJECT is read as DAGU_NAMESPACE until v3.1; rename it")

	// A step gets both variables with one value; a script that changes only
	// one of them is refused, since either may be the one it meant.
	t.Setenv(runenv.EnvKeyNamespace, "Intraday")
	ctx, err = NewContext(h.command(t, "status", ""), nil)
	require.NoError(t, err)
	assert.Equal(t, "intraday", ctx.namespace.Name)
	assert.NotContains(t, ctx.Config.Warnings, "DAGU_PROJECT is read as DAGU_NAMESPACE until v3.1; rename it")
	t.Setenv(runenv.EnvKeyNamespace, "weather")
	_, err = NewContext(h.command(t, "status", ""), nil)
	require.EqualError(t, err, `DAGU_NAMESPACE names namespace "weather" but DAGU_PROJECT names "intraday"; `+
		"a step gets both, so set both, or pass --namespace")
	ctx, err = NewContext(h.command(t, "status", "weather"), nil)
	require.NoError(t, err)
	assert.Equal(t, "weather", ctx.namespace.Name)

	for _, args := range [][]string{{"project", "list"}, {"ns", "list"}} {
		stdout, stderr, err := h.runDagu(t, []*cobra.Command{Namespace(), LegacyNamespace()}, args...)
		require.NoError(t, err, "%v: %s", args, stderr)
		assert.Contains(t, stdout, "weather", args)
	}
}

// TestLegacyNamespaceFlagOff proves that --project stays the unknown flag it
// was while namespaces are off, except for the default namespace.
func TestLegacyNamespaceFlagOff(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, false)
	command := h.command(t, "status", "")
	require.NoError(t, command.Flags().Set(legacyNamespaceFlag.name, "weather"))
	_, err := NewContext(command, nil)
	require.ErrorIs(t, err, errLegacyNamespaceFlagUnknown)
	assert.EqualError(t, err, "unknown flag: --project")

	command = h.command(t, "status", "")
	require.NoError(t, command.Flags().Set(legacyNamespaceFlag.name, "default"))
	_, err = NewContext(command, nil)
	require.NoError(t, err)
}

// TestNamespaceEnqueue proves that a run queued in a namespace other than the
// default one waits in that namespace's queue and not in the default one's.
func TestNamespaceEnqueue(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	h.file(t, "namespaces/weather/forecast.yaml")

	_, _, err := h.runDagu(t, []*cobra.Command{Enqueue()}, "enqueue", "--namespace", "weather", "forecast")
	require.NoError(t, err)
	for namespace, want := range map[string]int{"weather": 1, "default": 0} {
		ctx, err := NewContext(h.command(t, "enqueue", namespace), nil)
		require.NoError(t, err)
		items, err := ctx.Persistence.QueueStore.All(ctx)
		require.NoError(t, err)
		assert.Len(t, items, want, namespace)
	}
}

func TestNamespaceFlagHidden(t *testing.T) {
	t.Parallel()

	for _, command := range []*cobra.Command{Start(), Status(), Test(), Validate(), Server()} {
		flag := command.Flags().Lookup(namespaceFlag.name)
		require.NotNil(t, flag, command.Name())
		assert.True(t, flag.Hidden, command.Name())
		assert.NotContains(t, command.UsageString(), "--"+namespaceFlag.name, command.Name())
	}
}

func TestNamespaceFlagRefusedByServices(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)

	for _, name := range []string{"server", "scheduler", "coordinator", "start-all", "worker"} {
		_, err := NewContext(h.command(t, name, "weather"), nil)
		require.ErrorContains(t, err, "serves every namespace", name)
	}
}

// TestCheckDAGFile proves Spec 102 criterion 50: a DAG file of another
// namespace is refused, and the error names its namespace. A file in the
// library or in no namespace's DAG directory runs in the addressed namespace.
func TestCheckDAGFile(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	ctx, err := NewContext(h.command(t, "start", "weather"), nil)
	require.NoError(t, err)

	for _, rel := range []string{"namespaces/weather/forecast.yaml", "library/abc.yaml", "namespaces/stray/x.yaml"} {
		require.NoError(t, ctx.checkDAGFile([]string{h.file(t, rel)}), rel)
	}
	outside := filepath.Join(h.home, "elsewhere.yaml")
	require.NoError(t, os.WriteFile(outside, []byte("steps: []\n"), 0o600))
	require.NoError(t, ctx.checkDAGFile([]string{outside}))
	require.NoError(t, ctx.checkDAGFile([]string{"forecast"}), "a name resolves in the namespace")

	for rel, owner := range map[string]string{"cleanup.yaml": "default", "namespaces/intraday/auction.yaml": "intraday"} {
		err := ctx.checkDAGFile([]string{h.file(t, rel)})
		require.ErrorContains(t, err, "belongs to namespace "+owner+", not to namespace weather", rel)
	}
	// A name is checked at the file the loader finds for it.
	err = ctx.checkDAGFile([]string{filepath.Join("..", "intraday", "auction")})
	require.ErrorContains(t, err, "belongs to namespace intraday")

	// A namespace's DAG directory that links out of paths.namespaces_dir still
	// holds its files.
	checkout := filepath.Join(h.home, "checkout")
	require.NoError(t, os.MkdirAll(checkout, 0o750))
	if err := os.Symlink(checkout, filepath.Join(h.dags, "namespaces", "linked")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	_, err = namespaceregistry.New(filepath.Join(h.home, "data")).Create(context.Background(), namespace.CreateInput{Name: "linked"})
	require.NoError(t, err)
	linked := filepath.Join(checkout, "job.yaml")
	require.NoError(t, os.WriteFile(linked, []byte("steps: []\n"), 0o600))
	require.ErrorContains(t, ctx.checkDAGFile([]string{linked}), "belongs to namespace linked")

	ctx.Command = &cobra.Command{Use: "secret"}
	require.NoError(t, ctx.checkDAGFile([]string{h.file(t, "cleanup.yaml")}), "only a DAG argument is checked")
}

// blockedDAG writes the default namespace's DAG file name.yaml, labelled with
// a workspace that does not exist, and blocks it.
func (h namespacesHome) blockedDAG(t *testing.T, name string) string {
	t.Helper()
	path := h.labelledDAG(t, name)
	h.block(t, path)
	return path
}

// labelledDAG writes the default namespace's DAG file name.yaml, labelled
// with a workspace that does not exist, once the install has migrated.
func (h namespacesHome) labelledDAG(t *testing.T, name string) string {
	t.Helper()
	// The first command migrates the install, which would record the file
	// on its own.
	_, err := NewContext(h.command(t, "status", ""), nil)
	require.NoError(t, err)
	path := filepath.Join(h.dags, name+".yaml")
	require.NoError(t, os.WriteFile(path, []byte("labels:\n  - workspace: nowhere\nsteps:\n  - run: echo ok\n"), 0o600))
	return path
}

// block records the DAG files at paths as migration records files whose
// workspace label it could not place, which do not load until the label
// is settled.
func (h namespacesHome) block(t *testing.T, paths ...string) {
	t.Helper()
	blocked := make(map[string]string, len(paths))
	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		blocked[resolved] = "workspace=nowhere"
	}
	registry := namespaceregistry.New(filepath.Join(h.home, "data"))
	require.NoError(t, registry.RecordUnsettled(context.Background(), blocked, nil))
}

// A command that loads the DAG its argument names, to run, plan, or stop
// it, refuses a blocked file by name and by path, and the error names the
// label.
func TestNamespaceBlockedDAGArgument(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	path := h.blockedDAG(t, "typo")

	for _, args := range [][]string{
		{"start", "typo"}, {"start", path}, {"enqueue", "typo"}, {"dry", "typo"}, {"restart", "typo"},
		{"stop", "typo"}, {"backfill", "start", "typo"}, {"calendar", "fires", "typo"},
	} {
		commands := []*cobra.Command{Start(), Enqueue(), Dry(), Restart(), Stop(), Backfill(), Calendar()}
		_, _, err := h.runDagu(t, commands, args...)
		require.ErrorContains(t, err, `workspace label "workspace=nowhere"`, args)
	}

	// A label that names a namespace made from a v2 workspace blocks the
	// file too, and the error names that namespace.
	_, err := namespaceregistry.New(filepath.Join(h.home, "data")).RegisterMigrated(context.Background(),
		namespace.CreateInput{Name: "payments", MigratedFrom: "payments"})
	require.NoError(t, err)
	pay := filepath.Join(h.dags, "pay.yaml")
	require.NoError(t, os.WriteFile(pay, []byte("labels:\n  - workspace: payments\nsteps:\n  - run: echo ok\n"), 0o600))
	for _, args := range [][]string{{"start", "pay"}, {"start", pay}} {
		_, _, err := h.runDagu(t, []*cobra.Command{Start()}, args...)
		require.ErrorContains(t, err, `its workspace label names namespace "payments"`, args)
	}
}

// A command that acts on a stored run, as a start from a past run or
// status, reaches the runs of a blocked file by its name or its path, of
// which it reads only the DAG name.
func TestNamespaceBlockedDAGReplay(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	path := h.labelledDAG(t, "typo")
	_, _, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id=saved", "typo")
	require.NoError(t, err)
	h.block(t, path)

	for _, target := range []string{"typo", path} {
		_, _, err = h.runDagu(t, []*cobra.Command{Start()}, "start", "--from-run-id=saved", target)
		require.NoError(t, err, target)
	}
	_, _, err = h.runDagu(t, []*cobra.Command{Status()}, "status", path)
	require.NoError(t, err)
}

// A command that loads each DAG file it selects reports a blocked file as
// one that does not load, and the error names the label.
func TestNamespaceBlockedDAGFiles(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	tested, untested := h.labelledDAG(t, "typo"), h.labelledDAG(t, "untested")
	h.block(t, tested, untested)
	require.NoError(t, os.WriteFile(filepath.Join(h.dags, "typo.test.yaml"), []byte("cases:\n  - name: runs\n    expect:\n      status: succeeded\n"), 0o600))
	const label = `workspace label "workspace=nowhere"`

	_, _, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", tested)
	require.ErrorContains(t, err, label)

	_, _, err = h.runDagu(t, []*cobra.Command{Test()}, "test", "--init", untested)
	require.ErrorContains(t, err, label)
	assert.NoFileExists(t, filepath.Join(h.dags, "untested.test.yaml"))

	// The tested DAG is reported through its test file, the other as a DAG
	// that does not load.
	stdout, _, err := h.runDagu(t, []*cobra.Command{Test()}, "test", "--format=json", h.dags)
	require.Error(t, err)
	var report struct {
		InvalidFiles []struct {
			File   string `json:"file"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		} `json:"invalid_files"`
		UntestedDAGs []string `json:"untested_dags"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	assert.NotContains(t, report.UntestedDAGs, testReportPath(untested))
	require.Len(t, report.InvalidFiles, 2)
	for _, file := range report.InvalidFiles {
		require.Len(t, file.Errors, 1, file.File)
		assert.Contains(t, file.Errors[0].Message, label, file.File)
	}
}

// TestNamespaceTestFiles proves Spec 102 criterion 47: dagu test with no
// argument selects the addressed namespace's test files and no other
// namespace's, and a test file given by path runs in its own namespace.
func TestNamespaceTestFiles(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	own := h.file(t, "ops/cleanup.test.yaml")
	weather := h.file(t, "namespaces/weather/forecast.test.yaml")
	h.file(t, "library/abc.test.yaml")

	selected := func(namespaceName string) []string {
		ctx, err := NewContext(h.command(t, "test", namespaceName), nil)
		require.NoError(t, err)
		selection, err := selectTestFiles(ctx, ctx.namespacePaths().DAGsDir, nil)
		require.NoError(t, err)
		files, err := ctx.ownFiles(selection.files)
		require.NoError(t, err)
		var paths []string
		for _, f := range files {
			paths = append(paths, f.path)
		}
		return paths
	}
	assert.Equal(t, []string{own}, selected("default"))
	assert.Equal(t, []string{weather}, selected("weather"))

	ctx, err := NewContext(h.command(t, "test", ""), nil)
	require.NoError(t, err)
	fileCtx, err := ctx.inNamespaceOf(weather)
	require.NoError(t, err)
	assert.Equal(t, "weather", fileCtx.namespace.Name)
	assert.Equal(t, "weather", fileCtx.DAGRunMgr.Namespace())
	assert.Equal(t, "default", ctx.namespace.Name, "the addressed namespace stays as it was")
}

// A DAG name that the addressed namespace lacks fails every command that
// resolves it, naming the other namespaces that have a DAG of that name, as
// the API's 404 does, and the --namespace to use. A library DAG's name says
// to give its file. A name nothing has is reported as no workflow's.
func TestNamespaceDAGNameElsewhere(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	h.file(t, "namespaces/weather/forecast.yaml")
	h.file(t, "namespaces/weather/report.yaml")
	h.file(t, "namespaces/intraday/report.yaml")
	score := h.file(t, "library/score.yaml")
	run := func(args ...string) error {
		t.Helper()
		commands := []*cobra.Command{Start(), Enqueue(), Dry(), Stop(), Restart(), Validate(), Test()}
		_, _, err := h.runDagu(t, commands, args...)
		require.Error(t, err, args)
		return err
	}

	for _, command := range []string{"start", "enqueue", "dry", "stop", "restart", "validate", "test"} {
		assert.ErrorContains(t, run(command, "forecast"),
			"DAG forecast not found in namespace default; namespaces with a DAG of that name: weather. "+
				"Run the command with --namespace weather", command)
	}
	assert.ErrorContains(t, run("start", "report"),
		"DAG report not found in namespace default; namespaces with a DAG of that name: intraday, weather. "+
			"Run the command with --namespace <name>")
	// A name resolves as a command resolves it in the addressed namespace, so
	// each namespace named would run it.
	h.file(t, "namespaces/weather/daily.yml")
	h.file(t, "namespaces/weather/README")
	assert.ErrorContains(t, run("start", "score"),
		"DAG score not found in namespace default; the library has one, which a command reaches by its file: "+score)
	assert.ErrorContains(t, run("start", "--namespace", "weather", "score"),
		"DAG score not found in namespace weather; the library has one")
	// Another namespace's base config is no DAG of its name.
	h.file(t, "namespaces/weather/base.yaml")
	for _, name := range []string{"nowhere", "base", "daily", "README"} {
		err := run("start", name)
		assert.NotContains(t, err.Error(), "not found in namespace", name)
		assert.ErrorContains(t, err, "no workflow named "+name+" exists in "+h.dags)
	}
	// The command that lists the workflows addresses the same namespace.
	assert.EqualError(t, run("start", "--namespace", "weather", "nowhere"),
		"no workflow named nowhere exists in "+filepath.Join(h.dags, "namespaces", "weather")+
			`. Run "dagu ls --namespace weather" to list workflows`)
}

// dagu validate reports a dag.run target given by the path of another
// namespace's file, with the error the run fails with, for a file given
// alone and for the files a directory selects. The path is looked up as
// the run looks it up. A target by name, which the namespace may yet have,
// and a path to nothing stay unreported, as before.
func TestValidateChildInOtherNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	forecast := h.file(t, "namespaces/weather/forecast.yaml")
	h.file(t, "namespaces/weather/README")
	dir := filepath.Join(h.dags, "namespaces", "intraday")
	caller := func(name, target string) string {
		path := filepath.Join(dir, name+".yaml")
		content := "steps:\n  - id: call\n    action: dag.run\n    with:\n      dag: " + strconv.Quote(target) + "\n"
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	byPath := caller("by-path", forecast)
	// A path without its .yml extension reaches the file as the run does.
	hourly := strings.TrimSuffix(h.file(t, "namespaces/weather/hourly.yml"), ".yml")
	byPathYML := caller("by-path-yml", hourly)
	// A relative path also resolves from the caller's namespace directory.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nested"), 0o750))
	nested := caller("nested/relative", "../weather/forecast.yaml")
	quiet := []string{
		caller("by-name", "forecast"),
		caller("missing", "../weather/nowhere.yaml"),
		// The run looks a path up with .yaml or .yml only.
		caller("plain-file", "../weather/README"),
	}
	validate := func(target string) (string, error) {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", "--namespace=intraday", target)
		return stderr, err
	}
	pathErr := `belongs to namespace "weather"; namespace "intraday" runs only its own DAGs and library DAGs`

	for _, file := range []string{byPath, byPathYML, nested} {
		stderr, err := validate(file)
		require.Error(t, err, file)
		assert.Contains(t, stderr, "child DAG ", file)
		assert.Contains(t, stderr, pathErr, file)
	}
	for _, file := range quiet {
		_, err := validate(file)
		require.NoError(t, err, file)
	}

	stderr, err := validate(dir)
	require.Error(t, err)
	assert.Contains(t, stderr, byPath+": step call: child DAG "+forecast)
	for _, file := range quiet {
		assert.NotContains(t, stderr, file+":")
	}
}

// A directory argument that reaches another namespace's DAG directory leaves
// out that namespace's base.yaml, which is its base config and no DAG, as it
// leaves out the base config of the addressed namespace. Each DAG there loads
// with that base config, so a step type it defines resolves.
func TestNamespaceBaseConfigNotSelected(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	intraday := filepath.Join(h.dags, "namespaces", "intraday")
	forecast := filepath.Join(intraday, "forecast.yaml")
	require.NoError(t, os.WriteFile(forecast, []byte("steps:\n  - type: greet\n"), 0o600))
	baseConfig := "step_types:\n  greet:\n    type: command\n    input_schema:\n      type: object\n" +
		"    template:\n      exec:\n        command: /bin/echo\n"
	require.NoError(t, os.WriteFile(filepath.Join(intraday, "base.yaml"), []byte(baseConfig), 0o600))

	// The one warning is the deprecated type: of the step, and no summary
	// follows, since base.yaml is not selected.
	_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", "--namespace=weather", intraday)
	require.NoError(t, err)
	assert.Equal(t, "WARN   "+forecast+`: Step "1": type is deprecated. Use action.`+"\n", stderr)

	stdout, _, err := h.runDagu(t, []*cobra.Command{Test()}, "test", "--namespace=weather", "--format=json", intraday)
	require.NoError(t, err)
	var report struct {
		UntestedDAGs []string `json:"untested_dags"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	assert.Equal(t, []string{testReportPath(forecast)}, report.UntestedDAGs)
}

// runDagu runs args with the home's flags on a root that holds commands.
func (h namespacesHome) runDagu(t *testing.T, commands []*cobra.Command, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(commands...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append(args, "--dagu-home="+h.home, "--config="+h.config))
	err = root.ExecuteContext(context.Background())
	return out.String(), errOut.String(), err
}

// The sync commands only know the default namespace's git sync, so one that
// addresses another namespace fails before it reads or writes a DAG file.
func TestNamespaceSync(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	remote := t.TempDir()
	repo, err := git.PlainInitWithOptions(remote, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(remote, "daily.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	worktree, err := repo.Worktree()
	require.NoError(t, err)
	_, err = worktree.Add("daily.yaml")
	require.NoError(t, err)
	_, err = worktree.Commit("add daily", &git.CommitOptions{Author: &object.Signature{Name: "test", Email: "test@example.com"}})
	require.NoError(t, err)
	content, err := os.ReadFile(h.config)
	require.NoError(t, err)
	content = append(content, "git_sync:\n  enabled: true\n  branch: main\n  repository: "+strconv.Quote(remote)+"\n  auth:\n    type: token\n    token: unused\n"...)
	require.NoError(t, os.WriteFile(h.config, content, 0o600))

	for _, args := range [][]string{
		{"status"},
		{"pull"},
		{"publish", "--all"},
		{"discard", "daily", "--yes"},
		{"forget", "daily", "--yes"},
		{"cleanup", "--yes"},
		{"delete", "daily", "--yes"},
		{"mv", "daily", "nightly", "--yes"},
	} {
		_, _, err := h.runDagu(t, []*cobra.Command{Sync()}, append(append([]string{"sync"}, args...), "--namespace=weather")...)
		assert.ErrorContains(t, err, `works on the default namespace only, and this command addresses "weather"`, args[0])
	}
	assert.NoFileExists(t, filepath.Join(h.dags, "daily.yaml"))

	_, _, err = h.runDagu(t, []*cobra.Command{Sync()}, "sync", "pull", "--namespace=default")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(h.dags, "daily.yaml"))
}

// TestNamespaceCommandOff proves the dark rule for dagu namespace: with namespaces
// off, the root help does not list it, and running it prints what an
// unknown command prints.
// It replaces how help ends the process, so it does not run in parallel.
func TestNamespaceCommandOff(t *testing.T) {
	h := newNamespacesHome(t, false)
	exitCode := 0
	exitHiddenHelp = func(code int) { exitCode = code }
	t.Cleanup(func() { exitHiddenHelp = os.Exit })

	_, before, beforeErr := h.runDagu(t, []*cobra.Command{Version()}, "namespace", "list")
	require.Error(t, beforeErr)
	require.Contains(t, before, `unknown command "namespace" for "dagu"`)
	for _, args := range [][]string{{"namespace"}, {"namespace", "list"}, {"namespace", "create", "ops"}, {"namespace", "delete", "weather"}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Version(), Namespace()}, args...)
		require.EqualError(t, err, beforeErr.Error(), args)
		assert.Equal(t, before, stderr, args)
	}
	for _, args := range [][]string{{"namespace", "--help"}, {"namespace", "create", "--help"}} {
		exitCode = 0
		stdout, stderr, _ := h.runDagu(t, []*cobra.Command{Version(), Namespace()}, args...)
		assert.Equal(t, 1, exitCode, args)
		assert.Equal(t, before, stderr, args)
		assert.Empty(t, stdout, args)
	}

	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(Version(), Namespace())
	assert.NotContains(t, root.UsageString(), namespaceCommandName)
	assert.NoDirExists(t, filepath.Join(h.dags, "namespaces", "ops"))
	assert.DirExists(t, filepath.Join(h.dags, "namespaces", "weather"))
}

func TestNamespaceCommands(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	commands := []*cobra.Command{Namespace()}

	stdout, _, err := h.runDagu(t, commands, "namespace", "create", "ops")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Created namespace ops")
	assert.DirExists(t, filepath.Join(h.dags, "namespaces", "ops"))

	_, _, err = h.runDagu(t, commands, "namespace", "create", "OPS")
	require.ErrorIs(t, err, namespace.ErrNameTaken)

	require.NoError(t, os.RemoveAll(filepath.Join(h.dags, "namespaces", "intraday")))
	stdout, _, err = h.runDagu(t, commands, "namespace", "list")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 5, stdout)
	// The DAG directory, the last column, may hold spaces.
	row := func(line, dir string) []string {
		require.True(t, strings.HasSuffix(line, dir), "%q ends in %q", line, dir)
		return strings.Fields(strings.TrimSuffix(line, dir))
	}
	assert.Equal(t, []string{"NAME", "DISPLAY", "NAME", "STATE", "DAG"}, row(lines[0], "DIRECTORY"))
	assert.Equal(t, []string{"default", "default", "active"}, row(lines[1], h.dags))
	assert.Equal(t, []string{"intraday", "intraday", "missing"}, row(lines[2], filepath.Join(h.dags, "namespaces", "intraday")))
	assert.Equal(t, []string{"ops", "ops", "active"}, row(lines[3], filepath.Join(h.dags, "namespaces", "ops")))
	assert.Equal(t, []string{"weather", "weather", "active"}, row(lines[4], filepath.Join(h.dags, "namespaces", "weather")))

	// A test's stdin is no terminal, so a delete without --yes removes
	// nothing and says how to go on.
	_, _, err = h.runDagu(t, commands, "namespace", "delete", "Weather")
	require.EqualError(t, err, "no terminal to confirm the delete of namespace weather on; pass --yes to delete it")
	assert.DirExists(t, filepath.Join(h.dags, "namespaces", "weather"))

	stdout, _, err = h.runDagu(t, commands, "namespace", "delete", "--yes", "Weather")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Deleted namespace weather")
	assert.NoDirExists(t, filepath.Join(h.dags, "namespaces", "weather"))
	// Fresh commands, so --yes above does not carry over: the default
	// namespace and an unknown one fail at once, with no question.
	_, _, err = h.runDagu(t, []*cobra.Command{Namespace()}, "namespace", "delete", "default")
	require.ErrorIs(t, err, namespace.ErrDefaultNamespace)
	_, _, err = h.runDagu(t, []*cobra.Command{Namespace()}, "namespace", "delete", "nowhere")
	require.EqualError(t, err, `delete namespace nowhere: namespace not found: "nowhere"`)
}

// Deleting a namespace through the CLI audits each service account it
// deletes, as the OS user who ran the command.
func TestNamespaceDeleteAuditsAccounts(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	ctx, err := NewContext(h.command(t, "namespace", ""), nil)
	require.NoError(t, err)
	weather, err := namespaceregistry.New(ctx.Config.Paths.DataDir).Get(ctx, "weather")
	require.NoError(t, err)
	account := &auth.ServiceAccount{
		ID:              "sa-weather",
		Name:            "weather-bot",
		Role:            auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{},
		NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: weather.ID, Role: auth.RoleOperator}},
	}
	require.NoError(t, ctx.serverStores.ServiceAccountStore().Create(ctx, account))

	_, _, err = h.runDagu(t, []*cobra.Command{Namespace()}, "namespace", "delete", "--yes", "weather")
	require.NoError(t, err)

	auditStore, err := ctx.serverStores.AuditStore(0)
	require.NoError(t, err)
	result, err := auditStore.Query(ctx, audit.QueryFilter{Category: audit.CategoryAPIKey})
	require.NoError(t, err)
	require.Len(t, result.Entries, 1)
	entry := result.Entries[0]
	current, err := user.Current()
	require.NoError(t, err)
	assert.Equal(t, "service_account_delete", entry.Action)
	assert.Equal(t, "cli", entry.Source)
	assert.Equal(t, current.Username, entry.Username)
	assert.Contains(t, entry.Details, account.ID)
	assert.Contains(t, entry.Details, account.Name)
}

// Deleting a namespace deletes the sign-ins of agent CLIs that it keeps on
// this host, and leaves those of the other namespaces.
func TestNamespaceDeleteSignsOut(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	ctx, err := NewContext(h.command(t, "namespace", ""), nil)
	require.NoError(t, err)
	weather, err := namespaceregistry.New(ctx.Config.Paths.DataDir).Get(ctx, "weather")
	require.NoError(t, err)
	host := sandboxstep.HostOf(ctx.Config)
	signIn := func(ns storage.Namespace) {
		dir, err := storage.SignInDir(host, ns, "codex")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{}"), 0o600))
	}
	signedIn := func(ns storage.Namespace) bool {
		in, err := storage.SignedIn(host, ns, "codex")
		require.NoError(t, err)
		return in
	}
	defaultNS := storage.Namespace{Name: namespace.DefaultName}
	signIn(storage.NamespaceOf(weather))
	signIn(defaultNS)

	_, _, err = h.runDagu(t, []*cobra.Command{Namespace()}, "namespace", "delete", "--yes", "weather")
	require.NoError(t, err)

	assert.False(t, signedIn(storage.NamespaceOf(weather)))
	assert.True(t, signedIn(defaultNS))
}

// A migrated namespace with no DAG directory is active while a file that runs
// in place as its exists, and missing once that file is gone, even with a
// directory in its place.
func TestNamespaceListInPlaceNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	file := h.file(t, "invoices.yaml")
	real, err := filepath.EvalSymlinks(file)
	require.NoError(t, err)
	_, err = namespaceregistry.New(filepath.Join(h.home, "data")).RegisterMigrated(context.Background(),
		namespace.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{real}})
	require.NoError(t, err)

	state := func() string {
		stdout, _, err := h.runDagu(t, []*cobra.Command{Namespace()}, "namespace", "list")
		require.NoError(t, err)
		for line := range strings.SplitSeq(stdout, "\n") {
			if fields := strings.Fields(line); len(fields) > 2 && fields[0] == "billing" {
				return fields[2]
			}
		}
		require.FailNow(t, "billing is not listed", stdout)
		return ""
	}
	assert.Equal(t, "active", state())
	require.NoError(t, fileutil.Remove(file))
	require.NoError(t, os.Mkdir(file, 0o750))
	assert.Equal(t, "missing", state())
}

// TestStartGivesStepsTheNamespace proves Spec 102 "Steps": each step of a run
// gets DAGU_NAMESPACE set to the run's namespace while namespaces are on, and
// none while they are off. It sets the environment, so it does not run in
// parallel.
func TestStartGivesStepsTheNamespace(t *testing.T) {
	t.Setenv(runenv.EnvKeyNamespace, "")
	out := t.TempDir()
	writeDAG := func(t *testing.T, h namespacesHome, rel string) string {
		t.Helper()
		name := strings.TrimSuffix(filepath.Base(rel), ".yaml")
		target := filepath.ToSlash(filepath.Join(out, name))
		path := filepath.Join(h.dags, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		run := test.ForOS(
			"printf '%s' \"$"+runenv.EnvKeyNamespace+"\" > '"+target+"'",
			"Set-Content -NoNewline -LiteralPath '"+target+"' -Value ([string]$env:"+runenv.EnvKeyNamespace+")",
		)
		require.NoError(t, os.WriteFile(path, []byte("steps:\n  - id: record\n    run: "+strconv.Quote(run)+"\n"), 0o600))
		return filepath.Join(out, name)
	}
	readOut := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(data)
	}

	on := newNamespacesHome(t, true)
	forecast := writeDAG(t, on, "namespaces/weather/forecast.yaml")
	cleanup := writeDAG(t, on, "cleanup.yaml")
	_, stderr, err := on.runDagu(t, []*cobra.Command{Start()}, "start", "--namespace", "weather", "forecast")
	require.NoError(t, err, stderr)
	assert.Equal(t, "weather", readOut(t, forecast))

	// The run, and one of selected steps, logs in the namespace's directory.
	_, stderr, err = on.runDagu(t, []*cobra.Command{Start()}, "start", "--namespace", "weather", "--only", "record", "forecast")
	require.NoError(t, err, stderr)
	assert.Equal(t, "weather", readOut(t, forecast))
	weather, err := NewContext(on.command(t, "status", "weather"), nil)
	require.NoError(t, err)
	runs, err := weather.Persistence.DAGRunRepository.ListStatuses(weather, persis.DAGRunListOptions{})
	require.NoError(t, err)
	require.Len(t, runs, 2)
	for _, run := range runs {
		rel, err := filepath.Rel(weather.namespacePaths().LogDir, run.Log)
		require.NoError(t, err)
		assert.False(t, strings.HasPrefix(rel, ".."), "%s is not under %s", run.Log, weather.namespacePaths().LogDir)
	}

	_, stderr, err = on.runDagu(t, []*cobra.Command{Start()}, "start", "cleanup")
	require.NoError(t, err, stderr)
	assert.Equal(t, "default", readOut(t, cleanup))

	off := newNamespacesHome(t, false)
	cleanup = writeDAG(t, off, "cleanup.yaml")
	_, stderr, err = off.runDagu(t, []*cobra.Command{Start()}, "start", "cleanup")
	require.NoError(t, err, stderr)
	assert.Empty(t, readOut(t, cleanup))
}

// TestStartGivesStepsTheNamespaceWiki proves Spec 102 "Steps": a step gets
// DAG_WIKI_DIR in the wiki of its run's namespace. A namespace that migration
// made from a workspace has its wiki in the workspace's folder of the
// default wiki directory until its own wiki directory exists. A step of
// the default namespace, and any step while namespaces are off, gets the
// directory it got before namespaces, under the folder its workspace label
// names. It sets the environment, so it does not run in parallel.
func TestStartGivesStepsTheNamespaceWiki(t *testing.T) {
	t.Setenv(runenv.EnvKeyNamespace, "")
	out := t.TempDir()
	// writeDAG writes the DAG file rel, after header, whose step records its
	// DAG_WIKI_DIR in the file it returns.
	writeDAG := func(t *testing.T, h namespacesHome, rel, header string) string {
		t.Helper()
		record := filepath.Join(out, strings.TrimSuffix(filepath.Base(rel), ".yaml"))
		target := filepath.ToSlash(record)
		run := test.ForOS(
			"printf '%s' \"$"+runenv.EnvKeyDAGWikiDir+"\" > '"+target+"'",
			"Set-Content -NoNewline -LiteralPath '"+target+"' -Value ([string]$env:"+runenv.EnvKeyDAGWikiDir+")",
		)
		path := filepath.Join(h.dags, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(header+"steps:\n  - run: "+strconv.Quote(run)+"\n"), 0o600))
		return record
	}
	wikiDirOf := func(t *testing.T, h namespacesHome, record string, args ...string) string {
		t.Helper()
		_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, append([]string{"start"}, args...)...)
		require.NoError(t, err, stderr)
		data, err := os.ReadFile(record)
		require.NoError(t, err)
		return string(data)
	}
	paths := func(t *testing.T, h namespacesHome) config.PathsConfig {
		t.Helper()
		ctx, err := NewContext(h.command(t, "status", ""), nil)
		require.NoError(t, err)
		return ctx.Config.Paths
	}
	const labelled = "labels: [workspace=ops]\n"

	on := newNamespacesHome(t, true)
	forecast := writeDAG(t, on, "namespaces/weather/forecast.yaml", "")
	cleanup := writeDAG(t, on, "cleanup.yaml", labelled)
	// Migration leaves the workspace's files in place, with their labels.
	invoices := writeDAG(t, on, "invoices.yaml", "labels: [workspace=billing]\n")
	invoicesFile, err := filepath.EvalSymlinks(filepath.Join(on.dags, "invoices.yaml"))
	require.NoError(t, err)
	_, err = namespaceregistry.New(filepath.Join(on.home, "data")).RegisterMigrated(context.Background(),
		namespace.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoicesFile}})
	require.NoError(t, err)
	onPaths := paths(t, on)
	assert.Equal(t, filepath.Join(onPaths.NamespacesDir, "weather", "wiki", "forecast"),
		wikiDirOf(t, on, forecast, "--namespace", "weather", "forecast"))
	assert.Equal(t, filepath.Join(onPaths.WikiDir, "ops", "cleanup"), wikiDirOf(t, on, cleanup, "cleanup"))
	assert.Equal(t, filepath.Join(onPaths.WikiDir, "billing", "invoices"),
		wikiDirOf(t, on, invoices, "--namespace", "billing", invoicesFile))
	require.NoError(t, os.MkdirAll(filepath.Join(onPaths.NamespacesDir, "billing", "wiki"), 0o750))
	assert.Equal(t, filepath.Join(onPaths.NamespacesDir, "billing", "wiki", "invoices"),
		wikiDirOf(t, on, invoices, "--namespace", "billing", invoicesFile))

	off := newNamespacesHome(t, false)
	cleanup = writeDAG(t, off, "cleanup.yaml", labelled)
	assert.Equal(t, filepath.Join(paths(t, off).WikiDir, "ops", "cleanup"), wikiDirOf(t, off, cleanup, "cleanup"))
}

// A run sent to a worker carries the namespace the command addresses, so the
// coordinator records it there, and that namespace's base config alone. The
// default namespace's runs carry no namespace, as they did before namespaces.
func TestNamespaceDispatch(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	stop := errors.New("stop after dispatch")
	defaultBase := "env:\n  - FROM_DEFAULT_BASE: \"1\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(h.home, "base.yaml"), []byte(defaultBase), 0o600))

	for _, namespaceName := range []string{"weather", "default"} {
		ctx, err := NewContext(h.command(t, "start", namespaceName), nil)
		require.NoError(t, err)
		ctx.Quiet = true
		client := &smtpDispatchClient{err: stop}
		err = dispatchToCoordinatorAndWait(ctx, &ir.DAG{Name: "gpu"}, "run", runOptions{},
			coordinator.InNamespace(client, ctx.dispatchNamespace()))
		require.ErrorIs(t, err, stop)
		require.NotNil(t, client.task)
		want := dispatch.NamespaceScope{}
		if namespaceName != "default" {
			want.ID = ctx.namespace.ID
			require.NotEmpty(t, want.ID)
		}
		assert.Equal(t, want, client.task.Namespace, namespaceName)
		// weather has no base.yaml of its own.
		assert.Equal(t, namespaceName == "default", client.task.BaseConfig == defaultBase, namespaceName)
	}
}

// A retry, a restart, or a start from a past run refreshes SMTP from the
// base config of the run's namespace: base.yaml in a namespace's DAG directory,
// and paths.base_config only in the default namespace.
func TestRestoreRunDAGUsesNamespaceBaseConfig(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	for path, host := range map[string]string{
		filepath.Join(h.home, "base.yaml"):                          "server.example",
		filepath.Join(h.dags, "namespaces", "weather", "base.yaml"): "weather.example",
	} {
		require.NoError(t, os.WriteFile(path, []byte("smtp:\n  host: "+host+"\n"), 0o600))
	}

	for namespaceName, want := range map[string]string{"weather": "weather.example", "": "server.example"} {
		ctx, err := NewContext(h.command(t, "retry", namespaceName), nil)
		require.NoError(t, err)
		dag := &ir.DAG{
			Name:           "forecast",
			YamlData:       []byte("steps:\n  - run: echo ok\n"),
			BaseConfigData: []byte("smtp:\n  host: old.example\n"),
		}
		restored, err := ctx.restoreRunDAG(dag, &ir.DAGRunStatus{})
		require.NoError(t, err)
		require.NotNil(t, restored.SMTP)
		assert.Equal(t, want, restored.SMTP.Host, "namespace %q", namespaceName)
	}
}

// A definition is not deleted while a distributed run of it is active. A
// namespace's own DAG counts the runs its namespace records, also those of its
// library as children of a library run. A library file is shared, so its
// DAG counts the runs of every namespace.
func TestRmDefinitionWithActiveDistributedRun(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	h.file(t, "namespaces/weather/forecast.yaml")
	shared := h.file(t, "library/shared.yaml")
	namespaceID := func(name string) string {
		ctx, err := NewContext(h.command(t, "rm", name), nil)
		require.NoError(t, err)
		require.NotEmpty(t, ctx.namespace.ID)
		return ctx.namespace.ID
	}
	ctx, err := NewContext(h.command(t, "rm", "weather"), nil)
	require.NoError(t, err)
	for dagName, scope := range map[string]dispatch.NamespaceScope{
		"forecast": {ID: namespaceID("weather"), Library: true},
		"shared":   {ID: namespaceID("intraday"), Library: true},
	} {
		require.NoError(t, ctx.Persistence.ActiveDistributedRunStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: dagName + "-attempt",
			DAGRun:     ir.NewDAGRunRef(dagName, dagName+"-run"),
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
			Namespace:  scope,
		}))
	}

	// A bare name finds the library file too, through the repository's
	// library fallback.
	for _, arg := range []string{"forecast", shared, "shared"} {
		_, _, err := h.runDagu(t, []*cobra.Command{Rm()}, "rm", "-d", "-f", "--namespace", "weather", arg)
		assert.ErrorContains(t, err, "active distributed run", arg)
	}
	assert.FileExists(t, shared)
	assert.FileExists(t, filepath.Join(h.dags, "namespaces", "weather", "forecast.yaml"))
}

// A namespace's a2a folder holds the publishing files its Git sync writes, so
// validating the namespace's directory does not read them as DAGs.
func TestNamespaceValidateSkipsPublishingFolder(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	f, err := os.OpenFile(h.config, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString("dag_discovery:\n  recursive: true\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	weather := filepath.Join(h.dags, "namespaces", "weather")
	require.NoError(t, os.MkdirAll(filepath.Join(weather, "a2a"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(weather, "forecast.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(weather, "a2a", "agent.yaml"), []byte("dag: forecast\n"), 0o600))

	// A child that links to a library DAG does not change who owns the
	// directory.
	if err := os.Symlink(h.file(t, "library/shared.yaml"), filepath.Join(weather, "x.yaml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, args := range [][]string{{"validate", "--namespace=weather", weather}, {"validate", weather}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, args...)
		require.NoError(t, err, stderr)
		assert.NotContains(t, stderr, "agent.yaml")
	}
}

// Publishing files in paths.a2a_dir name DAGs of the default namespace, so
// validating them for another namespace still resolves there.
func TestNamespaceValidatePublishingResolvesDefaultDAGs(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	h.write(t, "work.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ok\n")
	h.write(t, "namespaces/weather/work.yaml", "steps:\n  - run: echo ok\n")
	agent := h.write(t, "a2a/agent.yaml", "dag: work\ntext_param: PROMPT\n")

	_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", "--namespace=weather", agent)
	require.NoError(t, err, stderr)
}

// A namespace's a2a folder publishes that namespace's agents, so its files are
// checked as publishing files against the namespace's DAGs, whatever namespace
// the command addresses. One that names a library DAG is invalid.
func TestNamespaceValidatePublishingFolder(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	h.write(t, "work.yaml", "steps:\n  - run: echo ok\n")
	h.write(t, "namespaces/weather/work.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ok\n")
	library, err := filepath.EvalSymlinks(h.file(t, "library/shared.yaml"))
	require.NoError(t, err)
	agent := h.write(t, "namespaces/weather/a2a/agent.yaml", "dag: work\ntext_param: PROMPT\n")
	shared := h.write(t, "namespaces/weather/a2a/shared.yaml", "dag: shared\n")
	validate := func(args ...string) (string, error) {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, append([]string{"validate"}, args...)...)
		return stderr, err
	}

	for _, args := range [][]string{{agent}, {"--namespace=intraday", agent}} {
		stderr, err := validate(args...)
		require.NoError(t, err, stderr)
	}

	stderr, err := validate(filepath.Dir(agent))
	require.Error(t, err)
	assert.Contains(t, stderr, shared+`: dag "shared": `+a2apub.LibraryDAGError(library).Error())
	assert.NotContains(t, stderr, agent+":")
	assert.Contains(t, stderr, "DAGs: 1 valid, 1 invalid")
}

// A namespace's a2a folder may link to a directory outside the DAG roots,
// which the server reads through the link; it is still that namespace's
// publishing folder, also when named by the link's target, as from a
// shell that changed into the folder.
func TestNamespaceValidateLinkedPublishingFolder(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	h.write(t, "namespaces/weather/work.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ok\n")
	target := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(target, "agent.yaml"), []byte("dag: work\ntext_param: PROMPT\n"), 0o600))
	folder := filepath.Join(h.dags, "namespaces", "weather", "a2a")
	if err := os.Symlink(target, folder); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	args := []string{
		folder, folder + string(filepath.Separator), filepath.Join(folder, "agent.yaml"),
		target, filepath.Join(target, "agent.yaml"),
	}
	for _, arg := range args {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", arg)
		require.NoError(t, err, stderr)
	}
}
