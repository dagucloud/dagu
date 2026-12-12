// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/spf13/cobra"
)

// projectFlag addresses a project. It stays hidden while projects are
// experimental.
var projectFlag = commandLineFlag{
	name:   "project",
	usage:  "Project to address (default: $DAGU_PROJECT, else the project of the current directory, else default)",
	hidden: true,
}

// errProjectFlagUnknown is how a command refuses --project while projects
// are off, as it did before the flag existed.
var errProjectFlagUnknown = errors.New("unknown flag: --project")

// checkProjectFlag refuses --project for a command that serves every
// project or that runs on a worker. While projects are off, it accepts only
// the default project, which a parent started while projects were on still
// names, and refuses any other as the unknown flag it was.
func checkProjectFlag(cmd *cobra.Command, cfg *config.Config) error {
	flag := cmd.Flags().Lookup(projectFlag.name)
	if flag == nil || !flag.Changed {
		return nil
	}
	if !cfg.ProjectsEnabled {
		if strings.EqualFold(strings.TrimSpace(flag.Value.String()), project.DefaultName) {
			return nil
		}
		return errProjectFlagUnknown
	}
	if servesProjects(cmd.Name()) || cmd.Name() == "worker" {
		return fmt.Errorf("dagu %s serves every project and takes no --project", cmd.Name())
	}
	return nil
}

// addressedProject returns the project a command addresses: the one named
// by --project, else by DAGU_PROJECT, else the one whose DAG directory
// holds the current directory, else the default project. A name that no
// registered project has is an error.
func addressedProject(ctx context.Context, cmd *cobra.Command, cfg *config.Config, owners *filedag.Owners) (project.Project, error) {
	name := namedProject(cmd)
	registry := projectregistry.New(cfg.Paths.DataDir)
	if name != "" {
		if strings.EqualFold(name, project.DefaultName) {
			return defaultProject(), nil
		}
		p, err := registry.Get(ctx, name)
		if errors.Is(err, project.ErrNotFound) {
			return project.Project{}, unknownProjectError(cmd, name)
		}
		return p, err
	}

	dir, err := os.Getwd()
	if err != nil {
		return defaultProject(), nil
	}
	// Owners places files, so it is asked for a file the directory holds,
	// which places the directory itself too.
	owner, err := projectOf(ctx, cfg, owners, registry, filepath.Join(dir, directoryProbe))
	if err != nil || owner == "" || strings.EqualFold(owner, project.DefaultName) {
		return defaultProject(), err
	}
	return registry.Get(ctx, owner)
}

// namedProject returns the project name that --project gives, else
// DAGU_PROJECT, or "" when neither names one.
func namedProject(cmd *cobra.Command) string {
	if flag := cmd.Flags().Lookup(projectFlag.name); flag != nil {
		if name := strings.TrimSpace(flag.Value.String()); name != "" {
			return name
		}
	}
	return strings.TrimSpace(os.Getenv(runenv.EnvKeyProject))
}

// unknownProjectError says that no project has name, names where name came
// from, --project or else DAGU_PROJECT, and how to see the projects.
func unknownProjectError(cmd *cobra.Command, name string) error {
	source := "--" + projectFlag.name
	if flag := cmd.Flags().Lookup(projectFlag.name); flag == nil || strings.TrimSpace(flag.Value.String()) == "" {
		source = runenv.EnvKeyProject
	}
	return fmt.Errorf("project %q does not exist; %s names it. Run \"dagu project list\" to see the projects", name, source)
}

// directoryProbe names a file in a directory whose project is looked up.
const directoryProbe = "dagu-project.yaml"

// projectOf returns the name of the project the file at path belongs to, or
// "" when it belongs to the library or to no project. A file outside every
// DAG root belongs to the project whose DAG directory links to where it
// lies.
func projectOf(ctx context.Context, cfg *config.Config, owners *filedag.Owners, registry project.Registry, path string) (string, error) {
	owner, err := owners.Of(ctx, path)
	if err != nil || owner.Project != "" || owner.Library {
		return owner.Project, err
	}
	// One listing of paths.projects_dir finds the DAG directories that are
	// links, so a file in no DAG root costs no lookup per project.
	entries, err := os.ReadDir(cfg.Paths.ProjectsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var links []string
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			links = append(links, entry.Name())
		}
	}
	if len(links) == 0 {
		return "", nil
	}
	projects, err := registry.List(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range projects {
		if strings.EqualFold(p.Name, project.DefaultName) || !slices.ContainsFunc(links, func(name string) bool {
			return strings.EqualFold(name, p.Name)
		}) {
			continue
		}
		linked, err := owners.OfIn(ctx, p.Name, path)
		if err != nil {
			return "", err
		}
		if linked.Is(p.Name) {
			return p.Name, nil
		}
	}
	return "", nil
}

// defaultProject is the default project as the stores open it.
func defaultProject() project.Project {
	return project.Project{Name: project.DefaultName}
}

// projectManagerOptions binds a Manager to the project p while projects are
// on. The runs of a project other than the default one get its wiki
// directory; the default project's runs keep the configured one.
func projectManagerOptions(cfg *config.Config, p project.Project) ([]runtime.ManagerOption, error) {
	if !cfg.ProjectsEnabled {
		return nil, nil
	}
	opts := []runtime.ManagerOption{runtime.WithManagerProject(p.Name)}
	if !strings.EqualFold(p.Name, project.DefaultName) {
		dir, _, err := file.ProjectWikiDir(cfg, p)
		if err != nil {
			return nil, err
		}
		opts = append(opts, runtime.WithManagerWikiDir(dir))
	}
	return opts, nil
}

// takesDAGFile reports whether the first argument of the command names a
// DAG, by name or by the path of its file.
func takesDAGFile(commandName string) bool {
	switch commandName {
	case "start", "enqueue", "dry", "restart", "retry", "stop", "status", "history",
		"validate", "rm", "cleanup", "backfill start", "backfill ls", "calendar fires":
		return true
	default:
		return false
	}
}

// loadsDAGFile reports whether the command loads the DAG that its first
// argument names, to run, plan, or check it, rather than only reading the
// runs stored for that name.
func loadsDAGFile(commandName string) bool {
	switch commandName {
	case "start", "enqueue", "dry", "restart", "backfill start", "calendar fires":
		return true
	default:
		return false
	}
}

// checkDAGFile refuses a DAG argument whose file, found as the loader finds
// it, lies in the DAG directory of a project other than the addressed one. A
// file in the library, or in no project's DAG directory, is the addressed
// project's to run. A command that loads the DAG also refuses a file that
// does not load until its workspace label is settled.
func (c *Context) checkDAGFile(args []string) error {
	name := commandFamilyName(c.Command)
	if !c.Config.ProjectsEnabled || c.projectStores == nil || len(args) == 0 || !takesDAGFile(name) {
		return nil
	}
	path, err := spec.ResolveDAGFile(args[0], c.projectPaths().DAGsDir)
	// A name that finds no file loads from elsewhere, or fails as before.
	if err != nil || spec.IsTestFile(path) || !fileutil.FileExists(path) {
		return nil
	}
	owner, err := c.projectOf(path)
	if err != nil {
		return err
	}
	if owner != "" && !strings.EqualFold(owner, c.project.Name) {
		return fmt.Errorf("%s belongs to project %s, not to project %s that this command addresses; run it with --project %s",
			args[0], owner, c.project.Name, owner)
	}
	// A start from a past run runs the definition saved with that run.
	if fromRun, _ := c.Command.Flags().GetString(fromRunIDFlag.name); fromRun != "" || !loadsDAGFile(name) {
		return nil
	}
	return c.refuseBlocked(path)
}

// refuseBlocked refuses the DAG file that target names, a path or a DAG
// name found as the loader finds it, when its workspace label keeps it from
// loading: a label migration could not place in a project, or one that
// names a project made from a v2 workspace. The error says how to settle
// the label. It refuses nothing while projects are off.
func (c *Context) refuseBlocked(target string) error {
	if !c.Config.ProjectsEnabled || c.projectStores == nil {
		return nil
	}
	path, err := spec.ResolveDAGFile(target, c.projectPaths().DAGsDir)
	if err != nil || !fileutil.FileExists(path) {
		return nil
	}
	// Any other error is left to the command's own load to report.
	if _, err := c.projectStores.DAGRepository.GetMetadata(c, path); errors.Is(err, persis.ErrDAGBlocked) {
		return err
	}
	return nil
}

// dagTarget returns what a command loads for target, a DAG name or the path
// of a DAG file: for a name that the addressed project's DAG directory
// lacks, the existing file of that name that runs in place as the
// project's. A name the project lacks but other projects or the library
// have fails with a dagElsewhereError. Any other target is returned as it
// is.
func (c *Context) dagTarget(target string) (string, error) {
	if !c.Config.ProjectsEnabled || c.projectStores == nil || strings.ContainsAny(target, `/\`) {
		return target, nil
	}
	path, err := spec.ResolveDAGFile(target, c.projectPaths().DAGsDir)
	if err != nil || fileutil.FileExists(path) {
		return target, nil
	}
	files, err := c.inPlaceFiles()
	if err != nil {
		return target, err
	}
	name := fileutil.TrimYAMLFileExtension(target)
	for _, file := range files {
		// A record stays while its file is absent.
		if fileutil.TrimYAMLFileExtension(filepath.Base(file)) == name && fileutil.IsFile(file) {
			return file, nil
		}
	}
	return target, c.dagElsewhere(target)
}

// dagElsewhereError says that the addressed project has no DAG of a name
// that other projects or the library have, and how to reach it.
type dagElsewhereError struct{ msg string }

func (e *dagElsewhereError) Error() string { return e.msg }

// dagElsewhere returns a dagElsewhereError for the DAG name that the
// addressed project lacks, naming the other projects that have a DAG of
// that name, as the API's 404 does, and the library's file of that name.
// It returns nil when neither has one, or when the projects cannot be read,
// so the command fails as it would otherwise.
func (c *Context) dagElsewhere(name string) error {
	others := c.projectsWithDAG(name)
	library := ""
	if dir := c.Config.Paths.AltDAGsDir; dir != "" {
		library = dagFileIn(name, dir)
	}
	if len(others) == 0 && library == "" {
		return nil
	}
	msg := project.DAGNotFoundMessage(name, c.project.Name, others)
	if library != "" {
		msg += "; the library has one, which a command reaches by its file: " + library
	}
	switch len(others) {
	case 0:
	case 1:
		msg += ". Run the command with --" + projectFlag.name + " " + others[0]
	default:
		msg += ". Run the command with --" + projectFlag.name + " <name>"
	}
	return &dagElsewhereError{msg: msg}
}

// dagFileIn returns the existing DAG file that target, a DAG name or a
// path, names relative to dir: target itself, else target with .yaml, else
// with .yml, as the lookup of a dag.run target tries them. A test file is
// no DAG. It returns "" when none exists.
func dagFileIn(target, dir string) string {
	file := target
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	candidates := []string{file}
	if !fileutil.IsYAMLFile(file) {
		candidates = append(candidates, file+".yaml", file+".yml")
	}
	for _, candidate := range candidates {
		if fileutil.IsFile(candidate) && !spec.IsTestFile(candidate) {
			return candidate
		}
	}
	return ""
}

// projectsWithDAG returns the projects other than the addressed one whose
// DAG directory, or files that run in place, have a DAG called name, in
// name order with the default project first.
func (c *Context) projectsWithDAG(name string) []string {
	registry := projectregistry.New(c.Config.Paths.DataDir)
	projects, err := registry.List(c)
	if err != nil {
		return nil
	}
	if !slices.ContainsFunc(projects, func(p project.Project) bool { return p.Name == project.DefaultName }) {
		projects = append(projects, defaultProject())
	}
	names := make([]string, len(projects))
	for i, p := range projects {
		names[i] = p.Name
	}
	inPlace, err := registry.InPlace(c.Config.Paths.ProjectsDir).InPlaceFilesOf(c, names)
	if err != nil {
		inPlace = nil
	}
	stem := fileutil.TrimYAMLFileExtension(name)
	var others []string
	for _, p := range projects {
		if strings.EqualFold(p.Name, c.project.Name) {
			continue
		}
		paths, err := c.Config.ProjectPaths(p.Name)
		if err != nil {
			continue
		}
		baseConfig, err := c.Config.ProjectBaseConfig(p.Name)
		if err != nil {
			continue
		}
		// The project's base config lies in its DAG directory but is no DAG.
		file := dagFileIn(name, paths.DAGsDir)
		found := file != "" && filepath.Clean(file) != filepath.Clean(baseConfig)
		for _, file := range inPlace[p.Name] {
			found = found || (fileutil.TrimYAMLFileExtension(filepath.Base(file)) == stem && fileutil.IsFile(file))
		}
		if found {
			others = append(others, p.Name)
		}
	}
	slices.SortFunc(others, project.CompareNames)
	return others
}

// inPlaceFiles returns the recorded paths of the files that run in place as
// the addressed project's, whether or not each exists.
func (c *Context) inPlaceFiles() ([]string, error) {
	records := projectregistry.New(c.Config.Paths.DataDir).InPlace(c.Config.Paths.ProjectsDir)
	return records.InPlaceFiles(c, c.project.Name)
}

// projectOf returns the name of the project the file at path belongs to,
// or "" when it belongs to the library or to no project.
func (c *Context) projectOf(path string) (string, error) {
	return projectOf(c, c.Config, c.serverStores.DAGOwners(), projectregistry.New(c.Config.Paths.DataDir), path)
}

// managesProjects reports whether the command manages projects rather than
// acting in one, so it addresses none.
func managesProjects(commandName string) bool {
	return commandName == projectCommandName || strings.HasPrefix(commandName, projectCommandName+" ")
}

// checkLibraryEnqueue refuses to queue a run of a library DAG: no
// scheduler reads a project's library queues, so the run would never start.
func (c *Context) checkLibraryEnqueue() error {
	if c.inLibrary() {
		return errLibraryEnqueue
	}
	return nil
}

// ownFiles keeps the selected files of the addressed project: its DAG files
// and the test files that test them.
func (c *Context) ownFiles(files []testFileRef) ([]testFileRef, error) {
	if !c.Config.ProjectsEnabled || c.projectStores == nil {
		return files, nil
	}
	var err error
	return slices.DeleteFunc(files, func(f testFileRef) bool {
		file, fileErr := c.projectFile(f.path)
		owner, ownerErr := c.projectOf(file)
		err = errors.Join(err, fileErr, ownerErr)
		return !strings.EqualFold(owner, c.project.Name)
	}), err
}

// addFilesInPlace lists in s each file that runs in place as the addressed
// project's, and the test files beside it that test it.
func (c *Context) addFilesInPlace(s *testSelection) error {
	if !c.Config.ProjectsEnabled || c.projectStores == nil {
		return nil
	}
	files, err := c.inPlaceFiles()
	if err != nil {
		return err
	}
	inPlace := selectedFiles{}
	var dirs []string
	for _, path := range files {
		if !fileutil.IsFile(path) {
			continue
		}
		found, err := fileAt(path)
		if err != nil {
			return err
		}
		s.add(found)
		inPlace.add(found.resolved)
		if dir := filepath.Dir(found.abs); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		if err := s.addTestFilesOf(dir, inPlace); err != nil {
			return err
		}
	}
	return nil
}

// inProjectOf returns c, or a copy of c that addresses the project whose
// DAG directory holds path when that is another project. A path in the
// library, or in no project's DAG directory, stays in the addressed project.
func (c *Context) inProjectOf(path string) (*Context, error) {
	if !c.Config.ProjectsEnabled || c.projectStores == nil {
		return c, nil
	}
	owner, err := c.projectOf(path)
	if err != nil || owner == "" || strings.EqualFold(owner, c.project.Name) {
		return c, err
	}
	p := defaultProject()
	if owner != project.DefaultName {
		if p, err = projectregistry.New(c.Config.Paths.DataDir).Get(c, owner); err != nil {
			return nil, err
		}
	}
	return c.inProject(p)
}

// inProject returns c, or a copy of c that addresses p when that is another
// project.
func (c *Context) inProject(p project.Project) (*Context, error) {
	if !c.Config.ProjectsEnabled || c.projectStores == nil || strings.EqualFold(p.Name, c.project.Name) {
		return c, nil
	}
	stores, err := openProject(c.Context, c.Config, c.serverStores, p, c.storeOptions)
	if err != nil {
		return nil, err
	}
	managerOpts, err := projectManagerOptions(c.Config, p)
	if err != nil {
		return nil, err
	}
	persistence := c.desktopCoordinator.persistence(newPersistence(c.serverStores, stores))
	clone := *c
	clone.project = p
	clone.projectStores = stores
	clone.settings = stores.ProjectSettings
	clone.Persistence = persistence
	clone.DAGRunMgr = runtime.NewManager(persistence.DAGRunRepository, persistence.ProcRepository, c.Config, managerOpts...)
	return &clone, nil
}

// isBaseConfig reports whether the file at path is the base config of the
// project that inProjectOf finds for it, which can lie among that project's
// DAG files but is no DAG.
func (c *Context) isBaseConfig(path string) (bool, error) {
	if c.projectStores == nil {
		return false, nil
	}
	file, _ := c.projectStores.BaseConfig()
	if c.Config.ProjectsEnabled {
		owner, err := c.projectOf(path)
		if err != nil {
			return false, err
		}
		if owner != "" && !strings.EqualFold(owner, c.project.Name) {
			if file, err = c.Config.ProjectBaseConfig(owner); err != nil {
				return false, err
			}
		}
	}
	if file == "" || !strings.EqualFold(filepath.Base(path), filepath.Base(file)) {
		return false, nil
	}
	first, err := os.Stat(path)
	if err != nil {
		return false, nil
	}
	second, err := os.Stat(file)
	return err == nil && os.SameFile(first, second), nil
}

// projectPaths returns the directories of the addressed project.
func (c *Context) projectPaths() config.ProjectPaths {
	switch {
	case c.projectStores != nil:
		return c.projectStores.Paths
	case c.settings != nil:
		return c.settings.Paths
	}
	// A remote context opens no store; it gets the directories where the
	// default project's stores open. The default project always resolves.
	paths, _ := file.ProjectStorePaths(c.Config, project.DefaultName)
	return paths
}

// projectLoadOptions returns the options that load a DAG of the addressed
// project: its base config and its DAG directory.
func (c *Context) projectLoadOptions() []spec.LoadOption {
	return append(c.projectBaseConfigOptions(), spec.WithDAGsDir(c.projectDAGsDir()))
}

// projectDAGsDir returns the DAG directory from which the addressed project
// loads its DAGs.
func (c *Context) projectDAGsDir() string {
	if c.projectStores != nil {
		return c.projectStores.Paths.DAGsDir
	}
	return c.Config.Paths.DAGsDir
}

// projectSkillsDir returns the skills directory from which a load of the
// addressed project reads the skills of a DAG (Spec 096, "Terms").
func (c *Context) projectSkillsDir() string {
	return filepath.Join(c.projectDAGsDir(), spec.SkillsDirName)
}

// projectBaseConfigOptions returns the options that apply the addressed
// project's base config to a DAG it loads.
func (c *Context) projectBaseConfigOptions() []spec.LoadOption {
	if c.projectStores == nil {
		return baseConfigOptions(c.Config)
	}
	baseConfig, workspaceDir := c.projectStores.BaseConfig()
	return []spec.LoadOption{
		spec.WithBaseConfig(baseConfig),
		spec.WithBaseConfigFallback(c.projectStores.BaseConfigFallback()...),
		spec.WithWorkspaceBaseConfigDir(workspaceDir),
	}
}

// projectBaseConfigFile returns the addressed project's base config file,
// or "" when it has none.
func (c *Context) projectBaseConfigFile() string {
	if c.projectStores == nil {
		return c.Config.Paths.BaseConfig
	}
	baseConfig, _ := c.projectStores.BaseConfig()
	return baseConfig
}

// baseConfigOptions returns the options that apply the default project's
// base config to a DAG it loads.
func baseConfigOptions(cfg *config.Config) []spec.LoadOption {
	return []spec.LoadOption{
		spec.WithBaseConfig(cfg.Paths.BaseConfig),
		spec.WithWorkspaceBaseConfigDir(cfg.WorkspaceBaseConfigDir()),
	}
}
