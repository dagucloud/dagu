// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const namespaceDAG = "steps:\n  - run: echo ok\n"

// namespaceLayout is an install with the default namespace's DAG directory,
// two registered namespaces, and the library.
type namespaceLayout struct {
	dags       string
	namespaces string
	library    string
	registry   namespace.Registry
	inPlace    *inPlaceFixture
	owners     *Owners
}

// inPlaceFixture stands for the registry's records of the files that run in
// place, by namespace name, and of the files with an unsettled workspace
// label, by path.
type inPlaceFixture struct {
	files     map[string][]string
	unsettled map[string]namespace.UnsettledFile
	// migrated maps a workspace label value to the namespace made from a v2
	// workspace that it names.
	migrated map[string]string
}

func (f *inPlaceFixture) Unsettled(_ context.Context, path string) (namespace.UnsettledFile, bool, error) {
	for file, record := range f.unsettled {
		if resolved, err := resolveExisting(file); err == nil && resolved == path {
			return record, true, nil
		}
	}
	return namespace.UnsettledFile{}, false, nil
}

func (f *inPlaceFixture) EndUnsettled(_ context.Context, path string) error {
	for file := range f.unsettled {
		if resolved, err := resolveExisting(file); err == nil && resolved == path {
			delete(f.unsettled, file)
		}
	}
	return nil
}

func (f *inPlaceFixture) MigratedNamespace(_ context.Context, label string) (string, error) {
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

func newNamespaceLayout(t *testing.T) *namespaceLayout {
	t.Helper()
	root := t.TempDir()
	l := &namespaceLayout{
		dags:       filepath.Join(root, "dags"),
		namespaces: filepath.Join(root, "namespaces"),
		library:    filepath.Join(root, "library"),
		inPlace:    &inPlaceFixture{files: map[string][]string{}},
	}
	registry := namespaceregistry.New(filepath.Join(root, "data"))
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	for _, name := range []string{"weather", "day-ahead"} {
		_, err := registry.Create(t.Context(), namespace.CreateInput{Name: name})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(l.namespaces, name), 0o750))
	}
	require.NoError(t, os.MkdirAll(l.dags, 0o750))
	require.NoError(t, os.MkdirAll(l.library, 0o750))
	l.registry = registry
	l.owners = NewOwners(OwnerDirs{DAGsDir: l.dags, NamespacesDir: l.namespaces, Library: l.library}, registry, l.inPlace)
	return l
}

// dir returns the DAG directory of the namespace called name.
func (l *namespaceLayout) dir(name string) string {
	if name == namespace.DefaultName {
		return l.dags
	}
	return filepath.Join(l.namespaces, name)
}

// store opens the DAG store of the namespace called name, as the namespace's
// stores open it.
func (l *namespaceLayout) store(name string, opts ...Option) *Store {
	return NewStore(l.dir(name), append([]Option{
		WithSearchPaths([]string{l.library}),
		WithSkipRoots([]string{l.dags, l.namespaces, l.library}),
		WithSkipExamples(true),
		WithNamespace(name, l.owners),
	}, opts...)...)
}

func writeDAG(t *testing.T, path string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(namespaceDAG), 0o600))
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

// A name resolves in the caller's namespace, then in the library, so a
// namespace DAG shadows a library DAG of the same name for that namespace only.
func TestNamespaceLookupNamespaceThenLibrary(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	own := writeDAG(t, filepath.Join(l.dir("weather"), "ABC.yaml"))
	shared := writeDAG(t, filepath.Join(l.library, "ABC.yaml"))
	onlyShared := writeDAG(t, filepath.Join(l.library, "cleanup.yaml"))

	for _, recursive := range []bool{false, true} {
		weather := l.store("weather", WithRecursiveDiscovery(recursive))
		assert.Equal(t, sameAs(t, own), sourcePath(t, weather, "ABC"))
		assert.Equal(t, sameAs(t, onlyShared), sourcePath(t, weather, "cleanup"))
		assert.Equal(t, sameAs(t, shared), sourcePath(t, l.store("day-ahead", WithRecursiveDiscovery(recursive)), "ABC"))
	}
	// A path into the library reaches the library DAG even where a namespace
	// DAG has its name.
	assert.Equal(t, sameAs(t, shared), sourcePath(t, l.store("weather"), shared))
}

// A target in neither the caller's namespace nor the library is a load error
// that names both; one in another namespace names that namespace instead.
func TestNamespaceLookupRefusesOtherNamespaces(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	forecast := writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	dayAhead := l.store("day-ahead")

	_, err := dayAhead.Get(t.Context(), "forecast")
	require.ErrorIs(t, err, persis.ErrDAGNotFound)
	assert.EqualError(t, err, `DAG forecast is in neither namespace "day-ahead" nor the library`)

	for _, target := range []string{forecast, "../weather/forecast.yaml"} {
		_, err = dayAhead.Get(t.Context(), target)
		require.ErrorIs(t, err, persis.ErrDAGNotFound)
		assert.ErrorContains(t, err, `belongs to namespace "weather"; namespace "day-ahead" runs only its own DAGs and library DAGs`)
	}

	outside := writeDAG(t, filepath.Join(t.TempDir(), "outside.yaml"))
	_, err = dayAhead.Get(t.Context(), outside)
	assert.ErrorContains(t, err, `is in neither namespace "day-ahead" nor the library`)
}

// A caller whose file lies in a directory that belongs to no namespace, such
// as a temporary directory, finds a DAG of that directory by name, as v2
// does. A namespace's caller still reaches no such file.
func TestNamespaceLookupCallerOutsideNamespaces(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	outside := t.TempDir()
	child := writeDAG(t, filepath.Join(outside, "child.yaml"))

	store := l.store(namespace.DefaultName, WithSearchPaths([]string{outside, l.library}))
	assert.Equal(t, sameAs(t, child), sourcePath(t, store, "child"))

	weather := writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	store = l.store("weather", WithSearchPaths([]string{filepath.Dir(weather), l.library}))
	_, err := store.Get(t.Context(), child)
	assert.ErrorContains(t, err, `is in neither namespace "weather" nor the library`)
}

// A relative search directory, as the "." of a queued run that has no
// file, is the process's working directory, which no caller chose, so the
// lookup does not take a DAG file from it. Not parallel: it changes the
// working directory.
func TestNamespaceLookupRelativeSearchPath(t *testing.T) {
	l := newNamespaceLayout(t)
	outside := t.TempDir()
	writeDAG(t, filepath.Join(outside, "child.yaml"))
	t.Chdir(outside)

	_, err := l.store(namespace.DefaultName, WithSearchPaths([]string{".", l.library})).Get(t.Context(), "child")
	require.ErrorIs(t, err, persis.ErrDAGNotFound)
}

// The default namespace's DAG directory may hold the other DAG roots. Files
// there belong to the innermost root, so the default namespace does not reach
// by path a namespace's DAG, or a file in paths.namespaces_dir that no namespace
// owns.
func TestNamespaceLookupNestedRoots(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	l := &namespaceLayout{
		dags:       dags,
		namespaces: filepath.Join(dags, "namespaces"),
		library:    filepath.Join(dags, "library"),
		inPlace:    &inPlaceFixture{files: map[string][]string{}},
	}
	registry := namespaceregistry.New(filepath.Join(root, "data"))
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	_, err = registry.Create(t.Context(), namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	l.owners = NewOwners(OwnerDirs{DAGsDir: l.dags, NamespacesDir: l.namespaces, Library: l.library}, registry, nil)
	forecast := writeDAG(t, filepath.Join(l.namespaces, "weather", "forecast.yaml"))
	shared := writeDAG(t, filepath.Join(l.library, "ABC.yaml"))

	store := l.store(namespace.DefaultName)
	_, err = store.Get(t.Context(), forecast)
	assert.ErrorContains(t, err, `belongs to namespace "weather"; namespace "default"`)
	assert.Equal(t, sameAs(t, shared), sourcePath(t, store, "ABC"))

	for _, rel := range []string{"scripts/x.yaml", "loose.yaml", "default/stray.yaml"} {
		file := writeDAG(t, filepath.Join(l.namespaces, filepath.FromSlash(rel)))
		_, err = store.Get(t.Context(), file)
		assert.ErrorContains(t, err, `is in neither namespace "default" nor the library`, rel)
	}
}

// No lookup follows a symbolic link out of the namespace's DAG directory,
// whatever dag_discovery.symlinks says. A path target is checked once its
// links resolve.
func TestNamespaceLookupSymlinks(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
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
			assert.ErrorContains(t, err, "a namespace never follows a symbolic link out of its DAG directory")
		}
	}

	store := l.store("day-ahead", WithSymlinks(true))
	_, err := store.Get(t.Context(), filepath.Join(dir, "forecast.yaml"))
	assert.ErrorContains(t, err, `belongs to namespace "weather"`)
	assert.Equal(t, sameAs(t, shared), sourcePath(t, store, filepath.Join(dir, "shared.yaml")))
}

// A file that runs in place resolves as its namespace's, by name and by path,
// and the namespace's own file of that name wins. No other namespace reaches it,
// although it lies in the default namespace's DAG directory.
func TestNamespaceLookupInPlaceFiles(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	invoices := writeDAG(t, filepath.Join(l.dags, "invoices.yaml"))
	reports := writeDAG(t, filepath.Join(l.dags, "reports.yaml"))
	l.inPlace.files["weather"] = []string{invoices, reports}
	ownReports := writeDAG(t, filepath.Join(l.dir("weather"), "reports.yaml"))
	weather := l.store("weather")

	assert.Equal(t, sameAs(t, invoices), sourcePath(t, weather, "invoices"))
	assert.Equal(t, sameAs(t, invoices), sourcePath(t, weather, invoices))
	assert.Equal(t, sameAs(t, ownReports), sourcePath(t, weather, "reports"))
	uses, err := weather.NamesInUse(t.Context(), []string{"invoices"}, "")
	require.NoError(t, err)
	assert.Equal(t, map[string]persis.DAGNameUse{"invoices": persis.DAGNameTaken}, uses, "it is scheduled beside a file that hides it")

	for _, target := range []string{"invoices", invoices} {
		_, err := l.store(namespace.DefaultName).Get(t.Context(), target)
		assert.ErrorContains(t, err, `belongs to namespace "weather"; namespace "default"`)
	}

	// A record stays while its file is absent; the DAG is then not found.
	require.NoError(t, os.Remove(invoices))
	_, err = weather.Get(t.Context(), "invoices")
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)
}

// A namespace lists the files that run in place as its, also while its DAG
// directory does not exist, and the default namespace, whose directory holds
// them, neither lists them nor reports them. A file found anywhere in the
// namespace's DAG directory with the file name or DAG name of a file that
// runs in place ends that file's record, and the namespace lists its own
// file alone. So does a file moved there from the recorded path.
func TestNamespaceCatalogInPlaceFiles(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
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
			listed(l.store(namespace.DefaultName, WithRecursiveDiscovery(recursive))))
	}

	ownReports := writeDAG(t, filepath.Join(l.dir("weather"), "nested", "reports.yaml"))
	checks := filepath.Join(l.dir("weather"), "checks.yaml")
	require.NoError(t, os.WriteFile(checks, []byte("name: audit\n"+namespaceDAG), 0o600))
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

// A missing namespace, whose DAG directory is gone and which runs no file in
// place, has no DAGs. Its catalog is empty rather than an error, so pages
// and searches that read every namespace the caller can see still answer,
// and reading it does not make the directory again.
func TestNamespaceCatalogMissingDir(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	writeDAG(t, filepath.Join(l.dir("weather"), "forecast.yaml"))
	// A namespace keeps its DAG index in its state directory.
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

// A default-namespace file that migration recorded for an unsettled
// workspace label does not load on an install that had workspaces. On one
// that had none it loads, and a caller whose only role in the default
// namespace is the fallback grant neither lists nor finds it. Once a read
// finds its label removed, the record ends, and the file loads for
// everyone even when the label is added back.
func TestNamespaceLookupUnsettledFiles(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	// gone is also a service DAG, which the saved service listing serves.
	labelled := "labels:\n  - workspace: gone\nrestart_policy: always\n" + namespaceDAG
	typo := filepath.Join(l.dags, "typo.yaml")
	gone := filepath.Join(l.dags, "gone.yaml")
	for _, path := range []string{typo, gone} {
		require.NoError(t, os.WriteFile(path, []byte(labelled), 0o600))
	}
	writeDAG(t, filepath.Join(l.dags, "plain.yaml"))
	l.inPlace.unsettled = map[string]namespace.UnsettledFile{
		typo: {Label: "workspace=nowhere"},
		gone: {Label: "workspace=gone", HideOnly: true},
	}
	def, err := l.owners.registry.Get(t.Context(), namespace.DefaultName)
	require.NoError(t, err)
	fallback := auth.NamespaceGrant{NamespaceID: def.ID, Role: auth.RoleViewer, Fallback: true}
	callers := map[string]context.Context{
		"scheduler": t.Context(),
		"real grant": auth.WithUser(t.Context(), &auth.User{Role: auth.RoleViewer,
			WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}},
			NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: def.ID, Role: auth.RoleViewer}}}),
		"admin": auth.WithUser(t.Context(), &auth.User{Role: auth.RoleAdmin, NamespaceGrants: []auth.NamespaceGrant{fallback}}),
	}
	fallbackOnly := auth.WithUser(t.Context(), &auth.User{Role: auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}},
		NamespaceGrants: []auth.NamespaceGrant{fallback}})
	store := l.store(namespace.DefaultName)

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
	l.inPlace.unsettled[nested] = namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true}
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
	active, ok := store.SavedActiveDAGs(fallbackOnly)
	require.True(t, ok)
	assert.Empty(t, active)
	active, ok = store.SavedActiveDAGs(t.Context())
	require.True(t, ok)
	require.Len(t, active, 1, "the blocked typo is left out for every caller")
	assert.Equal(t, "gone", active[0].ID)

	// A label that now names a namespace keeps the record until the file
	// moves into that namespace.
	require.NoError(t, os.WriteFile(typo, []byte("labels:\n  - workspace: weather\n"+namespaceDAG), 0o600))
	_, err = store.Get(t.Context(), "typo")
	assert.ErrorContains(t, err, "does not load")
	_, issues := listed(t.Context())
	assert.Len(t, issues, 1)

	// A file that does not build keeps its record.
	require.NoError(t, os.WriteFile(gone, []byte("labels:\n  - workspace: gone\ntimeout_sec: abc\n"+namespaceDAG), 0o600))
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

// A file that migration could not read may have been a workspace's, so it
// does not load, and the error says why. Once it reads, a label that names
// a namespace made from a workspace keeps it from loading; once the label
// is removed, it loads.
func TestNamespaceLookupUnreadableFile(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	l.inPlace.migrated = map[string]string{"weather": "weather"}
	broken := filepath.Join(l.dags, "broken.yaml")
	require.NoError(t, os.WriteFile(broken, []byte("labels:\n  - workspace: weather\nsteps: [\n"), 0o600))
	l.inPlace.unsettled = map[string]namespace.UnsettledFile{broken: {}}
	store := l.store(namespace.DefaultName)
	const unreadable = "migration could not read the file"

	catalog, err := store.Catalog(t.Context())
	require.NoError(t, err)
	assert.Empty(t, catalog.Items)
	require.Len(t, catalog.Issues, 1)
	assert.Contains(t, catalog.Issues[0], unreadable)

	require.NoError(t, os.WriteFile(broken, []byte("labels:\n  - workspace: weather\n"+namespaceDAG), 0o600))
	_, err = store.Get(t.Context(), "broken")
	assert.ErrorIs(t, err, persis.ErrDAGBlocked)
	assert.ErrorContains(t, err, unreadable)

	require.NoError(t, os.WriteFile(broken, []byte(namespaceDAG), 0o600))
	_, err = store.Get(t.Context(), "broken")
	assert.NoError(t, err)
}

// A default-namespace file whose workspace label names a namespace made from a
// v2 workspace, by the namespace's name or by the workspace's, does not load
// for anyone, and the error names the namespace and how to fix it. The same
// label on a file that runs in place as that namespace's is its own.
func TestNamespaceLookupMigratedLabel(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	l.inPlace.migrated = map[string]string{"forecast": "weather", "weather": "weather"}
	byWorkspace := filepath.Join(l.dags, "by-workspace.yaml")
	byName := filepath.Join(l.dags, "by-name.yaml")
	inPlace := filepath.Join(l.dags, "in-place.yaml")
	for path, label := range map[string]string{byWorkspace: "forecast", byName: "weather", inPlace: "forecast"} {
		require.NoError(t, os.WriteFile(path, []byte("labels:\n  - workspace: "+label+"\n"+namespaceDAG), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(l.dags, "other.yaml"),
		[]byte("labels:\n  - workspace: nowhere\n"+namespaceDAG), 0o600))
	l.inPlace.files = map[string][]string{"weather": {inPlace}}
	store := l.store(namespace.DefaultName)

	for _, target := range []string{"by-workspace", "by-name", byName} {
		_, err := store.GetMetadata(t.Context(), target)
		require.ErrorIs(t, err, persis.ErrDAGBlocked, target)
		assert.ErrorContains(t, err, `its workspace label names namespace "weather"; move the file to `+
			filepath.Join(l.namespaces, "weather")+string(filepath.Separator)+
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

// countingRegistry counts the reads of the registry it wraps.
type countingRegistry struct {
	namespace.Registry
	reads int
}

func (r *countingRegistry) Get(ctx context.Context, name string) (namespace.Namespace, error) {
	r.reads++
	return r.Registry.Get(ctx, name)
}

func (r *countingRegistry) List(ctx context.Context) ([]namespace.Namespace, error) {
	r.reads++
	return r.Registry.List(ctx)
}

// A listing reads the registry at most once, however many of its files keep
// a workspace label that names a namespace made from a v2 workspace.
func TestNamespaceCatalogReadsRegistryOnce(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	registry := &countingRegistry{Registry: l.registry}
	l.owners = NewOwners(OwnerDirs{DAGsDir: l.dags, NamespacesDir: l.namespaces, Library: l.library}, registry, l.inPlace)
	l.inPlace.migrated = map[string]string{"forecast": "weather"}
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(t, os.WriteFile(filepath.Join(l.dir("weather"), name+".yaml"),
			[]byte("labels:\n  - workspace: forecast\n"+namespaceDAG), 0o600))
	}

	catalog, err := l.store("weather").Catalog(t.Context())
	require.NoError(t, err)
	assert.Empty(t, catalog.Issues)
	var names []string
	for _, item := range catalog.Items {
		names = append(names, item.Name)
	}
	assert.ElementsMatch(t, []string{"a", "b", "c"}, names)
	assert.Equal(t, 1, registry.reads)
}

func TestOwnersOf(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	unregistered := filepath.Join(l.namespaces, "scripts", "x.yaml")
	for path, want := range map[string]Owner{
		filepath.Join(l.dags, "a.yaml"):                  {Namespace: namespace.DefaultName},
		filepath.Join(l.dir("weather"), "a.yaml"):        {Namespace: "weather"},
		filepath.Join(l.dir("weather"), "b", "a.yml"):    {Namespace: "weather"},
		filepath.Join(l.library, "a.yaml"):               {Library: true},
		unregistered:                                     {},
		filepath.Join(l.namespaces, "default", "a.yaml"): {},
		filepath.Join(l.namespaces, "a.yaml"):            {},
		filepath.Join(t.TempDir(), "a.yaml"):             {},
	} {
		got, err := l.owners.Of(t.Context(), path)
		require.NoError(t, err)
		assert.Equal(t, want, got, path)
	}
}

// The default namespace's DAG directory is paths.dags_dir only, so it does
// not reach a directory named default in paths.namespaces_dir.
func TestNamespaceLookupNamespacesDirDefault(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	stray := writeDAG(t, filepath.Join(l.namespaces, "default", "stray.yaml"))
	store := l.store(namespace.DefaultName)

	for _, target := range []string{stray, "../namespaces/default/stray.yaml"} {
		_, err := store.Get(t.Context(), target)
		assert.ErrorContains(t, err, `is in neither namespace "default" nor the library`, target)
	}
}

// A namespace whose DAG directory is a symbolic link, as to a checkout, finds
// its own DAGs once the link resolves. Other namespaces still cannot reach
// them.
func TestNamespaceLookupLinkedNamespaceDir(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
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

// A file of the default namespace that another namespace runs in place is
// kept from every caller of the default namespace, and one with an
// unsettled workspace label from a caller whose role there is a Fallback
// grant alone, as a lookup of its DAG hides it.
func TestCheckVisible(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	for _, name := range []string{"plain", "typo", "gone", "etl"} {
		writeDAG(t, filepath.Join(l.dags, name+".yaml"))
	}
	l.inPlace.unsettled = map[string]namespace.UnsettledFile{
		filepath.Join(l.dags, "typo.yaml"): {Label: "workspace=nowhere"},
		filepath.Join(l.dags, "gone.yaml"): {Label: "workspace=gone", HideOnly: true},
	}
	l.inPlace.files["weather"] = []string{filepath.Join(l.dags, "etl.yaml")}
	def, err := l.owners.registry.Get(t.Context(), namespace.DefaultName)
	require.NoError(t, err)
	fallback := auth.NamespaceGrant{NamespaceID: def.ID, Role: auth.RoleDeveloper, Fallback: true}
	fallbackOnly := auth.WithUser(t.Context(), &auth.User{Role: auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}},
		NamespaceGrants: []auth.NamespaceGrant{fallback}})
	admin := auth.WithUser(t.Context(), &auth.User{Role: auth.RoleAdmin, NamespaceGrants: []auth.NamespaceGrant{fallback}})
	store := l.store(namespace.DefaultName)

	for _, ctx := range []context.Context{admin, fallbackOnly} {
		require.NoError(t, store.CheckVisible(ctx, "plain.yaml"))
		require.NoError(t, store.CheckVisible(ctx, "new.yaml"))
		assert.ErrorIs(t, store.CheckVisible(ctx, "etl.yaml"), persis.ErrOwnedElsewhere)
	}
	for _, file := range []string{"typo.yaml", "gone.yaml"} {
		assert.NoError(t, store.CheckVisible(admin, file))
		assert.ErrorIs(t, store.CheckVisible(fallbackOnly, file), os.ErrNotExist)
	}
}

// DAGAt names the DAG of a file of the namespace by the records alone: a
// file that another namespace runs in place, or that does not load for its
// unsettled workspace label, has none.
func TestDAGAtInNamespace(t *testing.T) {
	t.Parallel()

	l := newNamespaceLayout(t)
	for _, name := range []string{"plain", "typo", "gone", "etl"} {
		writeDAG(t, filepath.Join(l.dags, name+".yaml"))
	}
	l.inPlace.unsettled = map[string]namespace.UnsettledFile{
		filepath.Join(l.dags, "typo.yaml"): {Label: "workspace=nowhere"},
		filepath.Join(l.dags, "gone.yaml"): {Label: "workspace=gone", HideOnly: true},
	}
	l.inPlace.files["weather"] = []string{filepath.Join(l.dags, "etl.yaml")}
	store := l.store(namespace.DefaultName)

	for file, want := range map[string]string{
		"plain.yaml": "plain",
		"gone.yaml":  "gone",
		"typo.yaml":  "",
		"etl.yaml":   "",
	} {
		got, err := store.DAGAt(t.Context(), file)
		require.NoError(t, err)
		assert.Equal(t, want, got, file)
	}
}
