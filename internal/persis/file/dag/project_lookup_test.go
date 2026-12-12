// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const projectDAG = "steps:\n  - run: echo ok\n"

// projectLayout is an install with projects on: the default project's DAG
// directory, two registered projects, and the library.
type projectLayout struct {
	dags     string
	projects string
	library  string
	inPlace  *inPlaceFixture
	owners   *Owners
}

// inPlaceFixture stands for the registry's records of the files that run in
// place, by project name, and of the files with an unsettled workspace
// label, by path.
type inPlaceFixture struct {
	files     map[string][]string
	unsettled map[string]unsettledFixture
	// migrated maps a workspace label value to the project made from a v2
	// workspace that it names.
	migrated map[string]string
}

type unsettledFixture struct {
	label    string
	hideOnly bool
}

func (f *inPlaceFixture) UnsettledLabel(_ context.Context, path string) (string, bool, error) {
	for file, record := range f.unsettled {
		if resolved, err := resolveExisting(file); err == nil && resolved == path {
			return record.label, record.hideOnly, nil
		}
	}
	return "", false, nil
}

func (f *inPlaceFixture) EndUnsettled(_ context.Context, path string) error {
	for file := range f.unsettled {
		if resolved, err := resolveExisting(file); err == nil && resolved == path {
			delete(f.unsettled, file)
		}
	}
	return nil
}

func (f *inPlaceFixture) MigratedProject(_ context.Context, label string) (string, error) {
	return f.migrated[label], nil
}

func (f *inPlaceFixture) InPlaceOwner(_ context.Context, path string) (string, error) {
	for name, files := range f.files {
		for _, file := range files {
			if resolved, err := resolveExisting(file); err == nil && resolved == path {
				return name, nil
			}
		}
	}
	return "", nil
}

func (f *inPlaceFixture) InPlaceFiles(_ context.Context, name string) ([]string, error) {
	return f.files[name], nil
}

func (f *inPlaceFixture) EndInPlace(_ context.Context, name string, paths []string) error {
	f.files[name] = slices.DeleteFunc(f.files[name], func(file string) bool { return slices.Contains(paths, file) })
	return nil
}

func (f *inPlaceFixture) InPlaceFilesOf(_ context.Context, names []string) (map[string][]string, error) {
	found := make(map[string][]string)
	for _, name := range names {
		if files := f.files[name]; len(files) > 0 {
			found[name] = files
		}
	}
	return found, nil
}

func newProjectLayout(t *testing.T) *projectLayout {
	t.Helper()
	root := t.TempDir()
	l := &projectLayout{
		dags:     filepath.Join(root, "dags"),
		projects: filepath.Join(root, "projects"),
		library:  filepath.Join(root, "library"),
		inPlace:  &inPlaceFixture{files: map[string][]string{}},
	}
	registry := projectregistry.New(filepath.Join(root, "data"))
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	for _, name := range []string{"weather", "day-ahead"} {
		_, err := registry.Create(t.Context(), project.CreateInput{Name: name})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(l.projects, name), 0o750))
	}
	require.NoError(t, os.MkdirAll(l.dags, 0o750))
	require.NoError(t, os.MkdirAll(l.library, 0o750))
	l.owners = NewOwners(OwnerDirs{DAGsDir: l.dags, ProjectsDir: l.projects, Library: l.library}, registry, l.inPlace)
	return l
}

// dir returns the DAG directory of the project called name.
func (l *projectLayout) dir(name string) string {
	if name == project.DefaultName {
		return l.dags
	}
	return filepath.Join(l.projects, name)
}

// store opens the DAG store of the project called name, as the project's
// stores open it.
func (l *projectLayout) store(name string, opts ...Option) *Store {
	return NewStore(l.dir(name), append([]Option{
		WithSearchPaths([]string{l.library}),
		WithSkipRoots([]string{l.dags, l.projects, l.library}),
		WithSkipExamples(true),
		WithProject(name, l.owners),
	}, opts...)...)
}

func writeDAG(t *testing.T, path string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(projectDAG), 0o600))
	return path
}

func sourcePath(t *testing.T, store *Store, target string) string {
	t.Helper()
	def, err := store.Get(t.Context(), target)
	require.NoError(t, err)
	want, err := resolveExisting(def.SourcePath)
	require.NoError(t, err)
	return want
}

func sameAs(t *testing.T, path string) string {
	t.Helper()
	resolved, err := resolveExisting(path)
	require.NoError(t, err)
	return resolved
}

// A name resolves in the caller's project, then in the library, so a
// project DAG shadows a library DAG of the same name for that project only.
func TestProjectLookupProjectThenLibrary(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	own := writeDAG(t, filepath.Join(l.dir("weather"), "ABC.yaml"))
	shared := writeDAG(t, filepath.Join(l.library, "ABC.yaml"))
	onlyShared := writeDAG(t, filepath.Join(l.library, "cleanup.yaml"))

	for _, recursive := range []bool{false, true} {
		weather := l.store("weather", WithRecursiveDiscovery(recursive))
		assert.Equal(t, sameAs(t, own), sourcePath(t, weather, "ABC"))
		assert.Equal(t, sameAs(t, onlyShared), sourcePath(t, weather, "cleanup"))
		assert.Equal(t, sameAs(t, shared), sourcePath(t, l.store("day-ahead", WithRecursiveDiscovery(recursive)), "ABC"))
	}
	// A path into the library reaches the library DAG even where a project
	// DAG has its name.
	assert.Equal(t, sameAs(t, shared), sourcePath(t, l.store("weather"), shared))
}

// A target in neither the caller's project nor the library is a load error
// that names both; one in another project names that project instead.
func TestProjectLookupRefusesOtherProjects(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	forecast := writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	dayAhead := l.store("day-ahead")

	_, err := dayAhead.Get(t.Context(), "forecast")
	require.ErrorIs(t, err, persis.ErrDAGNotFound)
	assert.EqualError(t, err, `DAG forecast is in neither project "day-ahead" nor the library`)

	for _, target := range []string{forecast, "../weather/forecast.yaml"} {
		_, err = dayAhead.Get(t.Context(), target)
		require.ErrorIs(t, err, persis.ErrDAGNotFound)
		assert.ErrorContains(t, err, `belongs to project "weather"; project "day-ahead" runs only its own DAGs and library DAGs`)
	}

	outside := writeDAG(t, filepath.Join(t.TempDir(), "outside.yaml"))
	_, err = dayAhead.Get(t.Context(), outside)
	assert.ErrorContains(t, err, `is in neither project "day-ahead" nor the library`)
}

// A caller whose file lies in a directory that belongs to no project, such
// as a temporary directory, finds a DAG of that directory by name, as v2
// does. A project's caller still reaches no such file.
func TestProjectLookupCallerOutsideProjects(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	outside := t.TempDir()
	child := writeDAG(t, filepath.Join(outside, "child.yaml"))

	store := l.store(project.DefaultName, WithSearchPaths([]string{outside, l.library}))
	assert.Equal(t, sameAs(t, child), sourcePath(t, store, "child"))

	weather := writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	store = l.store("weather", WithSearchPaths([]string{filepath.Dir(weather), l.library}))
	_, err := store.Get(t.Context(), child)
	assert.ErrorContains(t, err, `is in neither project "weather" nor the library`)
}

// A relative search directory, as the "." of a queued run that has no
// file, is the process's working directory, which no caller chose, so the
// lookup does not take a DAG file from it. Not parallel: it changes the
// working directory.
func TestProjectLookupRelativeSearchPath(t *testing.T) {
	l := newProjectLayout(t)
	outside := t.TempDir()
	writeDAG(t, filepath.Join(outside, "child.yaml"))
	t.Chdir(outside)

	_, err := l.store(project.DefaultName, WithSearchPaths([]string{".", l.library})).Get(t.Context(), "child")
	require.ErrorIs(t, err, persis.ErrDAGNotFound)
}

// The default project's DAG directory may hold the other DAG roots. Files
// there belong to the innermost root, so the default project does not reach
// by path a project's DAG, or a file in paths.projects_dir that no project
// owns.
func TestProjectLookupNestedRoots(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	l := &projectLayout{
		dags:     dags,
		projects: filepath.Join(dags, "projects"),
		library:  filepath.Join(dags, "library"),
		inPlace:  &inPlaceFixture{files: map[string][]string{}},
	}
	registry := projectregistry.New(filepath.Join(root, "data"))
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	_, err = registry.Create(t.Context(), project.CreateInput{Name: "weather"})
	require.NoError(t, err)
	l.owners = NewOwners(OwnerDirs{DAGsDir: l.dags, ProjectsDir: l.projects, Library: l.library}, registry, nil)
	forecast := writeDAG(t, filepath.Join(l.projects, "weather", "forecast.yaml"))
	shared := writeDAG(t, filepath.Join(l.library, "ABC.yaml"))

	store := l.store(project.DefaultName)
	_, err = store.Get(t.Context(), forecast)
	assert.ErrorContains(t, err, `belongs to project "weather"; project "default"`)
	assert.Equal(t, sameAs(t, shared), sourcePath(t, store, "ABC"))

	for _, rel := range []string{"scripts/x.yaml", "loose.yaml", "default/stray.yaml"} {
		file := writeDAG(t, filepath.Join(l.projects, filepath.FromSlash(rel)))
		_, err = store.Get(t.Context(), file)
		assert.ErrorContains(t, err, `is in neither project "default" nor the library`, rel)
	}
}

// With projects on, no lookup follows a symbolic link out of the project's
// DAG directory, whatever dag_discovery.symlinks says. A path target is
// checked once its links resolve.
func TestProjectLookupSymlinks(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	forecast := writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	shared := writeDAG(t, filepath.Join(l.library, "ABC.yaml"))
	dir := l.dir("day-ahead")
	symlinkOrSkip(t, forecast, filepath.Join(dir, "forecast.yaml"))
	symlinkOrSkip(t, shared, filepath.Join(dir, "shared.yaml"))

	for _, recursive := range []bool{false, true} {
		store := l.store("day-ahead", WithSymlinks(true), WithRecursiveDiscovery(recursive))

		catalog, err := store.Catalog(t.Context())
		require.NoError(t, err)
		assert.Empty(t, catalog.Items)
		assert.Len(t, catalog.Issues, 2)

		for _, name := range []string{"forecast", "shared"} {
			_, err = store.Get(t.Context(), name)
			require.ErrorIs(t, err, persis.ErrDAGNotFound)
			assert.ErrorContains(t, err, "a project never follows a symbolic link out of its DAG directory")
		}
	}

	store := l.store("day-ahead", WithSymlinks(true))
	_, err := store.Get(t.Context(), filepath.Join(dir, "forecast.yaml"))
	assert.ErrorContains(t, err, `belongs to project "weather"`)
	assert.Equal(t, sameAs(t, shared), sourcePath(t, store, filepath.Join(dir, "shared.yaml")))
}

// A file that runs in place resolves as its project's, by name and by path,
// and the project's own file of that name wins. No other project reaches it,
// although it lies in the default project's DAG directory.
func TestProjectLookupInPlaceFiles(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	invoices := writeDAG(t, filepath.Join(l.dags, "invoices.yaml"))
	reports := writeDAG(t, filepath.Join(l.dags, "reports.yaml"))
	l.inPlace.files["weather"] = []string{invoices, reports}
	ownReports := writeDAG(t, filepath.Join(l.dir("weather"), "reports.yaml"))
	weather := l.store("weather")

	assert.Equal(t, sameAs(t, invoices), sourcePath(t, weather, "invoices"))
	assert.Equal(t, sameAs(t, invoices), sourcePath(t, weather, invoices))
	assert.Equal(t, sameAs(t, ownReports), sourcePath(t, weather, "reports"))

	for _, target := range []string{"invoices", invoices} {
		_, err := l.store(project.DefaultName).Get(t.Context(), target)
		assert.ErrorContains(t, err, `belongs to project "weather"; project "default"`)
	}

	// A record stays while its file is absent; the DAG is then not found.
	require.NoError(t, os.Remove(invoices))
	_, err := weather.Get(t.Context(), "invoices")
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)
}

// A project lists the files that run in place as its, also while its DAG
// directory does not exist, and the default project, whose directory holds
// them, neither lists them nor reports them. A file found anywhere in the
// project's DAG directory with the file name or DAG name of a file that
// runs in place ends that file's record, and the project lists its own
// file alone. So does a file moved there from the recorded path.
func TestProjectCatalogInPlaceFiles(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	invoices := writeDAG(t, filepath.Join(l.dags, "invoices.yaml"))
	reports := writeDAG(t, filepath.Join(l.dags, "reports.yaml"))
	audit := writeDAG(t, filepath.Join(l.dags, "audit.yaml"))
	writeDAG(t, filepath.Join(l.dags, "cleanup.yaml"))
	// The registry records each file with its links resolved.
	l.inPlace.files["weather"] = []string{sameAs(t, invoices), sameAs(t, reports), sameAs(t, audit)}
	require.NoError(t, os.RemoveAll(l.dir("weather")))
	weather := l.store("weather", WithRecursiveDiscovery(true))
	listed := func(store *Store) map[string]string {
		t.Helper()
		catalog, err := store.Catalog(t.Context())
		require.NoError(t, err)
		assert.Empty(t, catalog.Issues)
		names := make(map[string]string)
		for _, item := range catalog.Items {
			names[item.Name] = sameAs(t, item.Location)
		}
		return names
	}

	assert.Equal(t, map[string]string{
		"invoices": sameAs(t, invoices), "reports": sameAs(t, reports), "audit": sameAs(t, audit),
	}, listed(weather))
	for _, recursive := range []bool{false, true} {
		assert.Equal(t, map[string]string{"cleanup": sameAs(t, filepath.Join(l.dags, "cleanup.yaml"))},
			listed(l.store(project.DefaultName, WithRecursiveDiscovery(recursive))))
	}

	ownReports := writeDAG(t, filepath.Join(l.dir("weather"), "nested", "reports.yaml"))
	checks := filepath.Join(l.dir("weather"), "checks.yaml")
	require.NoError(t, os.WriteFile(checks, []byte("name: audit\n"+projectDAG), 0o600))
	assert.Equal(t, map[string]string{
		"invoices": sameAs(t, invoices), "reports": sameAs(t, ownReports), "audit": sameAs(t, checks),
	}, listed(weather))
	assert.Equal(t, []string{sameAs(t, invoices)}, l.inPlace.files["weather"])

	moved := filepath.Join(l.dir("weather"), "nested", "invoices.yaml")
	require.NoError(t, os.Rename(invoices, moved))
	assert.Equal(t, map[string]string{
		"invoices": sameAs(t, moved), "reports": sameAs(t, ownReports), "audit": sameAs(t, checks),
	}, listed(weather))
	assert.Empty(t, l.inPlace.files["weather"])
}

// A missing project, whose DAG directory is gone and which runs no file in
// place, has no DAGs. Its catalog is empty rather than an error, so pages
// and searches that read every project the caller can see still answer,
// and reading it does not make the directory again.
func TestProjectCatalogMissingDir(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	// A project keeps its DAG index in its state directory.
	weather := l.store("weather", WithIndexDir(t.TempDir()))
	catalog, err := weather.Catalog(t.Context())
	require.NoError(t, err)
	require.Len(t, catalog.Items, 1)

	require.NoError(t, os.RemoveAll(l.dir("weather")))
	catalog, err = weather.Catalog(t.Context())
	require.NoError(t, err)
	assert.Empty(t, catalog.Items)
	assert.Empty(t, catalog.Issues)
	assert.NoDirExists(t, l.dir("weather"))
}

// A default-project file that migration recorded for an unsettled
// workspace label does not load on an install that had workspaces. On one
// that had none it loads, and a caller whose only role in the default
// project is the fallback grant neither lists nor finds it. Once a read
// finds its label removed, the record ends, and the file loads for
// everyone even when the label is added back.
func TestProjectLookupUnsettledFiles(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	// gone is also a service DAG, which the saved service listing serves.
	labelled := "labels:\n  - workspace: gone\nrestart_policy: always\n" + projectDAG
	typo := filepath.Join(l.dags, "typo.yaml")
	gone := filepath.Join(l.dags, "gone.yaml")
	for _, path := range []string{typo, gone} {
		require.NoError(t, os.WriteFile(path, []byte(labelled), 0o600))
	}
	writeDAG(t, filepath.Join(l.dags, "plain.yaml"))
	l.inPlace.unsettled = map[string]unsettledFixture{
		typo: {label: "workspace=nowhere"},
		gone: {label: "workspace=gone", hideOnly: true},
	}
	def, err := l.owners.registry.Get(t.Context(), project.DefaultName)
	require.NoError(t, err)
	fallback := auth.ProjectGrant{ProjectID: def.ID, Role: auth.RoleViewer, Fallback: true}
	callers := map[string]context.Context{
		"scheduler": t.Context(),
		"real grant": auth.WithUser(t.Context(), &auth.User{Role: auth.RoleViewer,
			WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}},
			ProjectGrants:   []auth.ProjectGrant{{ProjectID: def.ID, Role: auth.RoleViewer}}}),
		"admin": auth.WithUser(t.Context(), &auth.User{Role: auth.RoleAdmin, ProjectGrants: []auth.ProjectGrant{fallback}}),
	}
	fallbackOnly := auth.WithUser(t.Context(), &auth.User{Role: auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}},
		ProjectGrants:   []auth.ProjectGrant{fallback}})
	store := l.store(project.DefaultName)

	listed := func(ctx context.Context) ([]string, []string) {
		t.Helper()
		catalog, err := store.Catalog(ctx)
		require.NoError(t, err)
		var names []string
		for _, item := range catalog.Items {
			names = append(names, item.ID)
		}
		return names, catalog.Issues
	}

	for name, ctx := range callers {
		names, issues := listed(ctx)
		assert.ElementsMatch(t, []string{"gone", "plain"}, names, name)
		require.Len(t, issues, 1, name)
		assert.Contains(t, issues[0], `"workspace=nowhere"`, name)
		_, err := store.Get(ctx, "gone")
		assert.NoError(t, err, name)
		_, err = store.Get(ctx, "typo")
		assert.ErrorContains(t, err, `does not load: migration could not place its workspace label "workspace=nowhere"`, name)
	}

	names, _ := listed(fallbackOnly)
	assert.Equal(t, []string{"plain"}, names)
	for _, target := range []string{"gone", gone} {
		_, err := store.Get(fallbackOnly, target)
		assert.ErrorIs(t, err, persis.ErrDAGNotFound, target)
		assert.NotContains(t, err.Error(), "workspace", "a hidden file is not found, as one that does not exist")
	}
	_, err = store.Get(fallbackOnly, "plain")
	assert.NoError(t, err)

	// A nested file, reached only by path, is hidden the same way.
	nested := filepath.Join(l.dags, "sub", "nested.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
	require.NoError(t, os.WriteFile(nested, []byte(labelled), 0o600))
	l.inPlace.unsettled[nested] = unsettledFixture{label: "workspace=gone", hideOnly: true}
	_, err = store.Get(fallbackOnly, nested)
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)
	_, err = store.Get(t.Context(), nested)
	assert.NoError(t, err, "a dag.run step reaches it by path")
	services, ok := store.SavedServiceDAGs(fallbackOnly)
	require.True(t, ok)
	assert.Empty(t, services)
	services, ok = store.SavedServiceDAGs(t.Context())
	require.True(t, ok)
	require.Len(t, services, 1, "the blocked typo is left out for every caller")
	assert.Equal(t, "gone", services[0].ID)

	// A label that now names a project keeps the record until the file
	// moves into that project.
	require.NoError(t, os.WriteFile(typo, []byte("labels:\n  - workspace: weather\n"+projectDAG), 0o600))
	_, err = store.Get(t.Context(), "typo")
	assert.ErrorContains(t, err, "does not load")
	_, issues := listed(t.Context())
	assert.Len(t, issues, 1)

	// A file that does not build keeps its record.
	require.NoError(t, os.WriteFile(gone, []byte("labels:\n  - workspace: gone\ntimeout_sec: abc\n"+projectDAG), 0o600))
	names, _ = listed(fallbackOnly)
	assert.Equal(t, []string{"plain"}, names)

	for _, path := range []string{typo, gone} {
		writeDAG(t, path)
	}
	names, issues = listed(fallbackOnly)
	assert.ElementsMatch(t, []string{"gone", "plain", "typo"}, names)
	assert.Empty(t, issues)
	for _, target := range []string{"gone", "typo", typo} {
		_, err := store.Get(fallbackOnly, target)
		assert.NoError(t, err, target)
	}

	for _, path := range []string{typo, gone} {
		require.NoError(t, os.WriteFile(path, []byte(labelled), 0o600))
	}
	names, issues = listed(fallbackOnly)
	assert.ElementsMatch(t, []string{"gone", "plain", "typo"}, names)
	assert.Empty(t, issues)
	for _, target := range []string{"gone", "typo"} {
		_, err := store.Get(fallbackOnly, target)
		assert.NoError(t, err, target)
	}
}

// A default-project file whose workspace label names a project made from a
// v2 workspace, by the project's name or by the workspace's, does not load
// for anyone, and the error names the project and how to fix it. The same
// label on a file that runs in place as that project's is its own.
func TestProjectLookupMigratedLabel(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	l.inPlace.migrated = map[string]string{"forecast": "weather", "weather": "weather"}
	byWorkspace := filepath.Join(l.dags, "by-workspace.yaml")
	byName := filepath.Join(l.dags, "by-name.yaml")
	inPlace := filepath.Join(l.dags, "in-place.yaml")
	for path, label := range map[string]string{byWorkspace: "forecast", byName: "weather", inPlace: "forecast"} {
		require.NoError(t, os.WriteFile(path, []byte("labels:\n  - workspace: "+label+"\n"+projectDAG), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(l.dags, "other.yaml"),
		[]byte("labels:\n  - workspace: nowhere\n"+projectDAG), 0o600))
	l.inPlace.files = map[string][]string{"weather": {inPlace}}
	store := l.store(project.DefaultName)

	for _, target := range []string{"by-workspace", "by-name", byName} {
		_, err := store.GetMetadata(t.Context(), target)
		require.ErrorIs(t, err, persis.ErrDAGBlocked, target)
		assert.ErrorContains(t, err, `its workspace label names project "weather"; move the file to `+
			filepath.Join(l.projects, "weather")+string(filepath.Separator)+
			" or remove the workspace label from its first document", target)
	}
	catalog, err := store.Catalog(t.Context())
	require.NoError(t, err)
	var names []string
	for _, item := range catalog.Items {
		names = append(names, item.ID)
	}
	assert.NotContains(t, names, "by-workspace")
	assert.NotContains(t, names, "by-name")
	assert.Contains(t, names, "other")
	assert.Len(t, catalog.Issues, 2)
	_, err = l.store("weather").Get(t.Context(), inPlace)
	assert.NoError(t, err)

	writeDAG(t, byWorkspace)
	_, err = store.GetMetadata(t.Context(), "by-workspace")
	assert.NoError(t, err, "removing the label fixes it")
}

func TestOwnersOf(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	unregistered := filepath.Join(l.projects, "scripts", "x.yaml")
	for path, want := range map[string]Owner{
		filepath.Join(l.dags, "a.yaml"):                {Project: project.DefaultName},
		filepath.Join(l.dir("weather"), "a.yaml"):      {Project: "weather"},
		filepath.Join(l.dir("weather"), "b", "a.yml"):  {Project: "weather"},
		filepath.Join(l.library, "a.yaml"):             {Library: true},
		unregistered:                                   {},
		filepath.Join(l.projects, "default", "a.yaml"): {},
		filepath.Join(l.projects, "a.yaml"):            {},
		filepath.Join(t.TempDir(), "a.yaml"):           {},
	} {
		got, err := l.owners.Of(t.Context(), path)
		require.NoError(t, err)
		assert.Equal(t, want, got, path)
	}
}

// The default project's DAG directory is paths.dags_dir only, so it does
// not reach a directory named default in paths.projects_dir.
func TestProjectLookupProjectsDirDefault(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	stray := writeDAG(t, filepath.Join(l.projects, "default", "stray.yaml"))
	store := l.store(project.DefaultName)

	for _, target := range []string{stray, "../projects/default/stray.yaml"} {
		_, err := store.Get(t.Context(), target)
		assert.ErrorContains(t, err, `is in neither project "default" nor the library`, target)
	}
}

// A project whose DAG directory is a symbolic link, as to a checkout, finds
// its own DAGs once the link resolves. Other projects still cannot reach
// them.
func TestProjectLookupLinkedProjectDir(t *testing.T) {
	t.Parallel()

	l := newProjectLayout(t)
	checkout := t.TempDir()
	forecast := writeDAG(t, filepath.Join(checkout, "forecast.yaml"))
	require.NoError(t, os.Remove(l.dir("weather")))
	symlinkOrSkip(t, checkout, l.dir("weather"))

	for _, recursive := range []bool{false, true} {
		weather := l.store("weather", WithRecursiveDiscovery(recursive))
		catalog, err := weather.Catalog(t.Context())
		require.NoError(t, err)
		require.Len(t, catalog.Items, 1)
		assert.Equal(t, sameAs(t, forecast), sourcePath(t, weather, "forecast"))
		assert.Equal(t, sameAs(t, forecast), sourcePath(t, weather, filepath.Join(l.dir("weather"), "forecast.yaml")))
	}
	_, err := l.store("day-ahead").Get(t.Context(), filepath.Join(l.dir("weather"), "forecast.yaml"))
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)
}

// A root that links to a directory not yet made counts once the directory
// exists, without a restart.
func TestOwnersOfRootMadeLater(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	target := filepath.Join(root, "shared")
	library := filepath.Join(root, "library")
	symlinkOrSkip(t, target, library)
	owners := NewOwners(OwnerDirs{DAGsDir: filepath.Join(root, "dags"), Library: library}, nil, nil)
	got, err := owners.Of(t.Context(), filepath.Join(library, "ABC.yaml"))
	require.NoError(t, err)
	require.Equal(t, Owner{Library: true}, got)

	file := writeDAG(t, filepath.Join(target, "ABC.yaml"))
	got, err = owners.Of(t.Context(), file)
	require.NoError(t, err)
	assert.Equal(t, Owner{Library: true}, got)
}
