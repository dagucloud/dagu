// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wikiFixture is a server with namespaces on whose default wiki directory
// holds the page home and, in the v2 directory of workspace ops, the page
// runbook. Migration made namespace ops from that workspace.
type wikiFixture struct {
	cfg      *config.Config
	registry *namespaceregistry.Registry
	wikis    *namespaceWikis
	ops      namespace.Namespace
}

func newWikiFixture(t *testing.T) *wikiFixture {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Paths = config.PathsConfig{
		DAGsDir:       filepath.Join(root, "dags"),
		NamespacesDir: filepath.Join(root, "namespaces"),
		DataDir:       filepath.Join(root, "data"),
		WikiDir:       filepath.Join(root, "dags", "wiki"),
	}
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	ops, err := registry.Create(t.Context(), namespace.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)

	shared, err := newWikiStore(cfg)
	require.NoError(t, err)
	require.NoError(t, shared.Create(t.Context(), "home", "needle [[runbook]]"))
	require.NoError(t, shared.Create(t.Context(), "ops/runbook", "needle [[home]]"))
	return &wikiFixture{
		cfg:      cfg,
		registry: registry,
		wikis:    newNamespaceWikis(cfg, registry, shared),
		ops:      ops,
	}
}

func (f *wikiFixture) wiki(t *testing.T, p namespace.Namespace) wiki.PageStore {
	t.Helper()
	store, err := f.wikis.storeOf(t.Context(), p)
	require.NoError(t, err)
	return store
}

func (f *wikiFixture) defaultWiki(t *testing.T) wiki.PageStore {
	t.Helper()
	return f.wiki(t, namespace.Namespace{Name: namespace.DefaultName})
}

func flatIDs(t *testing.T, store wiki.PageStore) []string {
	t.Helper()
	result, err := store.ListFlat(t.Context(), wiki.ListPagesOptions{Page: 1, PerPage: 100})
	require.NoError(t, err)
	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestDefaultWikiLeavesOutMigratedNamespaces(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	ctx := t.Context()
	store := f.defaultWiki(t)

	assert.Equal(t, []string{"home"}, flatIDs(t, store))

	_, err := store.Get(ctx, "ops/runbook")
	require.ErrorIs(t, err, wiki.ErrPageNotFound)

	search, err := store.Search(ctx, "needle")
	require.NoError(t, err)
	require.Len(t, search, 1)
	assert.Equal(t, "home", search[0].ID)

	// The directory belongs to ops in any case, so no write of the default
	// namespace reaches it.
	for _, id := range []string{"ops/new", "OPS/new"} {
		require.ErrorIs(t, store.Create(ctx, id, "x"), wiki.ErrPagePathConflict, id)
	}
	require.ErrorIs(t, store.Rename(ctx, "home", "ops/home"), wiki.ErrPagePathConflict)
	deleted, failed, err := store.DeleteBatch(ctx, []string{"ops"})
	require.NoError(t, err)
	assert.Empty(t, deleted)
	require.Len(t, failed, 1)
	assert.FileExists(t, filepath.Join(f.cfg.Paths.WikiDir, "ops", "runbook.md"))
}

// teamNamespace registers namespace Team, which migration made from workspace
// Team, whose directory is spelled team on disk.
func (f *wikiFixture) teamNamespace(t *testing.T) namespace.Namespace {
	t.Helper()
	team, err := f.registry.Create(t.Context(), namespace.CreateInput{Name: "Team", MigratedFrom: "Team"})
	require.NoError(t, err)
	dir := filepath.Join(f.cfg.Paths.WikiDir, "team")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.md"), []byte("needle\n"), 0o600))
	return team
}

func TestDefaultWikiLeavesOutMigratedRootInAnyCase(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	ctx := t.Context()
	f.teamNamespace(t)
	store := f.defaultWiki(t)

	assert.Equal(t, []string{"home"}, flatIDs(t, store))
	search, err := store.SearchCursor(ctx, wiki.SearchPagesOptions{Query: "needle", Limit: 10, MatchLimit: 1})
	require.NoError(t, err)
	require.Len(t, search.Items, 1)
	assert.Equal(t, "home", search.Items[0].ID)
	_, err = store.SearchMatches(ctx, "runbook", wiki.SearchPageMatchesOptions{Query: "needle", Limit: 1, PathPrefix: "/ops/"})
	require.ErrorIs(t, err, wiki.ErrPageNotFound)
}

func TestMigratedNamespaceWikiFindsRootInAnyCase(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	if !fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
		t.Skip("the file system tells team from Team")
	}
	ctx := t.Context()
	store := f.wiki(t, f.teamNamespace(t))

	assert.Equal(t, []string{"plan"}, flatIDs(t, store))
	search, err := store.SearchCursor(ctx, wiki.SearchPagesOptions{Query: "needle", Limit: 10, MatchLimit: 1})
	require.NoError(t, err)
	require.Len(t, search.Items, 1)
	assert.Equal(t, "plan", search.Items[0].ID)
	_, err = store.Get(ctx, "plan")
	require.NoError(t, err)
}

// TestMigratedNamespaceWikiRootMatchesCase: where the file system tells case
// apart, team/ is another directory than Team/, so it is not Team's wiki,
// as v2 matched workspace directories exactly.
func TestMigratedNamespaceWikiRootMatchesCase(t *testing.T) {
	f := newWikiFixture(t)
	if fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
		t.Skip("the file system does not tell team from Team")
	}
	store := f.wiki(t, f.teamNamespace(t))

	assert.Empty(t, flatIDs(t, store))
	_, err := store.Get(t.Context(), "plan")
	require.ErrorIs(t, err, wiki.ErrPageNotFound)
}

func TestMigratedNamespaceWikiStaysInPlace(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	ctx := t.Context()
	store := f.wiki(t, f.ops)

	assert.Equal(t, []string{"runbook"}, flatIDs(t, store))
	page, err := store.Get(ctx, "runbook")
	require.NoError(t, err)
	assert.Equal(t, "runbook", page.ID)

	require.NoError(t, store.Create(ctx, "notes", "x"))
	assert.FileExists(t, filepath.Join(f.cfg.Paths.WikiDir, "ops", "notes.md"))
	assert.Equal(t, []string{"home"}, flatIDs(t, f.defaultWiki(t)))
}

func TestMigratedNamespaceUsesItsOwnWikiOnceItExists(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	ownDir := filepath.Join(f.cfg.Paths.NamespacesDir, "ops", "wiki")
	require.NoError(t, os.MkdirAll(ownDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(ownDir, "moved.md"), []byte("x\n"), 0o600))

	assert.Equal(t, []string{"moved"}, flatIDs(t, f.wiki(t, f.ops)))
	assert.Equal(t, []string{"home"}, flatIDs(t, f.defaultWiki(t)))
}

// TestMovedWikiKeepsHistory moves the v2 directory of ops to its own wiki
// directory, as an admin would. Its page keeps its revision and attachment,
// which lived outside that directory.
func TestMovedWikiKeepsHistory(t *testing.T) {
	f := newWikiFixture(t)
	ctx := t.Context()
	inPlace := f.wiki(t, f.ops)
	require.NoError(t, inPlace.Update(ctx, "runbook", "v2"))
	_, err := inPlace.PutAttachment(ctx, "runbook", "diagram.png", strings.NewReader("png"))
	require.NoError(t, err)

	moveOpsWiki(t, f)
	store := f.wiki(t, f.ops)

	revisions, err := store.ListRevisions(ctx, "runbook")
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	revision, err := store.GetRevision(ctx, "runbook", revisions[0].Rev)
	require.NoError(t, err)
	assert.Equal(t, "needle [[home]]", revision.Content)
	file, _, err := store.OpenAttachment(ctx, "runbook", "diagram.png")
	require.NoError(t, err)
	data, err := io.ReadAll(file)
	require.NoError(t, file.Close())
	require.NoError(t, err)
	assert.Equal(t, "png", string(data))
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.WikiDir, ".attachments"))
}

func moveOpsWiki(t *testing.T, f *wikiFixture) {
	t.Helper()
	moveWiki(t, f, "ops", "ops")
}

// moveWiki moves the v2 directory dir to the wiki directory of namespace
// name, as an admin would.
func moveWiki(t *testing.T, f *wikiFixture, dir, name string) {
	t.Helper()
	ownDir := filepath.Join(f.cfg.Paths.NamespacesDir, name, "wiki")
	require.NoError(t, os.MkdirAll(filepath.Dir(ownDir), 0o750))
	require.NoError(t, os.Rename(filepath.Join(f.cfg.Paths.WikiDir, dir), ownDir))
}

// TestMovedWikiKeepsHistoryInAnyCase moves the directory of namespace Team,
// spelled team on disk, where the file system ignores case. The move finds
// the history kept under team/ although that directory is gone by then.
func TestMovedWikiKeepsHistoryInAnyCase(t *testing.T) {
	f := newWikiFixture(t)
	if !fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
		t.Skip("the file system tells team from Team")
	}
	ctx := t.Context()
	team := f.teamNamespace(t)
	require.NoError(t, f.wiki(t, team).Update(ctx, "plan", "v2"))

	moveWiki(t, f, "team", team.Name)
	// The next open reads the wiki directory anew, as after a restart.
	f.wikis.checkedAt = time.Time{}

	revisions, err := f.wiki(t, team).ListRevisions(ctx, "plan")
	require.NoError(t, err)
	assert.Len(t, revisions, 1)
}

// TestWikiPagesLeftBehindAreLogged leaves a page in the v2 directory of ops
// after its own wiki directory exists. That page shows in no wiki, so the
// server names the directory in a warning.
func TestWikiPagesLeftBehindAreLogged(t *testing.T) {
	f := newWikiFixture(t)
	moveOpsWiki(t, f)
	left := filepath.Join(f.cfg.Paths.WikiDir, "ops")
	require.NoError(t, os.MkdirAll(left, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(left, "old.md"), []byte("x\n"), 0o600))

	var logs bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(
		logger.WithWriter(&logs), logger.WithQuiet(), logger.WithFormat("json")))
	store, err := f.wikis.storeOf(ctx, f.ops)
	require.NoError(t, err)

	assert.Equal(t, []string{"runbook"}, flatIDs(t, store))
	assert.Equal(t, []string{"home"}, flatIDs(t, f.defaultWiki(t)))
	var entry struct {
		Msg   string `json:"msg"`
		Dir   string `json:"dir"`
		Count int    `json:"count"`
	}
	require.NoError(t, json.Unmarshal(logs.Bytes(), &entry), logs.String())
	assert.Contains(t, entry.Msg, "Wiki pages left in the v2 directory")
	assert.Equal(t, left, entry.Dir)
	assert.Equal(t, 1, entry.Count)
}

// TestMovedWikiLeavesOtherCase moves ops while a directory whose name
// differs from ops only in case holds other pages: those of namespace Ops2,
// migrated from workspace Ops, or those of a default-wiki folder OPS, which
// v2 kept apart from workspace ops. On a file system that tells case apart,
// neither directory is ops's, so its pages and history stay, and no warning
// counts them as pages ops left behind.
func TestMovedWikiLeavesOtherCase(t *testing.T) {
	for name, otherWiki := range map[string]func(t *testing.T, f *wikiFixture) wiki.PageStore{
		"namespace": func(t *testing.T, f *wikiFixture) wiki.PageStore {
			other, err := f.registry.Create(t.Context(), namespace.CreateInput{Name: "Ops2", MigratedFrom: "Ops"})
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.WikiDir, "Ops"), 0o750))
			return f.wiki(t, other)
		},
		// Pages under OPS/ written through the shared store, as v2's
		// default wiki wrote them.
		"folder": func(_ *testing.T, f *wikiFixture) wiki.PageStore {
			return &wikiView{store: f.wikis.shared, root: "OPS"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWikiFixture(t)
			if fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
				t.Skip("the file system does not tell ops from OPS")
			}
			ctx := t.Context()
			other := otherWiki(t, f)
			require.NoError(t, other.Create(ctx, "plan", "v1"))
			require.NoError(t, other.Update(ctx, "plan", "v2"))
			_, err := other.PutAttachment(ctx, "plan", "diagram.png", strings.NewReader("png"))
			require.NoError(t, err)
			require.NoError(t, f.wiki(t, f.ops).Update(ctx, "runbook", "v2"))

			moveOpsWiki(t, f)
			// The next open reads the wiki directory anew, as after a restart,
			// and finds only the other directory left.
			f.wikis.checkedAt = time.Time{}
			var logs bytes.Buffer
			logCtx := logger.WithLogger(ctx, logger.NewLogger(logger.WithWriter(&logs), logger.WithQuiet()))
			store, err := f.wikis.storeOf(logCtx, f.ops)
			require.NoError(t, err)

			moved, err := store.ListRevisions(ctx, "runbook")
			require.NoError(t, err)
			assert.Len(t, moved, 1)
			revisions, err := other.ListRevisions(ctx, "plan")
			require.NoError(t, err)
			assert.Len(t, revisions, 1)
			file, _, err := other.OpenAttachment(ctx, "plan", "diagram.png")
			require.NoError(t, err)
			require.NoError(t, file.Close())
			assert.Equal(t, []string{"plan"}, flatIDs(t, other))
			assert.NotContains(t, logs.String(), "Wiki pages left")
		})
	}
}

// TestNamespaceOfOtherCaseWithoutFolderStartsEmpty registers namespace Ops2
// from workspace Ops, which had no wiki directory, beside ops, which has
// one. The in-place wiki of Ops2 must not adopt ops's directory: it starts
// empty, and its pages land in a directory of its own.
func TestNamespaceOfOtherCaseWithoutFolderStartsEmpty(t *testing.T) {
	f := newWikiFixture(t)
	if fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
		t.Skip("the file system does not tell ops from Ops")
	}
	ctx := t.Context()
	other, err := f.registry.Create(ctx, namespace.CreateInput{Name: "Ops2", MigratedFrom: "Ops"})
	require.NoError(t, err)
	otherWiki := f.wiki(t, other)

	assert.Empty(t, flatIDs(t, otherWiki))
	_, err = otherWiki.Get(ctx, "runbook")
	require.ErrorIs(t, err, wiki.ErrPageNotFound)
	require.NoError(t, otherWiki.Create(ctx, "plan", "x"))
	assert.FileExists(t, filepath.Join(f.cfg.Paths.WikiDir, "Ops", "plan.md"))
	assert.Equal(t, []string{"runbook"}, flatIDs(t, f.wiki(t, f.ops)))
}

// TestNamespaceWikiInDAGDirectory proves that a namespace's pages live in wiki/
// of its DAG directory, and that its revisions and page metadata stay out of
// the namespaces directory.
func TestNamespaceWikiInDAGDirectory(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	ctx := t.Context()
	weather, err := f.registry.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	dagsDir := filepath.Join(f.cfg.Paths.NamespacesDir, "weather")
	require.NoError(t, os.MkdirAll(dagsDir, 0o750))

	store := f.wiki(t, weather)
	require.NoError(t, store.Create(ctx, "forecast", "v1"))
	require.NoError(t, store.Update(ctx, "forecast", "v2"))

	revisions, err := store.ListRevisions(ctx, "forecast")
	require.NoError(t, err)
	assert.Len(t, revisions, 1)
	var files []string
	require.NoError(t, filepath.WalkDir(dagsDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dagsDir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	}))
	assert.Equal(t, []string{"wiki/forecast.md"}, files)
	assert.Equal(t, []string{"home"}, flatIDs(t, f.defaultWiki(t)))
}

// A namespace without its DAG directory, such as a missing one, has a wiki
// with no pages, so its wiki page and searches of every namespace answer. A
// write fails rather than make the directory again.
func TestNamespaceWikiNeedsDAGDirectory(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	weather, err := f.registry.Create(t.Context(), namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	store := f.wikis.namespaceStore(weather)
	ctx := t.Context()

	assert.Empty(t, flatIDs(t, store))
	tree, err := store.List(ctx, wiki.ListPagesOptions{Page: 1, PerPage: 100})
	require.NoError(t, err)
	assert.Empty(t, tree.Items)
	found, err := store.SearchCursor(ctx, wiki.SearchPagesOptions{Query: "needle", Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, found.Items)
	_, err = store.Get(ctx, "home")
	assert.ErrorIs(t, err, wiki.ErrPageNotFound)

	require.ErrorIs(t, store.Create(ctx, "home", "text"), os.ErrNotExist)
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather"))
}

// A namespace whose DAG directory goes away after its wiki was opened, as
// when it is renamed while the server runs, has no pages either, and a
// write does not make the directory again.
func TestNamespaceWikiAfterDAGDirectoryGoes(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	weather, err := f.registry.Create(t.Context(), namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	dir := filepath.Join(f.cfg.Paths.NamespacesDir, "weather")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	store := f.wikis.namespaceStore(weather)
	ctx := t.Context()
	require.NoError(t, store.Create(ctx, "forecast", "text"))
	require.NoError(t, os.RemoveAll(dir))

	assert.Empty(t, flatIDs(t, store))
	_, err = store.Get(ctx, "forecast")
	assert.ErrorIs(t, err, wiki.ErrPageNotFound)
	require.ErrorIs(t, store.Create(ctx, "home", "text"), os.ErrNotExist)
	assert.NoDirExists(t, dir)
}

// TestWikiLinksResolveInPageNamespace links home in the default namespace to
// runbook, and runbook in ops to home. Each link names a page of its own
// namespace, so ops gets a home that links back, and neither namespace's pages
// link into the other.
func TestWikiLinksResolveInPageNamespace(t *testing.T) {
	t.Parallel()

	f := newWikiFixture(t)
	ctx := t.Context()
	opsWiki := f.wiki(t, f.ops)
	require.NoError(t, opsWiki.Create(ctx, "home", "[[runbook]]"))

	backlinkIDs := func(store wiki.PageStore, target string) []string {
		results, err := store.Backlinks(ctx, target, "")
		require.NoError(t, err)
		ids := []string{}
		for _, m := range results {
			ids = append(ids, m.ID)
		}
		return ids
	}
	assert.Equal(t, []string{"home"}, backlinkIDs(opsWiki, "runbook"))
	assert.Equal(t, []string{"runbook"}, backlinkIDs(opsWiki, "home"))
	assert.Empty(t, backlinkIDs(f.defaultWiki(t), "home"))
	assert.Equal(t, []string{"home"}, backlinkIDs(f.defaultWiki(t), "runbook"))
}

// TestInPlacePages proves that a migrated namespace's in-place wiki folder
// counts as holding pages until its last page goes, also once the namespace
// has a wiki of its own, since the default wiki would then show them.
func TestInPlacePages(t *testing.T) {
	f := newWikiFixture(t)
	ctx := t.Context()
	holds := func() bool {
		held, err := f.wikis.InPlacePages(ctx, f.ops)
		require.NoError(t, err)
		return held
	}

	assert.True(t, holds())
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.NamespacesDir, "ops", "wiki"), 0o750))
	assert.True(t, holds())

	inPlace := &wikiView{store: f.wikis.shared, root: "ops"}
	require.NoError(t, inPlace.Delete(ctx, "runbook"))
	assert.False(t, holds())

	// A page another process writes counts at once, not once the store
	// checks the folder again.
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.WikiDir, "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.WikiDir, "ops", "plan.md"), []byte("v1"), 0o600))
	assert.True(t, holds())
}

// TestInPlacePagesInOtherCase: a page whose file ends in .MD counts, as a
// file system that ignores case finds it for a read by page ID.
func TestInPlacePagesInOtherCase(t *testing.T) {
	f := newWikiFixture(t)
	dir := filepath.Join(f.cfg.Paths.WikiDir, "ops")
	require.NoError(t, os.Rename(filepath.Join(dir, "runbook.md"), filepath.Join(dir, "runbook.MD")))

	held, err := f.wikis.InPlacePages(t.Context(), f.ops)
	require.NoError(t, err)
	assert.True(t, held)
}

// TestInPlacePagesThroughLink: a link in the in-place folder refuses the
// delete, since a read by page ID follows it to the pages it leads to.
func TestInPlacePagesThroughLink(t *testing.T) {
	f := newWikiFixture(t)
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.WikiDir, "ops", "runbook.md")))
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.WikiDir, "ops"), 0o750))
	if err := os.Symlink(t.TempDir(), filepath.Join(f.cfg.Paths.WikiDir, "ops", "alias")); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}

	held, err := f.wikis.InPlacePages(t.Context(), f.ops)
	require.NoError(t, err)
	assert.True(t, held)
}

// TestInPlacePagesOfUnlistedFolder: a v2 workspace whose name is no valid
// page ID, such as -billing, has no page the wiki shows, so nothing in its
// folder refuses the delete.
func TestInPlacePagesOfUnlistedFolder(t *testing.T) {
	f := newWikiFixture(t)
	billing, err := f.registry.Create(t.Context(), namespace.CreateInput{Name: "billing", MigratedFrom: "-billing"})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.WikiDir, "-billing"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.WikiDir, "-billing", "notes.md"), []byte("v1"), 0o600))

	held, err := f.wikis.InPlacePages(t.Context(), billing)
	require.NoError(t, err)
	assert.False(t, held)
}

// TestInPlaceFolderMatchesCase: where the file system tells case apart,
// OPS/ is not the in-place folder of ops, as for its wiki view. The default
// wiki leaves OPS/ out while ops is registered, so its pages refuse the
// delete of ops, and the history of pages gone from it goes with ops,
// unless another migrated namespace keeps OPS/ out.
func TestInPlaceFolderMatchesCase(t *testing.T) {
	f := newWikiFixture(t)
	if fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
		t.Skip("the file system does not tell ops from OPS")
	}
	ctx := t.Context()
	other := &wikiView{store: f.wikis.shared, root: "OPS"}
	require.NoError(t, other.Create(ctx, "plan", "v1"))
	require.NoError(t, other.Update(ctx, "plan", "v2"))
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.WikiDir, "ops", "runbook.md")))

	held, err := f.wikis.InPlacePages(ctx, f.ops)
	require.NoError(t, err)
	assert.True(t, held)

	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.WikiDir, "OPS", "plan.md")))
	require.NoError(t, f.wikis.SettleHistory(ctx, f.ops))
	fresh, err := newWikiStore(f.cfg)
	require.NoError(t, err)
	require.NoError(t, fresh.Create(ctx, "OPS/plan", "new"))
	revisions, err := fresh.ListRevisions(ctx, "OPS/plan")
	require.NoError(t, err)
	assert.Empty(t, revisions, "a page later made in OPS/ sees no history of ops's time")

	// A link in another case counts too, as a read by page ID follows it.
	elsewhere := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "notes.md"), []byte("v1"), 0o600))
	require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.WikiDir, "OPS")))
	if err := os.Symlink(elsewhere, filepath.Join(f.cfg.Paths.WikiDir, "Ops")); err == nil {
		held, err = f.wikis.InPlacePages(ctx, f.ops)
		require.NoError(t, err)
		assert.True(t, held, "a link in another case")
		require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.WikiDir, "Ops")))
	}

	_, err = f.registry.Create(ctx, namespace.CreateInput{Name: "ops-upper", MigratedFrom: "OPS"})
	require.NoError(t, err)
	held, err = f.wikis.InPlacePages(ctx, f.ops)
	require.NoError(t, err)
	assert.False(t, held)
}

// TestDeleteRemovesWikiHistory deletes ops after its in-place page goes.
// The page kept a revision and an attachment in the default wiki's stores,
// and its own wiki holds another attachment of the same name, which the
// history move would leave in place. Neither reaches a default-wiki page
// later created at the same path.
func TestDeleteRemovesWikiHistory(t *testing.T) {
	f := newWikiFixture(t)
	ctx := t.Context()
	f.cfg.Paths.UsersDir = filepath.Join(f.cfg.Paths.DataDir, "users")
	f.cfg.Paths.APIKeysDir = filepath.Join(f.cfg.Paths.DataDir, "apikeys")
	inPlace := &wikiView{store: f.wikis.shared, root: "ops"}
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.NamespacesDir, "ops", "wiki"), 0o750))
	own := f.wiki(t, f.ops)
	// Opening the namespace's wiki moved the history so far, so this revision
	// stays in the default wiki's stores until the delete.
	require.NoError(t, inPlace.Update(ctx, "runbook", "v2"))
	require.NoError(t, own.Create(ctx, "runbook", "own"))
	for store, content := range map[wiki.PageStore]string{own: "own", inPlace: "shared"} {
		_, err := store.PutAttachment(ctx, "runbook", "diagram.png", strings.NewReader(content))
		require.NoError(t, err)
	}
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.WikiDir, "ops", "runbook.md")))

	lifecycle := newNamespaceLifecycle(f.cfg, persisfile.NewServerStores(f.cfg), f.registry, f.wikis, nil, nil)
	_, _, err := lifecycle.Delete(ctx, "ops", nil)
	require.NoError(t, err)

	f.wikis.checkedAt = time.Time{}
	defaults := f.defaultWiki(t)
	require.NoError(t, defaults.Create(ctx, "ops/runbook", "new"))
	revisions, err := defaults.ListRevisions(ctx, "ops/runbook")
	require.NoError(t, err)
	assert.Empty(t, revisions)
	_, _, err = defaults.OpenAttachment(ctx, "ops/runbook", "diagram.png")
	require.ErrorIs(t, err, wiki.ErrPageAttachmentNotFound)
}

// TestCLIDeleteSettlesHistoryWithoutWikiDir: a delete from the CLI moves a
// migrated namespace's wiki history out of the default wiki's stores also
// once the default wiki's directory is gone, so a page later made at the
// same path sees none of it.
func TestCLIDeleteSettlesHistoryWithoutWikiDir(t *testing.T) {
	f := newWikiFixture(t)
	ctx := t.Context()
	f.cfg.Paths.UsersDir = filepath.Join(f.cfg.Paths.DataDir, "users")
	f.cfg.Paths.APIKeysDir = filepath.Join(f.cfg.Paths.DataDir, "apikeys")
	inPlace := &wikiView{store: f.wikis.shared, root: "ops"}
	require.NoError(t, inPlace.Update(ctx, "runbook", "v2"))
	require.NoError(t, os.RemoveAll(f.cfg.Paths.WikiDir))

	lifecycle, err := NewNamespaceLifecycle(f.cfg, persisfile.NewServerStores(f.cfg))
	require.NoError(t, err)
	_, _, err = lifecycle.Delete(ctx, "ops", nil)
	require.NoError(t, err)

	shared, err := newWikiStore(f.cfg)
	require.NoError(t, err)
	require.NoError(t, shared.Create(ctx, "ops/runbook", "new"))
	revisions, err := shared.ListRevisions(ctx, "ops/runbook")
	require.NoError(t, err)
	assert.Empty(t, revisions)
}

// TestCLIDeleteChecksWikiMadeLater: a delete from the CLI reads the default
// wiki's folders when it checks them, so in-place pages written after the
// CLI started, into a wiki that had no directory then, refuse the delete.
func TestCLIDeleteChecksWikiMadeLater(t *testing.T) {
	f := newWikiFixture(t)
	ctx := t.Context()
	require.NoError(t, os.RemoveAll(f.cfg.Paths.WikiDir))
	require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.DataDir, "wiki")))

	lifecycle, err := NewNamespaceLifecycle(f.cfg, persisfile.NewServerStores(f.cfg))
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.WikiDir, "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.WikiDir, "ops", "runbook.md"), []byte("v1"), 0o600))

	_, _, err = lifecycle.Delete(ctx, "ops", nil)
	require.ErrorIs(t, err, namespace.ErrDeleteRefused)
}

// TestSettleHistoryKeepsCaseFoldersApart: where the file system tells case
// apart, ops/ and OPS/ can hold an attachment of the same name for the
// same page. The delete of ops moves both, and leaves neither for a page
// later made at either path.
func TestSettleHistoryKeepsCaseFoldersApart(t *testing.T) {
	f := newWikiFixture(t)
	if fileutil.IsCaseInsensitiveFS(f.cfg.Paths.WikiDir) {
		t.Skip("the file system does not tell ops from OPS")
	}
	ctx := t.Context()
	other := &wikiView{store: f.wikis.shared, root: "OPS"}
	require.NoError(t, other.Create(ctx, "runbook", "other"))
	for root, content := range map[string]string{"ops": "own", "OPS": "other"} {
		view := &wikiView{store: f.wikis.shared, root: root}
		_, err := view.PutAttachment(ctx, "runbook", "diagram.png", strings.NewReader(content))
		require.NoError(t, err)
		require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.WikiDir, root, "runbook.md")))
	}

	require.NoError(t, f.wikis.SettleHistory(ctx, f.ops))
	fresh, err := newWikiStore(f.cfg)
	require.NoError(t, err)
	for _, id := range []string{"ops/runbook", "OPS/runbook"} {
		require.NoError(t, fresh.Create(ctx, id, "new"))
		_, _, err = fresh.OpenAttachment(ctx, id, "diagram.png")
		require.ErrorIs(t, err, wiki.ErrPageAttachmentNotFound, id)
	}
}
