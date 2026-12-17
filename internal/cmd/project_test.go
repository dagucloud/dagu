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
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectsHome is a Dagu home whose projects_dir and alt_dags_dir lie in its
// dags directory, with the projects weather and intraday registered.
type projectsHome struct {
	home   string
	config string
	dags   string
}

func newProjectsHome(t *testing.T, switchOn bool) projectsHome {
	t.Helper()
	home := t.TempDir()
	dags := filepath.Join(home, "dags")
	content := "paths:\n" +
		"  dags_dir: " + strconv.Quote(dags) + "\n" +
		"  projects_dir: " + strconv.Quote(filepath.Join(dags, "projects")) + "\n" +
		"  alt_dags_dir: " + strconv.Quote(filepath.Join(dags, "library")) + "\n"
	if switchOn {
		content += "experimental_projects: true\n"
	}
	configPath := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))
	registry := projectregistry.New(filepath.Join(home, "data"))
	for _, name := range []string{"weather", "intraday"} {
		_, err := registry.Create(context.Background(), project.CreateInput{Name: name})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(dags, "projects", name), 0o750))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(dags, "library"), 0o750))
	return projectsHome{home: home, config: configPath, dags: dags}
}

// command returns the command called name with the home's flags set, and
// --project when projectName is set.
func (h projectsHome) command(t *testing.T, name, projectName string) *cobra.Command {
	t.Helper()
	command := &cobra.Command{Use: name}
	initFlags(command)
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", h.home))
	require.NoError(t, command.Flags().Set("config", h.config))
	if projectName != "" {
		require.NoError(t, command.Flags().Set(projectFlag.name, projectName))
	}
	return command
}

func (h projectsHome) file(t *testing.T, rel string) string {
	t.Helper()
	return h.write(t, rel, "steps:\n  - run: echo ok\n")
}

// write writes content to the file at rel in the dags directory.
func (h projectsHome) write(t *testing.T, rel, content string) string {
	t.Helper()
	path := filepath.Join(h.dags, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// TestAddressedProject proves the order of Spec 102 "CLI": --project, then
// DAGU_PROJECT, then the project whose DAG directory holds the current
// directory, then the default project. It sets the environment and the
// working directory, so it does not run in parallel.
func TestAddressedProject(t *testing.T) {
	h := newProjectsHome(t, true)
	weatherDir := filepath.Join(h.dags, "projects", "weather")
	require.NoError(t, os.MkdirAll(filepath.Join(weatherDir, "etl"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(h.dags, "projects", "stray"), 0o750))

	tests := []struct {
		name    string
		flag    string
		env     string
		dir     string
		project string
		dagsDir string
	}{
		{name: "Default", dir: h.home, project: "default", dagsDir: h.dags},
		{name: "Flag", flag: "weather", dir: h.home, project: "weather", dagsDir: weatherDir},
		{name: "FlagAnyCase", flag: "WEATHER", dir: h.home, project: "weather", dagsDir: weatherDir},
		{name: "FlagDefault", flag: "Default", dir: weatherDir, project: "default", dagsDir: h.dags},
		{name: "Env", env: "weather", dir: h.home, project: "weather", dagsDir: weatherDir},
		{name: "FlagBeforeEnv", flag: "intraday", env: "weather", dir: h.home, project: "intraday",
			dagsDir: filepath.Join(h.dags, "projects", "intraday")},
		{name: "EnvBeforeDirectory", env: "intraday", dir: weatherDir, project: "intraday",
			dagsDir: filepath.Join(h.dags, "projects", "intraday")},
		{name: "Directory", dir: filepath.Join(weatherDir, "etl"), project: "weather", dagsDir: weatherDir},
		{name: "UnregisteredDirectory", dir: filepath.Join(h.dags, "projects", "stray"), project: "default", dagsDir: h.dags},
		{name: "DefaultDirectory", dir: h.dags, project: "default", dagsDir: h.dags},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(runenv.EnvKeyProject, tt.env)
			t.Chdir(tt.dir)

			ctx, err := NewContext(h.command(t, "status", tt.flag), nil)
			require.NoError(t, err)
			assert.Equal(t, tt.project, ctx.project.Name)
			assert.Equal(t, tt.project, ctx.DAGRunMgr.Project())
			assert.Equal(t, tt.dagsDir, ctx.projectPaths().DAGsDir)
		})
	}

	// The error names where the name came from and how to see the projects.
	t.Run("Unknown", func(t *testing.T) {
		for _, tt := range []struct{ flag, env, source string }{
			{flag: "nowhere", source: "--project"},
			{env: "nowhere", source: "DAGU_PROJECT"},
		} {
			t.Setenv(runenv.EnvKeyProject, tt.env)
			_, err := NewContext(h.command(t, "status", tt.flag), nil)
			require.ErrorContains(t, err,
				`project "nowhere" does not exist; `+tt.source+` names it. Run "dagu project list" to see the projects`)
		}
	})
}

// TestPsEveryProject proves that dagu ps covers the host while projects are
// on: the runs of every project and of the library DAGs that run in each,
// whatever the current directory. --project or DAGU_PROJECT narrows it to
// one project. It sets the environment and the working directory, so it
// does not run in parallel.
func TestPsEveryProject(t *testing.T) {
	h := newProjectsHome(t, true)
	t.Setenv(runenv.EnvKeyProject, "")
	acquire := func(projectName string, library bool, dagName string) {
		t.Helper()
		c, err := NewContext(h.command(t, "ps", projectName), nil)
		require.NoError(t, err)
		procs := c.projectStores.ProcRepository
		if library {
			_, procs = c.projectStores.LibraryRuns()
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

	t.Chdir(filepath.Join(h.dags, "projects", "weather"))
	all := ps()
	assert.Regexp(t, `(?m)^PROJECT +DAG +RUN_ID `, all)
	assert.Regexp(t, `(?m)^default +cleanup +cleanup-run `, all)
	assert.Regexp(t, `(?m)^weather +forecast +forecast-run `, all)
	assert.Regexp(t, `(?m)^intraday +score \(library\) +score-run `, all)

	var listed []struct {
		Project string `json:"project"`
		Library bool   `json:"library"`
		Name    string `json:"name"`
	}
	require.NoError(t, json.Unmarshal([]byte(ps("--format", "json")), &listed))
	var rows []string
	for _, l := range listed {
		rows = append(rows, l.Project+"/"+l.Name+"/"+strconv.FormatBool(l.Library))
	}
	assert.ElementsMatch(t, []string{"default/cleanup/false", "intraday/score/true", "weather/forecast/false"}, rows)

	weather := ps("--project", "weather")
	assert.Contains(t, weather, "forecast-run")
	assert.NotContains(t, weather, "score-run")
	assert.NotContains(t, weather, "cleanup-run")
	t.Setenv(runenv.EnvKeyProject, "intraday")
	intraday := ps()
	assert.Contains(t, intraday, "score-run")
	assert.NotContains(t, intraday, "forecast-run")
	t.Setenv(runenv.EnvKeyProject, "")
	assert.Equal(t, "No running processes in project weather\n", ps("--project", "weather", "--dag", "nowhere"))
}

// TestProjectsOff proves the dark rule: with projects off, --project is the
// unknown flag it was, DAGU_PROJECT and the current directory change
// nothing, and runs bind to no project.
func TestProjectsOff(t *testing.T) {
	h := newProjectsHome(t, false)
	t.Setenv(runenv.EnvKeyProject, "nowhere")
	t.Chdir(filepath.Join(h.dags, "projects", "weather"))

	_, err := NewContext(h.command(t, "status", "weather"), nil)
	require.ErrorIs(t, err, errProjectFlagUnknown)
	assert.EqualError(t, err, "unknown flag: --project")

	ctx, err := NewContext(h.command(t, "status", ""), nil)
	require.NoError(t, err)
	assert.Empty(t, ctx.DAGRunMgr.Project())
	assert.Equal(t, h.dags, ctx.projectPaths().DAGsDir)
	require.NoError(t, ctx.checkDAGFile([]string{h.file(t, "projects/weather/forecast.yaml")}))

	// A child that a parent started while projects were on still names the
	// default project.
	ctx, err = NewContext(h.command(t, "status", "default"), nil)
	require.NoError(t, err)
	assert.Empty(t, ctx.DAGRunMgr.Project())

	// Each command keeps its own handling of a flag error.
	_, _, err = h.runDagu(t, []*cobra.Command{Test()}, "test", "--project", "weather")
	var exit *exitStatusError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, testExitInvalid, exit.ExitStatus())
}

// TestProjectCommandsAddressNoProject proves that DAGU_PROJECT naming a
// project not created yet does not keep dagu project from creating it. It
// sets the environment, so it does not run in parallel.
func TestProjectCommandsAddressNoProject(t *testing.T) {
	h := newProjectsHome(t, true)
	t.Setenv(runenv.EnvKeyProject, "ops")

	for _, args := range [][]string{{"project", "create", "ops"}, {"project", "list"}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Project()}, args...)
		require.NoError(t, err, "%v: %s", args, stderr)
	}
	stdout, _, err := h.runDagu(t, []*cobra.Command{Project()}, "project", "--help")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Create, list, and delete projects")
}

// TestProjectEnqueue proves that a run queued in a project other than the
// default one waits in that project's queue and not in the default one's.
func TestProjectEnqueue(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	h.file(t, "projects/weather/forecast.yaml")

	_, _, err := h.runDagu(t, []*cobra.Command{Enqueue()}, "enqueue", "--project", "weather", "forecast")
	require.NoError(t, err)
	for project, want := range map[string]int{"weather": 1, "default": 0} {
		ctx, err := NewContext(h.command(t, "enqueue", project), nil)
		require.NoError(t, err)
		items, err := ctx.Persistence.QueueStore.All(ctx)
		require.NoError(t, err)
		assert.Len(t, items, want, project)
	}
}

func TestProjectFlagHidden(t *testing.T) {
	t.Parallel()

	for _, command := range []*cobra.Command{Start(), Status(), Test(), Validate(), Server()} {
		flag := command.Flags().Lookup(projectFlag.name)
		require.NotNil(t, flag, command.Name())
		assert.True(t, flag.Hidden, command.Name())
		assert.NotContains(t, command.UsageString(), "--"+projectFlag.name, command.Name())
	}
}

func TestProjectFlagRefusedByServices(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)

	for _, name := range []string{"server", "scheduler", "coordinator", "start-all", "worker"} {
		_, err := NewContext(h.command(t, name, "weather"), nil)
		require.ErrorContains(t, err, "serves every project", name)
	}
}

// TestCheckDAGFile proves Spec 102 criterion 50: a DAG file of another
// project is refused, and the error names its project. A file in the
// library or in no project's DAG directory runs in the addressed project.
func TestCheckDAGFile(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	ctx, err := NewContext(h.command(t, "start", "weather"), nil)
	require.NoError(t, err)

	for _, rel := range []string{"projects/weather/forecast.yaml", "library/abc.yaml", "projects/stray/x.yaml"} {
		require.NoError(t, ctx.checkDAGFile([]string{h.file(t, rel)}), rel)
	}
	outside := filepath.Join(h.home, "elsewhere.yaml")
	require.NoError(t, os.WriteFile(outside, []byte("steps: []\n"), 0o600))
	require.NoError(t, ctx.checkDAGFile([]string{outside}))
	require.NoError(t, ctx.checkDAGFile([]string{"forecast"}), "a name resolves in the project")

	for rel, owner := range map[string]string{"cleanup.yaml": "default", "projects/intraday/auction.yaml": "intraday"} {
		err := ctx.checkDAGFile([]string{h.file(t, rel)})
		require.ErrorContains(t, err, "belongs to project "+owner+", not to project weather", rel)
	}
	// A name is checked at the file the loader finds for it.
	err = ctx.checkDAGFile([]string{filepath.Join("..", "intraday", "auction")})
	require.ErrorContains(t, err, "belongs to project intraday")

	// A project's DAG directory that links out of paths.projects_dir still
	// holds its files.
	checkout := filepath.Join(h.home, "checkout")
	require.NoError(t, os.MkdirAll(checkout, 0o750))
	if err := os.Symlink(checkout, filepath.Join(h.dags, "projects", "linked")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	_, err = projectregistry.New(filepath.Join(h.home, "data")).Create(context.Background(), project.CreateInput{Name: "linked"})
	require.NoError(t, err)
	linked := filepath.Join(checkout, "job.yaml")
	require.NoError(t, os.WriteFile(linked, []byte("steps: []\n"), 0o600))
	require.ErrorContains(t, ctx.checkDAGFile([]string{linked}), "belongs to project linked")

	ctx.Command = &cobra.Command{Use: "secret"}
	require.NoError(t, ctx.checkDAGFile([]string{h.file(t, "cleanup.yaml")}), "only a DAG argument is checked")
}

// blockedDAG writes the default project's DAG file name.yaml, labelled with
// a workspace that does not exist, and blocks it.
func (h projectsHome) blockedDAG(t *testing.T, name string) string {
	t.Helper()
	path := h.labelledDAG(t, name)
	h.block(t, path)
	return path
}

// labelledDAG writes the default project's DAG file name.yaml, labelled
// with a workspace that does not exist, once the install has migrated.
func (h projectsHome) labelledDAG(t *testing.T, name string) string {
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
func (h projectsHome) block(t *testing.T, paths ...string) {
	t.Helper()
	blocked := make(map[string]string, len(paths))
	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		blocked[resolved] = "workspace=nowhere"
	}
	registry := projectregistry.New(filepath.Join(h.home, "data"))
	require.NoError(t, registry.RecordUnsettled(context.Background(), blocked, nil))
}

// A command that loads the DAG its argument names, to run, plan, or stop
// it, refuses a blocked file by name and by path, and the error names the
// label.
func TestProjectBlockedDAGArgument(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	path := h.blockedDAG(t, "typo")

	for _, args := range [][]string{
		{"start", "typo"}, {"start", path}, {"enqueue", "typo"}, {"dry", "typo"}, {"restart", "typo"},
		{"stop", "typo"}, {"backfill", "start", "typo"}, {"calendar", "fires", "typo"},
	} {
		commands := []*cobra.Command{Start(), Enqueue(), Dry(), Restart(), Stop(), Backfill(), Calendar()}
		_, _, err := h.runDagu(t, commands, args...)
		require.ErrorContains(t, err, `workspace label "workspace=nowhere"`, args)
	}

	// A label that names a project made from a v2 workspace blocks the
	// file too, and the error names that project.
	_, err := projectregistry.New(filepath.Join(h.home, "data")).RegisterMigrated(context.Background(),
		project.CreateInput{Name: "payments", MigratedFrom: "payments"})
	require.NoError(t, err)
	pay := filepath.Join(h.dags, "pay.yaml")
	require.NoError(t, os.WriteFile(pay, []byte("labels:\n  - workspace: payments\nsteps:\n  - run: echo ok\n"), 0o600))
	for _, args := range [][]string{{"start", "pay"}, {"start", pay}} {
		_, _, err := h.runDagu(t, []*cobra.Command{Start()}, args...)
		require.ErrorContains(t, err, `its workspace label names project "payments"`, args)
	}
}

// A command that acts on a stored run, as a start from a past run or
// status, reaches the runs of a blocked file by its name or its path, of
// which it reads only the DAG name.
func TestProjectBlockedDAGReplay(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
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
func TestProjectBlockedDAGFiles(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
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

// TestProjectTestFiles proves Spec 102 criterion 47: dagu test with no
// argument selects the addressed project's test files and no other
// project's, and a test file given by path runs in its own project.
func TestProjectTestFiles(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	own := h.file(t, "ops/cleanup.test.yaml")
	weather := h.file(t, "projects/weather/forecast.test.yaml")
	h.file(t, "library/abc.test.yaml")

	selected := func(projectName string) []string {
		ctx, err := NewContext(h.command(t, "test", projectName), nil)
		require.NoError(t, err)
		selection, err := selectTestFiles(ctx, ctx.projectPaths().DAGsDir, nil)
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
	fileCtx, err := ctx.inProjectOf(weather)
	require.NoError(t, err)
	assert.Equal(t, "weather", fileCtx.project.Name)
	assert.Equal(t, "weather", fileCtx.DAGRunMgr.Project())
	assert.Equal(t, "default", ctx.project.Name, "the addressed project stays as it was")
}

// A DAG name that the addressed project lacks fails every command that
// resolves it, naming the other projects that have a DAG of that name, as
// the API's 404 does, and the --project to use. A library DAG's name says
// to give its file. A name nothing has fails as it did.
func TestProjectDAGNameElsewhere(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	h.file(t, "projects/weather/forecast.yaml")
	h.file(t, "projects/weather/report.yaml")
	h.file(t, "projects/intraday/report.yaml")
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
			"DAG forecast not found in project default; projects with a DAG of that name: weather. "+
				"Run the command with --project weather", command)
	}
	assert.ErrorContains(t, run("start", "report"),
		"DAG report not found in project default; projects with a DAG of that name: intraday, weather. "+
			"Run the command with --project <name>")
	// A name resolves as a command resolves it in the addressed project, so
	// each project named would run it.
	h.file(t, "projects/weather/daily.yml")
	h.file(t, "projects/weather/README")
	assert.ErrorContains(t, run("start", "score"),
		"DAG score not found in project default; the library has one, which a command reaches by its file: "+score)
	assert.ErrorContains(t, run("start", "--project", "weather", "score"),
		"DAG score not found in project weather; the library has one")
	// Another project's base config is no DAG of its name.
	h.file(t, "projects/weather/base.yaml")
	for _, name := range []string{"nowhere", "base", "daily", "README"} {
		err := run("start", name)
		assert.NotContains(t, err.Error(), "not found in project", name)
		assert.ErrorContains(t, err, name+".yaml")
	}
}

// dagu validate reports a dag.run target given by the path of another
// project's file, with the error the run fails with, for a file given
// alone and for the files a directory selects. The path is looked up as
// the run looks it up. A target by name, which the project may yet have,
// and a path to nothing stay unreported, as before.
func TestValidateChildInOtherProject(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	forecast := h.file(t, "projects/weather/forecast.yaml")
	h.file(t, "projects/weather/README")
	dir := filepath.Join(h.dags, "projects", "intraday")
	caller := func(name, target string) string {
		path := filepath.Join(dir, name+".yaml")
		content := "steps:\n  - id: call\n    action: dag.run\n    with:\n      dag: " + strconv.Quote(target) + "\n"
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	byPath := caller("by-path", forecast)
	// A path without its .yml extension reaches the file as the run does.
	hourly := strings.TrimSuffix(h.file(t, "projects/weather/hourly.yml"), ".yml")
	byPathYML := caller("by-path-yml", hourly)
	// A relative path also resolves from the caller's project directory.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nested"), 0o750))
	nested := caller("nested/relative", "../weather/forecast.yaml")
	quiet := []string{
		caller("by-name", "forecast"),
		caller("missing", "../weather/nowhere.yaml"),
		// The run looks a path up with .yaml or .yml only.
		caller("plain-file", "../weather/README"),
	}
	validate := func(target string) (string, error) {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", "--project=intraday", target)
		return stderr, err
	}
	pathErr := `belongs to project "weather"; project "intraday" runs only its own DAGs and library DAGs`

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

// A directory argument that reaches another project's DAG directory leaves
// out that project's base.yaml, which is its base config and no DAG, as it
// leaves out the base config of the addressed project. Each DAG there loads
// with that base config, so a step type it defines resolves.
func TestProjectBaseConfigNotSelected(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	intraday := filepath.Join(h.dags, "projects", "intraday")
	forecast := filepath.Join(intraday, "forecast.yaml")
	require.NoError(t, os.WriteFile(forecast, []byte("steps:\n  - type: greet\n"), 0o600))
	baseConfig := "step_types:\n  greet:\n    type: command\n    input_schema:\n      type: object\n" +
		"    template:\n      exec:\n        command: /bin/echo\n"
	require.NoError(t, os.WriteFile(filepath.Join(intraday, "base.yaml"), []byte(baseConfig), 0o600))

	// The one warning is the deprecated type: of the step, and no summary
	// follows, since base.yaml is not selected.
	_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", "--project=weather", intraday)
	require.NoError(t, err)
	assert.Equal(t, "WARN   "+forecast+`: Step "1": type is deprecated. Use action.`+"\n", stderr)

	stdout, _, err := h.runDagu(t, []*cobra.Command{Test()}, "test", "--project=weather", "--format=json", intraday)
	require.NoError(t, err)
	var report struct {
		UntestedDAGs []string `json:"untested_dags"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	assert.Equal(t, []string{testReportPath(forecast)}, report.UntestedDAGs)
}

// runDagu runs args with the home's flags on a root that holds commands.
func (h projectsHome) runDagu(t *testing.T, commands []*cobra.Command, args ...string) (stdout, stderr string, err error) {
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

// TestProjectCommandOff proves the dark rule for dagu project: with projects
// off, the root help does not list it, and running it prints what an
// unknown command prints.
// It replaces how help ends the process, so it does not run in parallel.
func TestProjectCommandOff(t *testing.T) {
	h := newProjectsHome(t, false)
	exitCode := 0
	exitProjectHelp = func(code int) { exitCode = code }
	t.Cleanup(func() { exitProjectHelp = os.Exit })

	_, before, beforeErr := h.runDagu(t, []*cobra.Command{Version()}, "project", "list")
	require.Error(t, beforeErr)
	require.Contains(t, before, `unknown command "project" for "dagu"`)
	for _, args := range [][]string{{"project"}, {"project", "list"}, {"project", "create", "ops"}, {"project", "delete", "weather"}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Version(), Project()}, args...)
		require.EqualError(t, err, beforeErr.Error(), args)
		assert.Equal(t, before, stderr, args)
	}
	for _, args := range [][]string{{"project", "--help"}, {"project", "create", "--help"}} {
		exitCode = 0
		stdout, stderr, _ := h.runDagu(t, []*cobra.Command{Version(), Project()}, args...)
		assert.Equal(t, 1, exitCode, args)
		assert.Equal(t, before, stderr, args)
		assert.Empty(t, stdout, args)
	}

	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(Version(), Project())
	assert.NotContains(t, root.UsageString(), projectCommandName)
	assert.NoDirExists(t, filepath.Join(h.dags, "projects", "ops"))
	assert.DirExists(t, filepath.Join(h.dags, "projects", "weather"))
}

func TestProjectCommands(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	commands := []*cobra.Command{Project()}

	stdout, _, err := h.runDagu(t, commands, "project", "create", "ops")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Created project ops")
	assert.DirExists(t, filepath.Join(h.dags, "projects", "ops"))

	_, _, err = h.runDagu(t, commands, "project", "create", "OPS")
	require.ErrorIs(t, err, project.ErrNameTaken)

	require.NoError(t, os.RemoveAll(filepath.Join(h.dags, "projects", "intraday")))
	stdout, _, err = h.runDagu(t, commands, "project", "list")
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
	assert.Equal(t, []string{"intraday", "intraday", "missing"}, row(lines[2], filepath.Join(h.dags, "projects", "intraday")))
	assert.Equal(t, []string{"ops", "ops", "active"}, row(lines[3], filepath.Join(h.dags, "projects", "ops")))
	assert.Equal(t, []string{"weather", "weather", "active"}, row(lines[4], filepath.Join(h.dags, "projects", "weather")))

	// A test's stdin is no terminal, so a delete without --yes removes
	// nothing and says how to go on.
	_, _, err = h.runDagu(t, commands, "project", "delete", "Weather")
	require.EqualError(t, err, "no terminal to confirm the delete of project weather on; pass --yes to delete it")
	assert.DirExists(t, filepath.Join(h.dags, "projects", "weather"))

	stdout, _, err = h.runDagu(t, commands, "project", "delete", "--yes", "Weather")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Deleted project weather")
	assert.NoDirExists(t, filepath.Join(h.dags, "projects", "weather"))
	// Fresh commands, so --yes above does not carry over: the default
	// project and an unknown one fail at once, with no question.
	_, _, err = h.runDagu(t, []*cobra.Command{Project()}, "project", "delete", "default")
	require.ErrorIs(t, err, project.ErrDefaultProject)
	_, _, err = h.runDagu(t, []*cobra.Command{Project()}, "project", "delete", "nowhere")
	require.EqualError(t, err, `delete project nowhere: project not found: "nowhere"`)
}

// Deleting a project through the CLI audits each service account it
// deletes, as the OS user who ran the command.
func TestProjectDeleteAuditsAccounts(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	ctx, err := NewContext(h.command(t, "project", ""), nil)
	require.NoError(t, err)
	weather, err := projectregistry.New(ctx.Config.Paths.DataDir).Get(ctx, "weather")
	require.NoError(t, err)
	account := &auth.ServiceAccount{
		ID:              "sa-weather",
		Name:            "weather-bot",
		Role:            auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{},
		ProjectGrants:   []auth.ProjectGrant{{ProjectID: weather.ID, Role: auth.RoleOperator}},
	}
	require.NoError(t, ctx.serverStores.ServiceAccountStore().Create(ctx, account))

	_, _, err = h.runDagu(t, []*cobra.Command{Project()}, "project", "delete", "--yes", "weather")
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

// A migrated project with no DAG directory is active while a file that runs
// in place as its exists, and missing once that file is gone, even with a
// directory in its place.
func TestProjectListInPlaceProject(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	file := h.file(t, "invoices.yaml")
	real, err := filepath.EvalSymlinks(file)
	require.NoError(t, err)
	_, err = projectregistry.New(filepath.Join(h.home, "data")).RegisterMigrated(context.Background(),
		project.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{real}})
	require.NoError(t, err)

	state := func() string {
		stdout, _, err := h.runDagu(t, []*cobra.Command{Project()}, "project", "list")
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

// TestStartGivesStepsTheProject proves Spec 102 "Steps": each step of a run
// gets DAGU_PROJECT set to the run's project while projects are on, and
// none while they are off. It sets the environment, so it does not run in
// parallel.
func TestStartGivesStepsTheProject(t *testing.T) {
	t.Setenv(runenv.EnvKeyProject, "")
	out := t.TempDir()
	writeDAG := func(t *testing.T, h projectsHome, rel string) string {
		t.Helper()
		name := strings.TrimSuffix(filepath.Base(rel), ".yaml")
		target := filepath.ToSlash(filepath.Join(out, name))
		path := filepath.Join(h.dags, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		run := test.ForOS(
			"printf '%s' \"$"+runenv.EnvKeyProject+"\" > '"+target+"'",
			"Set-Content -NoNewline -LiteralPath '"+target+"' -Value ([string]$env:"+runenv.EnvKeyProject+")",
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

	on := newProjectsHome(t, true)
	forecast := writeDAG(t, on, "projects/weather/forecast.yaml")
	cleanup := writeDAG(t, on, "cleanup.yaml")
	_, stderr, err := on.runDagu(t, []*cobra.Command{Start()}, "start", "--project", "weather", "forecast")
	require.NoError(t, err, stderr)
	assert.Equal(t, "weather", readOut(t, forecast))

	// The run, and one of selected steps, logs in the project's directory.
	_, stderr, err = on.runDagu(t, []*cobra.Command{Start()}, "start", "--project", "weather", "--only", "record", "forecast")
	require.NoError(t, err, stderr)
	assert.Equal(t, "weather", readOut(t, forecast))
	weather, err := NewContext(on.command(t, "status", "weather"), nil)
	require.NoError(t, err)
	runs, err := weather.Persistence.DAGRunRepository.ListStatuses(weather, persis.DAGRunListOptions{})
	require.NoError(t, err)
	require.Len(t, runs, 2)
	for _, run := range runs {
		rel, err := filepath.Rel(weather.projectPaths().LogDir, run.Log)
		require.NoError(t, err)
		assert.False(t, strings.HasPrefix(rel, ".."), "%s is not under %s", run.Log, weather.projectPaths().LogDir)
	}

	_, stderr, err = on.runDagu(t, []*cobra.Command{Start()}, "start", "cleanup")
	require.NoError(t, err, stderr)
	assert.Equal(t, "default", readOut(t, cleanup))

	off := newProjectsHome(t, false)
	cleanup = writeDAG(t, off, "cleanup.yaml")
	_, stderr, err = off.runDagu(t, []*cobra.Command{Start()}, "start", "cleanup")
	require.NoError(t, err, stderr)
	assert.Empty(t, readOut(t, cleanup))
}

// TestStartGivesStepsTheProjectWiki proves Spec 102 "Steps": a step gets
// DAG_WIKI_DIR in the wiki of its run's project. A project that migration
// made from a workspace has its wiki in the workspace's folder of the
// default wiki directory until its own wiki directory exists. A step of
// the default project, and any step while projects are off, gets the
// directory it got before projects, under the folder its workspace label
// names. It sets the environment, so it does not run in parallel.
func TestStartGivesStepsTheProjectWiki(t *testing.T) {
	t.Setenv(runenv.EnvKeyProject, "")
	out := t.TempDir()
	// writeDAG writes the DAG file rel, after header, whose step records its
	// DAG_WIKI_DIR in the file it returns.
	writeDAG := func(t *testing.T, h projectsHome, rel, header string) string {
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
	wikiDirOf := func(t *testing.T, h projectsHome, record string, args ...string) string {
		t.Helper()
		_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, append([]string{"start"}, args...)...)
		require.NoError(t, err, stderr)
		data, err := os.ReadFile(record)
		require.NoError(t, err)
		return string(data)
	}
	paths := func(t *testing.T, h projectsHome) config.PathsConfig {
		t.Helper()
		ctx, err := NewContext(h.command(t, "status", ""), nil)
		require.NoError(t, err)
		return ctx.Config.Paths
	}
	const labelled = "labels: [workspace=ops]\n"

	on := newProjectsHome(t, true)
	forecast := writeDAG(t, on, "projects/weather/forecast.yaml", "")
	cleanup := writeDAG(t, on, "cleanup.yaml", labelled)
	// Migration leaves the workspace's files in place, with their labels.
	invoices := writeDAG(t, on, "invoices.yaml", "labels: [workspace=billing]\n")
	invoicesFile, err := filepath.EvalSymlinks(filepath.Join(on.dags, "invoices.yaml"))
	require.NoError(t, err)
	_, err = projectregistry.New(filepath.Join(on.home, "data")).RegisterMigrated(context.Background(),
		project.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoicesFile}})
	require.NoError(t, err)
	onPaths := paths(t, on)
	assert.Equal(t, filepath.Join(onPaths.ProjectsDir, "weather", "wiki", "forecast"),
		wikiDirOf(t, on, forecast, "--project", "weather", "forecast"))
	assert.Equal(t, filepath.Join(onPaths.WikiDir, "ops", "cleanup"), wikiDirOf(t, on, cleanup, "cleanup"))
	assert.Equal(t, filepath.Join(onPaths.WikiDir, "billing", "invoices"),
		wikiDirOf(t, on, invoices, "--project", "billing", invoicesFile))
	require.NoError(t, os.MkdirAll(filepath.Join(onPaths.ProjectsDir, "billing", "wiki"), 0o750))
	assert.Equal(t, filepath.Join(onPaths.ProjectsDir, "billing", "wiki", "invoices"),
		wikiDirOf(t, on, invoices, "--project", "billing", invoicesFile))

	off := newProjectsHome(t, false)
	cleanup = writeDAG(t, off, "cleanup.yaml", labelled)
	assert.Equal(t, filepath.Join(paths(t, off).WikiDir, "ops", "cleanup"), wikiDirOf(t, off, cleanup, "cleanup"))
}

// A run sent to a worker carries the project the command addresses, so the
// coordinator records it there, and that project's base config alone. The
// default project's runs carry no project, as they did before projects.
func TestProjectDispatch(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	stop := errors.New("stop after dispatch")
	defaultBase := "env:\n  - FROM_DEFAULT_BASE: \"1\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(h.home, "base.yaml"), []byte(defaultBase), 0o600))

	for _, projectName := range []string{"weather", "default"} {
		ctx, err := NewContext(h.command(t, "start", projectName), nil)
		require.NoError(t, err)
		ctx.Quiet = true
		client := &smtpDispatchClient{err: stop}
		err = dispatchToCoordinatorAndWait(ctx, &ir.DAG{Name: "gpu"}, "run", runOptions{},
			coordinator.InProject(client, ctx.dispatchProject()))
		require.ErrorIs(t, err, stop)
		require.NotNil(t, client.task)
		want := dispatch.ProjectScope{}
		if projectName != "default" {
			want.ID = ctx.project.ID
			require.NotEmpty(t, want.ID)
		}
		assert.Equal(t, want, client.task.Project, projectName)
		// weather has no base.yaml of its own.
		assert.Equal(t, projectName == "default", client.task.BaseConfig == defaultBase, projectName)
	}
}

// A retry, a restart, or a start from a past run refreshes SMTP from the
// base config of the run's project: base.yaml in a project's DAG directory,
// and paths.base_config only in the default project.
func TestRestoreRunDAGUsesProjectBaseConfig(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	for path, host := range map[string]string{
		filepath.Join(h.home, "base.yaml"):                        "server.example",
		filepath.Join(h.dags, "projects", "weather", "base.yaml"): "weather.example",
	} {
		require.NoError(t, os.WriteFile(path, []byte("smtp:\n  host: "+host+"\n"), 0o600))
	}

	for projectName, want := range map[string]string{"weather": "weather.example", "": "server.example"} {
		ctx, err := NewContext(h.command(t, "retry", projectName), nil)
		require.NoError(t, err)
		dag := &ir.DAG{
			Name:           "forecast",
			YamlData:       []byte("steps:\n  - run: echo ok\n"),
			BaseConfigData: []byte("smtp:\n  host: old.example\n"),
		}
		restored, err := ctx.restoreRunDAG(dag, &ir.DAGRunStatus{})
		require.NoError(t, err)
		require.NotNil(t, restored.SMTP)
		assert.Equal(t, want, restored.SMTP.Host, "project %q", projectName)
	}
}

// A definition is not deleted while a distributed run of it is active. A
// project's own DAG counts the runs its project records, also those of its
// library as children of a library run. A library file is shared, so its
// DAG counts the runs of every project.
func TestRmDefinitionWithActiveDistributedRun(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	h.file(t, "projects/weather/forecast.yaml")
	shared := h.file(t, "library/shared.yaml")
	projectID := func(name string) string {
		ctx, err := NewContext(h.command(t, "rm", name), nil)
		require.NoError(t, err)
		require.NotEmpty(t, ctx.project.ID)
		return ctx.project.ID
	}
	ctx, err := NewContext(h.command(t, "rm", "weather"), nil)
	require.NoError(t, err)
	for dagName, scope := range map[string]dispatch.ProjectScope{
		"forecast": {ID: projectID("weather"), Library: true},
		"shared":   {ID: projectID("intraday"), Library: true},
	} {
		require.NoError(t, ctx.Persistence.ActiveDistributedRunStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: dagName + "-attempt",
			DAGRun:     ir.NewDAGRunRef(dagName, dagName+"-run"),
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
			Project:    scope,
		}))
	}

	// A bare name finds the library file too, through the repository's
	// library fallback.
	for _, arg := range []string{"forecast", shared, "shared"} {
		_, _, err := h.runDagu(t, []*cobra.Command{Rm()}, "rm", "-d", "-f", "--project", "weather", arg)
		assert.ErrorContains(t, err, "active distributed run", arg)
	}
	assert.FileExists(t, shared)
	assert.FileExists(t, filepath.Join(h.dags, "projects", "weather", "forecast.yaml"))
}

// A project's a2a folder holds the publishing files its Git sync writes, so
// validating the project's directory does not read them as DAGs.
func TestProjectValidateSkipsPublishingFolder(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	f, err := os.OpenFile(h.config, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString("dag_discovery:\n  recursive: true\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	weather := filepath.Join(h.dags, "projects", "weather")
	require.NoError(t, os.MkdirAll(filepath.Join(weather, "a2a"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(weather, "forecast.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(weather, "a2a", "agent.yaml"), []byte("dag: forecast\n"), 0o600))

	// A child that links to a library DAG does not change who owns the
	// directory.
	if err := os.Symlink(h.file(t, "library/shared.yaml"), filepath.Join(weather, "x.yaml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, args := range [][]string{{"validate", "--project=weather", weather}, {"validate", weather}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, args...)
		require.NoError(t, err, stderr)
		assert.NotContains(t, stderr, "agent.yaml")
	}
}

// Publishing files in paths.a2a_dir name DAGs of the default project, so
// validating them for another project still resolves there.
func TestProjectValidatePublishingResolvesDefaultDAGs(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	h.write(t, "work.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ok\n")
	h.write(t, "projects/weather/work.yaml", "steps:\n  - run: echo ok\n")
	agent := h.write(t, "a2a/agent.yaml", "dag: work\ntext_param: PROMPT\n")

	_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, "validate", "--project=weather", agent)
	require.NoError(t, err, stderr)
}

// A project's a2a folder publishes that project's agents, so its files are
// checked as publishing files against the project's DAGs, whatever project
// the command addresses. One that names a library DAG is invalid.
func TestProjectValidatePublishingFolder(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	h.write(t, "work.yaml", "steps:\n  - run: echo ok\n")
	h.write(t, "projects/weather/work.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ok\n")
	library, err := filepath.EvalSymlinks(h.file(t, "library/shared.yaml"))
	require.NoError(t, err)
	agent := h.write(t, "projects/weather/a2a/agent.yaml", "dag: work\ntext_param: PROMPT\n")
	shared := h.write(t, "projects/weather/a2a/shared.yaml", "dag: shared\n")
	validate := func(args ...string) (string, error) {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Validate()}, append([]string{"validate"}, args...)...)
		return stderr, err
	}

	for _, args := range [][]string{{agent}, {"--project=intraday", agent}} {
		stderr, err := validate(args...)
		require.NoError(t, err, stderr)
	}

	stderr, err := validate(filepath.Dir(agent))
	require.Error(t, err)
	assert.Contains(t, stderr, shared+`: dag "shared": `+a2apub.LibraryDAGError(library).Error())
	assert.NotContains(t, stderr, agent+":")
	assert.Contains(t, stderr, "DAGs: 1 valid, 1 invalid")
}

// A project's a2a folder may link to a directory outside the DAG roots,
// which the server reads through the link; it is still that project's
// publishing folder, also when named by the link's target, as from a
// shell that changed into the folder.
func TestProjectValidateLinkedPublishingFolder(t *testing.T) {
	t.Parallel()
	h := newProjectsHome(t, true)
	h.write(t, "projects/weather/work.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ok\n")
	target := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(target, "agent.yaml"), []byte("dag: work\ntext_param: PROMPT\n"), 0o600))
	folder := filepath.Join(h.dags, "projects", "weather", "a2a")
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
