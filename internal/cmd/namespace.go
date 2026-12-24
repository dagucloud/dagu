// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// namespaceFlag addresses a namespace. It stays hidden while namespaces are
// experimental.
var namespaceFlag = commandLineFlag{
	name:   "namespace",
	usage:  "Namespace to address (default: $DAGU_NAMESPACE, else the namespace of the current directory, else default)",
	hidden: true,
}

// legacyNamespaceFlag is the old name of --namespace, read in its place until
// v3.1.
var legacyNamespaceFlag = commandLineFlag{
	name:   "project",
	usage:  "Deprecated: use --namespace",
	hidden: true,
}

// Errors of a command given --namespace, or --project, while namespaces are
// off, as it refused each before the flag existed.
var (
	errNamespaceFlagUnknown       = errors.New("unknown flag: --namespace")
	errLegacyNamespaceFlagUnknown = errors.New("unknown flag: --project")
)

// checkNamespaceFlag refuses --namespace for a command that serves every
// namespace or that runs on a worker. While namespaces are off, it accepts only
// the default namespace, which a parent started while namespaces were on still
// names, and refuses any other as the unknown flag it was. While they are on,
// it adds to cfg's warnings one for --project or DAGU_PROJECT read in place of
// --namespace or DAGU_NAMESPACE, and refuses DAGU_NAMESPACE and DAGU_PROJECT
// that name different namespaces.
func checkNamespaceFlag(cmd *cobra.Command, cfg *config.Config) error {
	flag, err := givenNamespaceFlag(cmd)
	if err != nil {
		return err
	}
	if flag == nil {
		if !cfg.NamespacesEnabled || managesNamespaces(commandFamilyName(cmd)) {
			return nil
		}
		return checkNamespaceEnv(cfg)
	}
	if !cfg.NamespacesEnabled {
		if strings.EqualFold(strings.TrimSpace(flag.Value.String()), namespace.DefaultName) {
			return nil
		}
		if flag.Name == legacyNamespaceFlag.name {
			return errLegacyNamespaceFlagUnknown
		}
		return errNamespaceFlagUnknown
	}
	if servesNamespaces(cmd.Name()) || cmd.Name() == "worker" {
		return fmt.Errorf("dagu %s serves every namespace and takes no --%s", cmd.Name(), flag.Name)
	}
	if flag.Name == legacyNamespaceFlag.name {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("--%s is read as --%s until v3.1; rename it",
			legacyNamespaceFlag.name, namespaceFlag.name))
	}
	return nil
}

// checkNamespaceEnv warns when DAGU_PROJECT alone names a namespace. A step
// gets both variables with one value, so a script that changes one of them
// leaves the two naming different namespaces; that is refused, since either
// may be the one the script meant.
func checkNamespaceEnv(cfg *config.Config) error {
	current := strings.TrimSpace(os.Getenv(runenv.EnvKeyNamespace))
	legacy := strings.TrimSpace(os.Getenv(runenv.EnvKeyProject))
	switch {
	case legacy == "":
	case current == "":
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s is read as %s until v3.1; rename it",
			runenv.EnvKeyProject, runenv.EnvKeyNamespace))
	case !strings.EqualFold(current, legacy):
		return fmt.Errorf("%s names namespace %q but %s names %q; a step gets both, so set both, or pass --%s",
			runenv.EnvKeyNamespace, current, runenv.EnvKeyProject, legacy, namespaceFlag.name)
	}
	return nil
}

// givenNamespaceFlag returns the flag given on the command line that names a
// namespace, --namespace or --project, or nil when neither is given. Giving
// both is an error.
func givenNamespaceFlag(cmd *cobra.Command) (*pflag.Flag, error) {
	var given *pflag.Flag
	for _, name := range []string{namespaceFlag.name, legacyNamespaceFlag.name} {
		flag := cmd.Flags().Lookup(name)
		if flag == nil || !flag.Changed {
			continue
		}
		if given != nil {
			return nil, fmt.Errorf("--%s and --%s are both set; remove --%s",
				legacyNamespaceFlag.name, namespaceFlag.name, legacyNamespaceFlag.name)
		}
		given = flag
	}
	return given, nil
}

// namespaceEnv returns the namespace name that DAGU_NAMESPACE gives, else
// DAGU_PROJECT, with the variable that gives it, or empty strings when
// neither does.
func namespaceEnv() (name, variable string) {
	for _, variable := range []string{runenv.EnvKeyNamespace, runenv.EnvKeyProject} {
		if name := strings.TrimSpace(os.Getenv(variable)); name != "" {
			return name, variable
		}
	}
	return "", ""
}

// addressedNamespace returns the namespace a command addresses: the one named
// by --namespace, else by DAGU_NAMESPACE, else the one whose DAG directory
// holds the current directory, else the default namespace. A name that no
// registered namespace has is an error.
func addressedNamespace(ctx context.Context, cmd *cobra.Command, cfg *config.Config, owners *filedag.Owners) (namespace.Namespace, error) {
	name := namedNamespace(cmd)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	if name != "" {
		p, err := registeredNamespace(ctx, registry, name)
		if errors.Is(err, namespace.ErrNotFound) {
			return namespace.Namespace{}, unknownNamespaceError(cmd, name)
		}
		return p, err
	}

	dir, err := os.Getwd()
	if err != nil {
		return defaultNamespace(), nil
	}
	// Owners places files, so it is asked for a file the directory holds,
	// which places the directory itself too.
	owner, err := namespaceOf(ctx, cfg, owners, registry, filepath.Join(dir, directoryProbe))
	if err != nil || owner == "" || strings.EqualFold(owner, namespace.DefaultName) {
		return defaultNamespace(), err
	}
	return registry.Get(ctx, owner)
}

// registeredNamespace returns the namespace called name: the default one,
// or one of registry. A name that none has is namespace.ErrNotFound.
func registeredNamespace(ctx context.Context, registry namespace.Registry, name string) (namespace.Namespace, error) {
	if strings.EqualFold(name, namespace.DefaultName) {
		return defaultNamespace(), nil
	}
	return registry.Get(ctx, name)
}

// namedNamespace returns the namespace name that --namespace or --project
// gives, else DAGU_NAMESPACE or DAGU_PROJECT, or "" when none names one.
func namedNamespace(cmd *cobra.Command) string {
	name, _ := namespaceSource(cmd)
	return name
}

// namespaceSource returns the namespace name that --namespace or --project
// gives, else DAGU_NAMESPACE or DAGU_PROJECT, with the flag or variable that
// gives it.
func namespaceSource(cmd *cobra.Command) (name, source string) {
	for _, flagName := range []string{namespaceFlag.name, legacyNamespaceFlag.name} {
		if flag := cmd.Flags().Lookup(flagName); flag != nil {
			if name := strings.TrimSpace(flag.Value.String()); name != "" {
				return name, "--" + flagName
			}
		}
	}
	return namespaceEnv()
}

// unknownNamespaceError says that no namespace has name, names the flag or
// variable it came from, and how to see the namespaces.
func unknownNamespaceError(cmd *cobra.Command, name string) error {
	_, source := namespaceSource(cmd)
	return fmt.Errorf("namespace %q does not exist; %s names it. Run \"dagu namespace list\" to see the namespaces", name, source)
}

// directoryProbe names a file in a directory whose namespace is looked up.
const directoryProbe = "dagu-namespace.yaml"

// namespaceOf returns the name of the namespace the file at path belongs to, or
// "" when it belongs to the library or to no namespace. A file outside every
// DAG root belongs to the namespace whose DAG directory links to where it
// lies.
func namespaceOf(ctx context.Context, cfg *config.Config, owners *filedag.Owners, registry namespace.Registry, path string) (string, error) {
	owner, err := owners.Of(ctx, path)
	if err != nil || owner.Namespace != "" || owner.Library {
		return owner.Namespace, err
	}
	// One listing of paths.namespaces_dir finds the DAG directories that are
	// links, so a file in no DAG root costs no lookup per namespace.
	entries, err := os.ReadDir(cfg.Paths.NamespacesDir)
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
	namespaces, err := registry.List(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range namespaces {
		if strings.EqualFold(p.Name, namespace.DefaultName) || !slices.ContainsFunc(links, func(name string) bool {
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

// defaultNamespace is the default namespace as the stores open it.
func defaultNamespace() namespace.Namespace {
	return namespace.Namespace{Name: namespace.DefaultName}
}

// namespaceManagerOptions binds a Manager to the namespace p while namespaces are
// on. The runs of a namespace other than the default one get its ID and its
// wiki directory; the default namespace's runs keep the configured one.
func namespaceManagerOptions(cfg *config.Config, p namespace.Namespace) ([]runtime.ManagerOption, error) {
	if !cfg.NamespacesEnabled {
		return nil, nil
	}
	opts := []runtime.ManagerOption{runtime.WithManagerNamespace(p.Name)}
	if !strings.EqualFold(p.Name, namespace.DefaultName) {
		dir, _, err := file.NamespaceWikiDir(cfg, p)
		if err != nil {
			return nil, err
		}
		opts = append(opts, runtime.WithManagerNamespaceID(p.ID), runtime.WithManagerWikiDir(dir))
	}
	return opts, nil
}

// takesDAGFile reports whether the first argument of the command names a
// DAG, by name or by the path of its file.
func takesDAGFile(commandName string) bool {
	switch commandName {
	case "start", "enqueue", "dry", "restart", "retry", "stop", "status", "history",
		"validate", "rm", "cleanup", "backfill start", "backfill ls", "calendar fires",
		"chat show", "chat send", "chat end":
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
// it, lies in the DAG directory of a namespace other than the addressed one. A
// file in the library, or in no namespace's DAG directory, is the addressed
// namespace's to run. A command that loads the DAG also refuses a file that
// does not load until its workspace label is settled.
func (c *Context) checkDAGFile(args []string) error {
	name := commandFamilyName(c.Command)
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil || len(args) == 0 || !takesDAGFile(name) {
		return nil
	}
	path, err := spec.ResolveDAGFile(args[0], c.namespacePaths().DAGsDir)
	// A name that finds no file loads from elsewhere, or fails as before.
	if err != nil || spec.IsTestFile(path) || !fileutil.FileExists(path) {
		return nil
	}
	if err := c.checkDAGOwner(args[0], path); err != nil {
		return err
	}
	// A start from a past run runs the definition saved with that run.
	if fromRun, _ := c.Command.Flags().GetString(fromRunIDFlag.name); fromRun != "" || !loadsDAGFile(name) {
		return nil
	}
	return c.refuseBlocked(path)
}

// checkDAGOwner refuses the DAG file at path, which the command was given as
// arg, when it lies in the DAG directory of a namespace other than the
// addressed one. It refuses nothing while namespaces are off.
func (c *Context) checkDAGOwner(arg, path string) error {
	if !c.Config.NamespacesEnabled {
		return nil
	}
	owner, err := c.namespaceOf(path)
	if err != nil {
		return err
	}
	if owner != "" && !strings.EqualFold(owner, c.namespace.Name) {
		return fmt.Errorf("%s belongs to namespace %s, not to namespace %s that this command addresses; run it with --namespace %s",
			arg, owner, c.namespace.Name, owner)
	}
	return nil
}

// refuseBlocked refuses the DAG file that target names, a path or a DAG
// name found as the loader finds it, when its workspace label keeps it from
// loading: a label migration could not place in a namespace, or one that
// names a namespace made from a v2 workspace. The error says how to settle
// the label. It refuses nothing while namespaces are off.
func (c *Context) refuseBlocked(target string) error {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil {
		return nil
	}
	path, err := spec.ResolveDAGFile(target, c.namespacePaths().DAGsDir)
	if err != nil || !fileutil.FileExists(path) {
		return nil
	}
	// Any other error is left to the command's own load to report.
	if _, err := c.namespaceStores.DAGRepository.GetMetadata(c, path); errors.Is(err, persis.ErrDAGBlocked) {
		return err
	}
	return nil
}

// dagTarget returns what a command loads for target, a DAG name or the path
// of a DAG file: for a name that the addressed namespace's DAG directory
// lacks, the existing file of that name that runs in place as the
// namespace's. A name the namespace lacks but other namespaces or the library
// have fails with a dagElsewhereError. Any other target is returned as it
// is.
func (c *Context) dagTarget(target string) (string, error) {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil || strings.ContainsAny(target, `/\`) {
		return target, nil
	}
	path, err := spec.ResolveDAGFile(target, c.namespacePaths().DAGsDir)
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

// dagElsewhereError says that the addressed namespace has no DAG of a name
// that other namespaces or the library have, and how to reach it.
type dagElsewhereError struct{ msg string }

func (e *dagElsewhereError) Error() string { return e.msg }

// dagElsewhere returns a dagElsewhereError for the DAG name that the
// addressed namespace lacks, naming the other namespaces that have a DAG of
// that name, as the API's 404 does, and the library's file of that name.
// It returns nil when neither has one, or when the namespaces cannot be read,
// so the command fails as it would otherwise.
func (c *Context) dagElsewhere(name string) error {
	others := c.namespacesWithDAG(name)
	library := ""
	if dir := c.Config.Paths.AltDAGsDir; dir != "" {
		library = cliDAGFileIn(name, dir)
	}
	if len(others) == 0 && library == "" {
		return nil
	}
	msg := namespace.DAGNotFoundMessage(name, c.namespace.Name, others)
	if library != "" {
		msg += "; the library has one, which a command reaches by its file: " + library
	}
	switch len(others) {
	case 0:
	case 1:
		msg += ". Run the command with --" + namespaceFlag.name + " " + others[0]
	default:
		msg += ". Run the command with --" + namespaceFlag.name + " <name>"
	}
	return &dagElsewhereError{msg: msg}
}

// cliDAGFileIn returns the DAG file that a command given the DAG name
// resolves in dir, as it resolves the name in the addressed namespace, or ""
// when that file does not exist.
func cliDAGFileIn(name, dir string) string {
	path, err := spec.ResolveDAGFile(name, dir)
	if err != nil || !fileutil.IsFile(path) {
		return ""
	}
	return path
}

// namespacesWithDAG returns the namespaces other than the addressed one in
// which a command resolves the DAG name, in their DAG directory or among
// their files that run in place, in name order with the default namespace
// first.
func (c *Context) namespacesWithDAG(name string) []string {
	registry := namespaceregistry.New(c.Config.Paths.DataDir)
	namespaces, err := registry.List(c)
	if err != nil {
		return nil
	}
	if !slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName }) {
		namespaces = append(namespaces, defaultNamespace())
	}
	names := make([]string, len(namespaces))
	for i, p := range namespaces {
		names[i] = p.Name
	}
	inPlace, err := registry.InPlace(c.Config.Paths.NamespacesDir).InPlaceFilesOf(c, names)
	if err != nil {
		inPlace = nil
	}
	stem := fileutil.TrimYAMLFileExtension(name)
	var others []string
	for _, p := range namespaces {
		if strings.EqualFold(p.Name, c.namespace.Name) {
			continue
		}
		paths, err := c.Config.NamespacePaths(p.Name)
		if err != nil {
			continue
		}
		baseConfig, err := c.Config.NamespaceBaseConfig(p.Name)
		if err != nil {
			continue
		}
		// The namespace's base config lies in its DAG directory but is no DAG.
		file := cliDAGFileIn(name, paths.DAGsDir)
		found := file != "" && filepath.Clean(file) != filepath.Clean(baseConfig)
		for _, file := range inPlace[p.Name] {
			found = found || (fileutil.TrimYAMLFileExtension(filepath.Base(file)) == stem && fileutil.IsFile(file))
		}
		if found {
			others = append(others, p.Name)
		}
	}
	slices.SortFunc(others, namespace.CompareNames)
	return others
}

// inPlaceFiles returns the recorded paths of the files that run in place as
// the addressed namespace's, whether or not each exists.
func (c *Context) inPlaceFiles() ([]string, error) {
	records := namespaceregistry.New(c.Config.Paths.DataDir).InPlace(c.Config.Paths.NamespacesDir)
	return records.InPlaceFiles(c, c.namespace.Name)
}

// namespaceOf returns the name of the namespace the file at path belongs to,
// or "" when it belongs to the library or to no namespace.
func (c *Context) namespaceOf(path string) (string, error) {
	return namespaceOf(c, c.Config, c.serverStores.DAGOwners(), namespaceregistry.New(c.Config.Paths.DataDir), path)
}

// managesNamespaces reports whether the command manages namespaces rather than
// acting in one, so it addresses none.
func managesNamespaces(commandName string) bool {
	for _, group := range []string{namespaceCommandName, legacyNamespaceCommandName} {
		if commandName == group || strings.HasPrefix(commandName, group+" ") {
			return true
		}
	}
	return false
}

// checkLibraryEnqueue refuses to queue a run of a library DAG: no
// scheduler reads a namespace's library queues, so the run would never start.
func (c *Context) checkLibraryEnqueue() error {
	if c.inLibrary() {
		return errLibraryEnqueue
	}
	return nil
}

// ownFiles keeps the selected files of the addressed namespace: its DAG files
// and the test files that test them.
func (c *Context) ownFiles(files []testFileRef) ([]testFileRef, error) {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil {
		return files, nil
	}
	var err error
	return slices.DeleteFunc(files, func(f testFileRef) bool {
		file, fileErr := c.namespaceFile(f.path)
		owner, ownerErr := c.namespaceOf(file)
		err = errors.Join(err, fileErr, ownerErr)
		return !strings.EqualFold(owner, c.namespace.Name)
	}), err
}

// addFilesInPlace lists in s each file that runs in place as the addressed
// namespace's, and the test files beside it that test it.
func (c *Context) addFilesInPlace(s *testSelection) error {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil {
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

// inNamespaceOf returns c, or a copy of c that addresses the namespace whose
// DAG directory holds path when that is another namespace. A path in the
// library, or in no namespace's DAG directory, stays in the addressed namespace.
func (c *Context) inNamespaceOf(path string) (*Context, error) {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil {
		return c, nil
	}
	owner, err := c.namespaceOf(path)
	if err != nil || owner == "" || strings.EqualFold(owner, c.namespace.Name) {
		return c, err
	}
	p := defaultNamespace()
	if owner != namespace.DefaultName {
		if p, err = namespaceregistry.New(c.Config.Paths.DataDir).Get(c, owner); err != nil {
			return nil, err
		}
	}
	return c.inNamespace(p)
}

// inNamespace returns c, or a copy of c that addresses p when that is another
// namespace.
func (c *Context) inNamespace(p namespace.Namespace) (*Context, error) {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil || strings.EqualFold(p.Name, c.namespace.Name) {
		return c, nil
	}
	stores, err := openNamespace(c.Context, c.Config, c.serverStores, p, c.storeOptions)
	if err != nil {
		return nil, err
	}
	managerOpts, err := namespaceManagerOptions(c.Config, p)
	if err != nil {
		return nil, err
	}
	persistence := c.desktopCoordinator.persistence(newPersistence(c.serverStores, stores))
	clone := *c
	clone.namespace = p
	clone.namespaceStores = stores
	clone.settings = stores.NamespaceSettings
	clone.Persistence = persistence
	clone.DAGRunMgr = runtime.NewManager(persistence.DAGRunRepository, persistence.ProcRepository, c.Config, managerOpts...)
	return &clone, nil
}

// isBaseConfig reports whether the file at path is the base config of the
// namespace that inNamespaceOf finds for it, which can lie among that namespace's
// DAG files but is no DAG.
func (c *Context) isBaseConfig(path string) (bool, error) {
	if c.namespaceStores == nil {
		return false, nil
	}
	file, _ := c.namespaceStores.BaseConfig()
	if c.Config.NamespacesEnabled {
		owner, err := c.namespaceOf(path)
		if err != nil {
			return false, err
		}
		if owner != "" && !strings.EqualFold(owner, c.namespace.Name) {
			if file, err = c.Config.NamespaceBaseConfig(owner); err != nil {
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

// namespacePaths returns the directories of the addressed namespace.
func (c *Context) namespacePaths() config.NamespacePaths {
	switch {
	case c.namespaceStores != nil:
		return c.namespaceStores.Paths
	case c.settings != nil:
		return c.settings.Paths
	}
	// A remote context opens no store; it gets the directories where the
	// default namespace's stores open. The default namespace always resolves.
	paths, _ := file.NamespaceStorePaths(c.Config, namespace.DefaultName)
	return paths
}

// namespaceLoadOptions returns the options that load a DAG of the addressed
// namespace: its base config and its DAG directory.
func (c *Context) namespaceLoadOptions() []spec.LoadOption {
	return append(c.namespaceBaseConfigOptions(), spec.WithDAGsDir(c.namespaceDAGsDir()))
}

// namespaceDAGsDir returns the DAG directory from which the addressed namespace
// loads its DAGs.
func (c *Context) namespaceDAGsDir() string {
	if c.namespaceStores != nil {
		return c.namespaceStores.Paths.DAGsDir
	}
	return c.Config.Paths.DAGsDir
}

// namespaceSkillsDir returns the skills directory from which a load of the
// addressed namespace reads the skills of a DAG (Spec 096, "Terms").
func (c *Context) namespaceSkillsDir() string {
	return filepath.Join(c.namespaceDAGsDir(), spec.SkillsDirName)
}

// namespaceBaseConfigOptions returns the options that apply the addressed
// namespace's base config to a DAG it loads.
func (c *Context) namespaceBaseConfigOptions() []spec.LoadOption {
	if c.namespaceStores == nil {
		return baseConfigOptions(c.Config)
	}
	baseConfig, workspaceDir := c.namespaceStores.BaseConfig()
	return []spec.LoadOption{
		spec.WithBaseConfig(baseConfig),
		spec.WithBaseConfigFallback(c.namespaceStores.BaseConfigFallback()...),
		spec.WithWorkspaceBaseConfigDir(workspaceDir),
	}
}

// namespaceBaseConfigFile returns the addressed namespace's base config file,
// or "" when it has none.
func (c *Context) namespaceBaseConfigFile() string {
	if c.namespaceStores == nil {
		return c.Config.Paths.BaseConfig
	}
	baseConfig, _ := c.namespaceStores.BaseConfig()
	return baseConfig
}

// baseConfigOptions returns the options that apply the default namespace's
// base config to a DAG it loads.
func baseConfigOptions(cfg *config.Config) []spec.LoadOption {
	return []spec.LoadOption{
		spec.WithBaseConfig(cfg.Paths.BaseConfig),
		spec.WithWorkspaceBaseConfigDir(cfg.WorkspaceBaseConfigDir()),
	}
}
