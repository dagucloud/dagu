// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	fileserviceregistry "github.com/dagucloud/dagu/v2/internal/persis/file/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// deleteFixture is a data directory with projects on and the project
// weather created.
type deleteFixture struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	registry *projectregistry.Registry
	weather  project.Project
}

func newDeleteFixture(t *testing.T) *deleteFixture {
	t.Helper()
	cfg := projectStoresConfig(t, true)
	cfg.Paths.UsersDir = filepath.Join(cfg.Paths.DataDir, "users")
	cfg.Paths.APIKeysDir = filepath.Join(cfg.Paths.DataDir, "apikeys")
	registry := projectregistry.New(cfg.Paths.DataDir)
	weather, err := persisfile.CreateProject(context.Background(), cfg, registry, project.CreateInput{Name: "weather"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.ProjectsDir, "weather", "forecast.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	return &deleteFixture{cfg: cfg, server: persisfile.NewServerStores(cfg), registry: registry, weather: weather}
}

func (f *deleteFixture) delete(name string, opts persisfile.DeleteProjectOptions) (project.Project, error) {
	return persisfile.DeleteProject(context.Background(), f.cfg, f.server, f.registry, name, opts)
}

func (f *deleteFixture) stores(t *testing.T) *persisfile.ProjectStores {
	t.Helper()
	stores, err := persisfile.NewProjectStores(context.Background(), f.cfg, f.server, f.weather, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	return stores
}

// requireKept fails unless weather is registered, not marked deleting, and
// keeps its directories.
func (f *deleteFixture) requireKept(t *testing.T) {
	t.Helper()
	p, err := f.registry.Get(context.Background(), "weather")
	require.NoError(t, err)
	assert.False(t, p.Deleting, "a refused delete removes its mark")
	assert.FileExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "forecast.yaml"))
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "projects", "weather"))
}

// TestDeleteProject proves Spec 102 "Delete": a delete removes the
// project's DAG directory, state directories, grants, each API key left
// with no role, and its registry entry.
func TestDeleteProject(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	intraday, err := persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "intraday"})
	require.NoError(t, err)
	onWeather := auth.ProjectGrant{ProjectID: f.weather.ID, Role: auth.RoleOperator}
	onIntraday := auth.ProjectGrant{ProjectID: intraday.ID, Role: auth.RoleViewer}

	users, err := f.server.UserStore()
	require.NoError(t, err)
	user := auth.NewUser("alice", "hash", auth.RoleViewer)
	user.ProjectGrants = []auth.ProjectGrant{onWeather, onIntraday}
	require.NoError(t, users.Create(ctx, user))

	keys, err := f.server.APIKeyStore()
	require.NoError(t, err)
	noServerRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	newKey := func(name string, access *auth.WorkspaceAccess, grants ...auth.ProjectGrant) *auth.APIKey {
		key, err := auth.NewAPIKey(name, "", auth.RoleViewer, "hash-"+name, name, "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-" + name
		key.WorkspaceAccess, key.ProjectGrants = access, grants
		require.NoError(t, keys.Create(ctx, key))
		return key
	}
	onlyWeather := newKey("only-weather", noServerRole, onWeather)
	both := newKey("both", noServerRole, onWeather, onIntraday)
	serverWide := newKey("server-wide", auth.AllWorkspaceAccess(), onWeather)
	// A key limited to workspaces has no server-wide role, as the access
	// checker reads it.
	workspaceOnly := newKey("workspace-only",
		&auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleViewer}}}, onWeather)

	deleted, err := f.delete("Weather", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.Equal(t, f.weather.ID, deleted.ID)

	_, err = f.registry.Get(ctx, "weather")
	require.ErrorIs(t, err, project.ErrNotFound)
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather"))
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.DataDir, "projects", "weather"))
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "projects", "intraday"))

	stored, err := users.GetByID(ctx, user.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.ProjectGrant{onIntraday}, stored.ProjectGrants)
	for _, key := range []*auth.APIKey{onlyWeather, workspaceOnly} {
		_, err = keys.GetByID(ctx, key.ID)
		require.ErrorIs(t, err, auth.ErrAPIKeyNotFound, "%s: a key whose only role was on weather is removed", key.Name)
	}
	kept, err := keys.GetByID(ctx, both.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.ProjectGrant{onIntraday}, kept.ProjectGrants)
	kept, err = keys.GetByID(ctx, serverWide.ID)
	require.NoError(t, err)
	assert.Empty(t, kept.ProjectGrants)

	_, err = persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "weather"})
	require.NoError(t, err, "nothing of the deleted project refuses a new one of its name")
}

// TestDeleteProjectServiceAccounts proves Spec 112 "Project Delete": a
// delete removes the project's grants from service accounts, and deletes
// each account left with no role together with its keys.
func TestDeleteProjectServiceAccounts(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	intraday, err := persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "intraday"})
	require.NoError(t, err)
	onWeather := auth.ProjectGrant{ProjectID: f.weather.ID, Role: auth.RoleOperator}
	onIntraday := auth.ProjectGrant{ProjectID: intraday.ID, Role: auth.RoleViewer}
	noServerRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}

	accounts := f.server.ServiceAccountStore()
	newAccount := func(name string, grants ...auth.ProjectGrant) *auth.ServiceAccount {
		account := &auth.ServiceAccount{
			ID: "id-" + name, Name: name, Role: auth.RoleViewer,
			WorkspaceAccess: noServerRole, ProjectGrants: grants,
		}
		require.NoError(t, accounts.Create(ctx, account))
		return account
	}
	gone := newAccount("gone", onWeather)
	kept := newAccount("kept", onWeather, onIntraday)
	unrelated := newAccount("unrelated", onIntraday)
	stale := newAccount("stale", onWeather, onIntraday)

	keys, err := f.server.APIKeyStore()
	require.NoError(t, err)
	newKey := func(name string, account *auth.ServiceAccount, grants ...auth.ProjectGrant) *auth.APIKey {
		key, err := auth.NewAPIKey(name, "", auth.RoleViewer, "hash-"+name, name, "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-" + name
		key.WorkspaceAccess, key.ProjectGrants = noServerRole, grants
		if account != nil {
			key.ServiceAccountID = account.ID
		} else {
			key.AttributionClass, key.OwnerUserID = auth.APIKeyAttributionUserOwned, "alice"
		}
		require.NoError(t, keys.Create(ctx, key))
		return key
	}
	// The account is the authority, so its key goes with it even when the
	// key's own copy of the access, as an older binary may leave it, still
	// holds a role.
	goneKey := newKey("gone-1", gone, onIntraday)
	keptKey := newKey("kept-1", kept, onWeather, onIntraday)
	unrelatedKey := newKey("unrelated-1", unrelated, onIntraday)
	userOnlyWeather := newKey("alice-weather", nil, onWeather)
	userBoth := newKey("alice-both", nil, onWeather, onIntraday)
	// Likewise a key stays while its account keeps a role, even when the
	// key's copy, narrowed by an older binary, is left with none.
	staleKey := newKey("stale-1", stale, onWeather)

	_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)

	_, err = accounts.GetByID(ctx, gone.ID)
	require.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
	for _, key := range []*auth.APIKey{goneKey, userOnlyWeather} {
		_, err = keys.GetByID(ctx, key.ID)
		require.ErrorIs(t, err, auth.ErrAPIKeyNotFound, key.Name)
	}
	got, err := accounts.GetByID(ctx, kept.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.ProjectGrant{onIntraday}, got.ProjectGrants)
	got, err = accounts.GetByID(ctx, unrelated.ID)
	require.NoError(t, err)
	assert.Equal(t, unrelated.ProjectGrants, got.ProjectGrants)
	for _, key := range []*auth.APIKey{keptKey, unrelatedKey, userBoth} {
		stored, err := keys.GetByID(ctx, key.ID)
		require.NoError(t, err, key.Name)
		assert.Equal(t, []auth.ProjectGrant{onIntraday}, stored.ProjectGrants, key.Name)
	}
	stored, err := keys.GetByID(ctx, staleKey.ID)
	require.NoError(t, err, "a key of an account that keeps a role stays")
	assert.Empty(t, stored.ProjectGrants)
}

// A key created on an account while a project delete removes another
// account is deleted with its own account, so no key outlives its account.
func TestDeleteProjectDeletesKeysCreatedMeanwhile(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	onWeather := auth.ProjectGrant{ProjectID: f.weather.ID, Role: auth.RoleOperator}
	noServerRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	accounts := f.server.ServiceAccountStore()
	keys, err := f.server.APIKeyStore()
	require.NoError(t, err)
	newAccount := func(name string) *auth.ServiceAccount {
		account := &auth.ServiceAccount{
			ID: "id-" + name, Name: name, Role: auth.RoleViewer,
			WorkspaceAccess: noServerRole, ProjectGrants: []auth.ProjectGrant{onWeather},
		}
		require.NoError(t, accounts.Create(ctx, account))
		return account
	}
	newKey := func(name string, account *auth.ServiceAccount, access *auth.WorkspaceAccess) *auth.APIKey {
		key, err := auth.NewAPIKey(name, "", auth.RoleViewer, "hash-"+name, name, "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-" + name
		key.WorkspaceAccess, key.ProjectGrants = access, []auth.ProjectGrant{onWeather}
		key.ServiceAccountID = account.ID
		require.NoError(t, keys.Create(ctx, key))
		return key
	}
	first, second := newAccount("first"), newAccount("second")
	firstKey := newKey("first-1", first, noServerRole)
	newKey("second-1", second, noServerRole)

	var late *auth.APIKey
	hooked := &afterFirstKeyDelete{APIKeyStore: keys, hook: func(id string) {
		other := first
		if id == firstKey.ID {
			other = second
		}
		// The key's copy holds a server-wide role, as an older binary may
		// leave it, so only its account's delete removes it.
		late = newKey("late", other, auth.AllWorkspaceAccess())
	}}
	_, err = f.delete("weather", persisfile.DeleteProjectOptions{APIKeys: hooked})
	require.NoError(t, err)
	require.NotNil(t, late)
	_, err = keys.GetByID(ctx, late.ID)
	assert.ErrorIs(t, err, auth.ErrAPIKeyNotFound)
}

// afterFirstKeyDelete runs hook with the ID of the first key it deletes.
type afterFirstKeyDelete struct {
	auth.APIKeyStore
	hook func(id string)
	done bool
}

func (s *afterFirstKeyDelete) Delete(ctx context.Context, id string) error {
	err := s.APIKeyStore.Delete(ctx, id)
	if !s.done {
		s.done = true
		s.hook(id)
	}
	return err
}

// TestDeleteProjectFinishesPartialRemoval: a delete run again after one
// that removed a state directory's record but not the rest of it removes
// what is left, so a new project of the name finds none of it.
func TestDeleteProjectFinishesPartialRemoval(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	stateDir := filepath.Join(f.cfg.Paths.DataDir, "projects", "weather")
	require.NoError(t, os.Remove(filepath.Join(stateDir, "project.json")))
	leftover := filepath.Join(stateDir, "leftover.json")
	require.NoError(t, os.WriteFile(leftover, []byte("{}"), 0o600))
	_, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
	require.NoError(t, err)

	_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.NoFileExists(t, leftover)
	_, err = persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "weather"})
	require.NoError(t, err)
	assert.NoFileExists(t, leftover)
}

// TestDeleteProjectRemovesLinkedState: a delete of a migrated project
// removes the state that a link migration made leads to: a state root of
// the project linked to .projects/<name> in the default project's same
// root. A link anywhere else, as to a backup laid out alike, is removed
// alone. A protected path in that state, or a record there that cannot be
// read, refuses the delete, and a project not made by migration follows no
// link.
func TestDeleteProjectRemovesLinkedState(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	_, err := persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	defaults, err := f.cfg.ProjectPaths(project.DefaultName)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(defaults.LogDir, 0o750))
	defaultLogs, err := filepath.EvalSymlinks(defaults.LogDir)
	require.NoError(t, err)
	// link makes the log root of project name a link to target.
	link := func(t *testing.T, name, target string) {
		t.Helper()
		paths, err := f.cfg.ProjectPaths(name)
		require.NoError(t, err)
		require.NoError(t, os.RemoveAll(paths.LogDir))
		require.NoError(t, os.MkdirAll(filepath.Dir(paths.LogDir), 0o750))
		if err := os.Symlink(target, paths.LogDir); err != nil {
			t.Skipf("symbolic links are not available: %v", err)
		}
	}
	weatherLogs := filepath.Join(defaultLogs, ".projects", "weather")
	writeFile(t, filepath.Join(weatherLogs, "run.log"))
	link(t, "weather", weatherLogs)
	_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(weatherLogs, "run.log"), "a project not made by migration")

	backup := filepath.Join(t.TempDir(), ".projects", "ops")
	writeFile(t, filepath.Join(backup, "run.log"))
	link(t, "ops", backup)
	_, err = f.delete("ops", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(backup, "run.log"), "a link migration did not make")

	_, err = persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	logs := filepath.Join(defaultLogs, ".projects", "ops")
	writeFile(t, filepath.Join(logs, "forecast", "run.log"))
	link(t, "ops", logs)

	f.cfg.Paths.CalendarsDir = filepath.Join(logs, "calendars")
	_, err = f.delete("ops", persisfile.DeleteProjectOptions{})
	require.ErrorIs(t, err, project.ErrDeleteRefused)
	f.cfg.Paths.CalendarsDir = ""
	require.NoError(t, os.WriteFile(filepath.Join(logs, "project.json"), []byte("not a record"), 0o600))
	_, err = f.delete("ops", persisfile.DeleteProjectOptions{})
	require.ErrorIs(t, err, project.ErrDeleteRefused)
	assert.DirExists(t, logs)
	require.NoError(t, os.Remove(filepath.Join(logs, "project.json")))

	_, err = f.delete("ops", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.NoDirExists(t, logs)

	// The default project's logs that are themselves .projects/default
	// on a disk have each project's beside them.
	disk := filepath.Join(t.TempDir(), ".projects")
	require.NoError(t, os.MkdirAll(filepath.Join(disk, "default"), 0o750))
	require.NoError(t, os.RemoveAll(defaults.LogDir))
	if err := os.Symlink(filepath.Join(disk, "default"), defaults.LogDir); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	_, err = persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	beside := filepath.Join(disk, "ops")
	writeFile(t, filepath.Join(beside, "run.log"))
	link(t, "ops", beside)
	_, err = f.delete("ops", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.NoDirExists(t, beside)
}

// changeOnGet is a collection whose first read of record id is followed by
// change: a write another process makes between a read and the write after
// it.
type changeOnGet struct {
	persis.Collection
	id     string
	change func()
	once   sync.Once
}

func (c *changeOnGet) Get(ctx context.Context, id string) (*persis.Record, error) {
	rec, err := c.Collection.Get(ctx, id)
	if id == c.id {
		c.once.Do(c.change)
	}
	return rec, err
}

// TestDeleteProjectKeepsConcurrentGrantChanges proves that removing the
// grants keeps what another process writes to a user or key right after
// the delete reads it.
func TestDeleteProjectKeepsConcurrentGrantChanges(t *testing.T) {
	ctx := context.Background()
	onOther := auth.ProjectGrant{ProjectID: "other-project", Role: auth.RoleViewer}

	// deleteWithUser deletes weather while change rewrites alice, granted
	// on weather and on other-project, and returns her as stored after.
	deleteWithUser := func(t *testing.T, change func(other *store.UserStore, id string)) *auth.User {
		t.Helper()
		f := newDeleteFixture(t)
		user := auth.NewUser("alice", "hash", auth.RoleViewer)
		user.ProjectGrants = []auth.ProjectGrant{{ProjectID: f.weather.ID, Role: auth.RoleOperator}, onOther}
		col := testutil.NewMemoryBackend().Collection("users")
		other, err := store.NewUserStore(col)
		require.NoError(t, err)
		require.NoError(t, other.Create(ctx, user))
		users, err := store.NewUserStore(&changeOnGet{Collection: col, id: user.ID, change: func() { change(other, user.ID) }})
		require.NoError(t, err)

		_, err = f.delete("weather", persisfile.DeleteProjectOptions{Users: users})
		require.NoError(t, err)
		stored, err := other.GetByID(ctx, user.ID)
		require.NoError(t, err)
		return stored
	}

	t.Run("AccountDisabled", func(t *testing.T) {
		disabled, hash := true, "new-hash"
		stored := deleteWithUser(t, func(other *store.UserStore, id string) {
			_, err := other.Patch(ctx, id, auth.UserPatch{IsDisabled: &disabled, PasswordHash: &hash})
			require.NoError(t, err)
		})
		assert.True(t, stored.IsDisabled)
		assert.Equal(t, hash, stored.PasswordHash)
		assert.Equal(t, []auth.ProjectGrant{onOther}, stored.ProjectGrants)
	})

	t.Run("OtherGrantRevoked", func(t *testing.T) {
		stored := deleteWithUser(t, func(other *store.UserStore, id string) {
			current, err := other.GetByID(ctx, id)
			require.NoError(t, err)
			kept := slices.DeleteFunc(slices.Clone(current.ProjectGrants), func(g auth.ProjectGrant) bool { return g == onOther })
			_, err = other.SyncAuthorization(ctx, id, current.Role, nil, &kept)
			require.NoError(t, err)
		})
		assert.Empty(t, stored.ProjectGrants)
	})

	// A key whose only role was on weather gains one on other-project.
	t.Run("KeyGrantedElsewhere", func(t *testing.T) {
		f := newDeleteFixture(t)
		key, err := auth.NewAPIKey("ci", "", auth.RoleViewer, "hash-ci", "ci", "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-ci"
		key.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
		key.ProjectGrants = []auth.ProjectGrant{{ProjectID: f.weather.ID, Role: auth.RoleOperator}}
		col := testutil.NewMemoryBackend().Collection("api_keys")
		other, err := store.NewAPIKeyStore(col)
		require.NoError(t, err)
		require.NoError(t, other.Create(ctx, key))
		keys, err := store.NewAPIKeyStore(&changeOnGet{Collection: col, id: key.ID, change: func() {
			current, err := other.GetByID(ctx, key.ID)
			require.NoError(t, err)
			current.ProjectGrants = append(current.ProjectGrants, onOther)
			require.NoError(t, other.Update(ctx, current))
		}})
		require.NoError(t, err)

		_, err = f.delete("weather", persisfile.DeleteProjectOptions{APIKeys: keys})
		require.NoError(t, err)
		stored, err := other.GetByID(ctx, key.ID)
		require.NoError(t, err, "the key has a role on other-project")
		assert.Equal(t, []auth.ProjectGrant{onOther}, stored.ProjectGrants)
	})
}

// fakeWiki reports in-place wiki pages for every migrated project while
// pages is set, and records the projects whose history it settles.
type fakeWiki struct {
	pages   bool
	settled []string
}

func (w *fakeWiki) InPlacePages(context.Context, project.Project) (bool, error) { return w.pages, nil }

func (w *fakeWiki) SettleHistory(_ context.Context, p project.Project) error {
	w.settled = append(w.settled, p.Name)
	return nil
}

// TestDeleteProjectRefusals proves Spec 102 "Errors" for delete: each
// refusal changes nothing.
func TestDeleteProjectRefusals(t *testing.T) {
	ctx := context.Background()

	t.Run("Default", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.delete("DEFAULT", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDefaultProject)
	})
	t.Run("NotFound", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.delete("nowhere", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrNotFound)
	})

	// Each refusal names its reason.
	refusals := map[string]struct {
		setup  func(t *testing.T, f *deleteFixture)
		reason string
	}{
		"QueuedRun": {reason: "is queued", setup: func(t *testing.T, f *deleteFixture) {
			stores := f.stores(t)
			require.NoError(t, stores.QueueStore.Enqueue(ctx, "forecast", queue.QueuePriorityLow, ir.NewDAGRunRef("forecast", "run-1")))
		}},
		// A run waiting in a queue every project shares counts too.
		"SharedQueuedRun": {reason: "is queued", setup: func(t *testing.T, f *deleteFixture) {
			f.cfg.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: "shared", MaxActiveRuns: 1}}}
			stores := f.stores(t)
			require.NoError(t, stores.QueueStore.Enqueue(ctx, "shared", queue.QueuePriorityLow, ir.NewDAGRunRef("forecast", "run-1")))
		}},
		"WaitingRun": {reason: "is waiting", setup: func(t *testing.T, f *deleteFixture) {
			writeRunWithStatus(t, f.stores(t).DAGRunRepository, ir.Waiting)
		}},
		// An ephemeral run waiting for an approval has no process.
		"EphemeralWaitingRun": {reason: "is waiting", setup: func(t *testing.T, f *deleteFixture) {
			writeRunWithOptions(t, f.stores(t).DAGRunRepository, ir.Waiting, persis.DAGRunCreateAttemptOptions{Ephemeral: true})
		}},
		"DispatchedRun": {reason: "run run-1 of DAG forecast is dispatched to a worker", setup: func(t *testing.T, f *deleteFixture) {
			require.NoError(t, f.server.DispatchTaskStore.Enqueue(ctx, &dispatch.DispatchTask{
				DAGRunID: "run-1", Target: "forecast", AttemptID: "attempt-1", AttemptKey: "key-1",
				Project: dispatch.ProjectScope{ID: f.weather.ID},
			}))
		}},
		"LeasedRun": {reason: "held by worker worker-1", setup: func(t *testing.T, f *deleteFixture) {
			require.NoError(t, f.server.DAGRunLeaseStore.Upsert(ctx, dispatch.DAGRunLease{
				AttemptKey: "key-1", DAGRun: ir.NewDAGRunRef("forecast", "run-1"), AttemptID: "attempt-1",
				WorkerID: "worker-1", ClaimedAt: time.Now().UnixMilli(), LastHeartbeatAt: time.Now().UnixMilli(),
				Project: dispatch.ProjectScope{ID: f.weather.ID, Library: true},
			}))
		}},
		// A host whose clock is ahead filed the run under the next day.
		"RunFiledTomorrow": {reason: "is waiting", setup: func(t *testing.T, f *deleteFixture) {
			runs := f.stores(t).DAGRunRepository
			dag := &ir.DAG{Name: "forecast"}
			attempt, err := runs.CreateAttempt(ctx, dag, time.Now().Add(20*time.Hour), "run-1", persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			require.NoError(t, attempt.Open(ctx))
			require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run-1", Status: ir.Waiting}))
			require.NoError(t, attempt.Close(ctx))
		}},
		"LibraryRun": {reason: "is running", setup: func(t *testing.T, f *deleteFixture) {
			runs, _ := f.stores(t).LibraryRuns()
			writeRunWithStatus(t, runs, ir.Running)
		}},
		"RepositoryTracksDAG": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, f.cfg.Paths.ProjectsDir, "weather/forecast.yaml")
		}},
		"RepositoryInside": {reason: "vendor", setup: func(t *testing.T, f *deleteFixture) {
			writeFile(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "vendor", "lib.yaml"))
			gitTrack(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "vendor"), "lib.yaml")
		}},
		// A checkout that the delete would remove loses its history,
		// whatever its index tracks.
		"EmptyRepositoryInside": {reason: "vendor", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "vendor"))
		}},
		"EmptyRepositoryAtDAGs": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather"))
		}},
		// A bare repository has no .git entry and no index.
		"BareRepositoryInside": {reason: "mirror.git", setup: func(t *testing.T, f *deleteFixture) {
			_, err := git.PlainInit(filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "mirror.git"), true)
			require.NoError(t, err)
		}},
		// A worktree's .git is a file, which names no index to read.
		"WorktreeAround": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.ProjectsDir, ".git"), []byte("gitdir: elsewhere\n"), 0o600))
		}},
		// projects_dir links into a checkout that tracks the DAG.
		"RepositoryThroughLink": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			checkout := filepath.Join(t.TempDir(), "checkout")
			require.NoError(t, os.MkdirAll(checkout, 0o750))
			require.NoError(t, os.Rename(f.cfg.Paths.ProjectsDir, filepath.Join(checkout, "projects")))
			require.NoError(t, os.Symlink(filepath.Join(checkout, "projects"), f.cfg.Paths.ProjectsDir))
			gitTrack(t, checkout, "projects/weather/forecast.yaml")
		}},
		"CorruptIndex": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, f.cfg.Paths.ProjectsDir)
			require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.ProjectsDir, ".git", "index"), []byte("not an index"), 0o600))
		}},
		"ProtectedPath": {reason: "paths.calendars_dir", setup: func(_ *testing.T, f *deleteFixture) {
			f.cfg.Paths.CalendarsDir = filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "calendars")
		}},
		"ProtectedPathInState": {reason: "paths.calendars_dir", setup: func(_ *testing.T, f *deleteFixture) {
			f.cfg.Paths.CalendarsDir = filepath.Join(f.cfg.Paths.DataDir, "projects", "weather", "calendars")
		}},
		"OwnsConnections": {reason: "owns the connections alerts, mail", setup: func(t *testing.T, f *deleteFixture) {
			conns, err := f.server.ConnectionStore()
			require.NoError(t, err)
			for _, name := range []string{"mail", "alerts"} {
				_, err := conns.Create(ctx, &connection.Connection{
					Workspace: "weather", Name: name, Provider: connection.ProviderGoogle, App: "app-1",
					Grant: connection.GrantAuthorizationCode, Services: []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
				})
				require.NoError(t, err)
			}
		}},
	}
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			f := newDeleteFixture(t)
			refusal.setup(t, f)
			_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
			require.ErrorIs(t, err, project.ErrDeleteRefused)
			require.ErrorContains(t, err, refusal.reason)
			f.requireKept(t)
		})
	}

	// A project marked deleting takes no new connection, since its delete
	// has checked that it owns none.
	t.Run("ConnectionWhileDeleting", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
		require.NoError(t, err)
		conns, err := f.server.ConnectionStore()
		require.NoError(t, err)
		_, err = conns.Create(ctx, &connection.Connection{
			Workspace: "weather", Name: "mail", Provider: connection.ProviderGoogle, App: "app-1",
			Grant: connection.GrantAuthorizationCode, Services: []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
		})
		require.ErrorIs(t, err, connection.ErrInvalid)
	})

	// A mark left by a delete that ended before it removed anything, as a
	// killed one does, goes when the next delete is refused.
	t.Run("MarkLeftBeforeRemoval", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
		require.NoError(t, err)
		writeRunWithStatus(t, f.stores(t).DAGRunRepository, ir.Waiting)
		_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		f.requireKept(t)

		// Also when a check before the mark refuses it.
		_, err = f.registry.SetDeleting(ctx, f.weather.ID, true)
		require.NoError(t, err)
		gitTrack(t, f.cfg.Paths.ProjectsDir, "weather/forecast.yaml")
		_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		f.requireKept(t)
	})

	// A DAG directory that is a link leading nowhere, which a checkout
	// tracks, refuses the delete that would remove the link.
	t.Run("TrackedDanglingLink", func(t *testing.T) {
		f := newDeleteFixture(t)
		dir := filepath.Join(f.cfg.Paths.ProjectsDir, "weather")
		require.NoError(t, os.RemoveAll(dir))
		if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), dir); err != nil {
			t.Skipf("symbolic links are not available: %v", err)
		}
		gitTrack(t, f.cfg.Paths.ProjectsDir, "weather")
		_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		_, err = os.Lstat(dir)
		require.NoError(t, err)
	})

	// A refused delete of a missing project leaves it missing.
	t.Run("MissingProject", func(t *testing.T) {
		f := newDeleteFixture(t)
		writeRunWithStatus(t, f.stores(t).DAGRunRepository, ir.Waiting)
		dagsDir := filepath.Join(f.cfg.Paths.ProjectsDir, "weather")
		require.NoError(t, os.RemoveAll(dagsDir))
		_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		assert.NoDirExists(t, dagsDir)
		p, err := f.registry.Get(ctx, "weather")
		require.NoError(t, err)
		state, err := f.server.ProjectState(ctx, p)
		require.NoError(t, err)
		assert.Equal(t, persisfile.ProjectStateMissing, state)
	})

	t.Run("InPlaceWikiPages", func(t *testing.T) {
		f := newDeleteFixture(t)
		migrated, err := persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "ops", MigratedFrom: "ops"})
		require.NoError(t, err)
		wiki := &fakeWiki{pages: true}
		_, err = f.delete("ops", persisfile.DeleteProjectOptions{Wiki: wiki})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		require.ErrorContains(t, err, "holds pages")
		kept, err := f.registry.Get(ctx, "ops")
		require.NoError(t, err)
		assert.Equal(t, migrated.ID, kept.ID)
		assert.Empty(t, wiki.settled)

		_, err = f.delete("weather", persisfile.DeleteProjectOptions{Wiki: wiki})
		require.NoError(t, err, "only a migrated project reads a wiki folder in place")

		wiki.pages = false
		_, err = f.delete("ops", persisfile.DeleteProjectOptions{Wiki: wiki})
		require.NoError(t, err)
		assert.Equal(t, []string{"ops"}, wiki.settled, "the history of a deleted migrated project is settled")
	})
}

// gitTrack makes dir a git checkout that tracks the files at paths,
// slash-separated and relative to dir.
func gitTrack(t *testing.T, dir string, paths ...string) {
	t.Helper()
	repo, err := git.PlainInit(dir, false)
	require.NoError(t, err)
	worktree, err := repo.Worktree()
	require.NoError(t, err)
	for _, path := range paths {
		_, err := worktree.Add(path)
		require.NoError(t, err)
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("steps:\n  - run: echo ok\n"), 0o600))
}

// TestDeleteProjectAllowsUntrackingRepository proves that a git checkout
// that tracks nothing in the project's DAG directory, such as a dotfiles
// repository in the home directory, does not refuse the delete.
func TestDeleteProjectAllowsUntrackingRepository(t *testing.T) {
	f := newDeleteFixture(t)
	home := filepath.Dir(f.cfg.Paths.ProjectsDir)
	writeFile(t, filepath.Join(home, ".bashrc"))
	gitTrack(t, home, ".bashrc")

	_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather"))
	assert.FileExists(t, filepath.Join(home, ".bashrc"))
}

func writeRunWithStatus(t *testing.T, runs *persis.DAGRunRepository, status ir.Status) {
	t.Helper()
	writeRunWithOptions(t, runs, status, persis.DAGRunCreateAttemptOptions{})
}

// writeRunWithOptions writes run-1 of the DAG forecast, created with
// opts, with the given status.
func writeRunWithOptions(t *testing.T, runs *persis.DAGRunRepository, status ir.Status, opts persis.DAGRunCreateAttemptOptions) {
	t.Helper()
	ctx := context.Background()
	dag := &ir.DAG{Name: "forecast"}
	attempt, err := runs.CreateAttempt(ctx, dag, time.Now(), "run-1", opts)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run-1", Status: status}))
	require.NoError(t, attempt.Close(ctx))
}

// TestDeleteProjectWaitsForRelease proves that a delete removes nothing
// until every live process has recorded the release of the project, and
// that one that is not released in time is refused.
func TestDeleteProjectWaitsForRelease(t *testing.T) {
	ctx := context.Background()
	persisfile.SetReleaseWait(t, 10*time.Second, 10*time.Millisecond)
	f := newDeleteFixture(t)
	scheduler := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
	require.NoError(t, scheduler.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
	t.Cleanup(func() { scheduler.Unregister(ctx) })

	done := make(chan error, 1)
	go func() {
		_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
		done <- err
	}()
	marked := waitMarked(t, f)
	select {
	case err := <-done:
		t.Fatalf("the delete ended before the scheduler released the project: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	assert.DirExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather"))

	require.NoError(t, scheduler.SetReleasedProjects(ctx, []string{marked.DeleteMark}))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the delete did not end once the scheduler released the project")
	}
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather"))

	t.Run("NotReleased", func(t *testing.T) {
		persisfile.SetReleaseWait(t, 100*time.Millisecond, 10*time.Millisecond)
		f := newDeleteFixture(t)
		holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
		require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameServer, serviceregistry.HostInfo{ID: "server-1"}))
		t.Cleanup(func() { holder.Unregister(ctx) })

		_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		require.ErrorContains(t, err, "server server-1")
		f.requireKept(t)
	})

	// A release recorded for an earlier mark does not count for a new one.
	t.Run("ReleaseOfEarlierMark", func(t *testing.T) {
		persisfile.SetReleaseWait(t, 300*time.Millisecond, 10*time.Millisecond)
		f := newDeleteFixture(t)
		earlier, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
		require.NoError(t, err)
		_, err = f.registry.SetDeleting(ctx, f.weather.ID, false)
		require.NoError(t, err)
		holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
		require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
		t.Cleanup(func() { holder.Unregister(ctx) })
		require.NoError(t, holder.SetReleasedProjects(ctx, []string{earlier.DeleteMark}))

		_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrDeleteRefused)
		require.ErrorContains(t, err, "scheduler scheduler-1")
		f.requireKept(t)
	})

	// What changed on disk during the wait refuses the delete.
	t.Run("CheckedAgainAfterRelease", func(t *testing.T) {
		f := newDeleteFixture(t)
		holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
		require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
		t.Cleanup(func() { holder.Unregister(ctx) })
		done := make(chan error, 1)
		go func() {
			_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
			done <- err
		}()
		marked := waitMarked(t, f)
		gitTrack(t, f.cfg.Paths.ProjectsDir, "weather/forecast.yaml")
		require.NoError(t, holder.SetReleasedProjects(ctx, []string{marked.DeleteMark}))
		require.ErrorIs(t, <-done, project.ErrDeleteRefused)
		f.requireKept(t)
	})

	// One create or delete runs at a time across processes.
	t.Run("Busy", func(t *testing.T) {
		persisfile.SetLifecycleLockWait(t, 100*time.Millisecond)
		f := newDeleteFixture(t)
		holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
		require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
		t.Cleanup(func() { holder.Unregister(ctx) })
		done := make(chan error, 1)
		go func() {
			_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
			done <- err
		}()
		marked := waitMarked(t, f)
		_, err := persisfile.CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "intraday"})
		require.ErrorIs(t, err, project.ErrLifecycleBusy)
		_, err = f.delete("weather", persisfile.DeleteProjectOptions{})
		require.ErrorIs(t, err, project.ErrLifecycleBusy)
		require.NoError(t, holder.SetReleasedProjects(ctx, []string{marked.DeleteMark}))
		require.NoError(t, <-done)
	})

	// A delete whose caller gives up during the wait removes its mark, also
	// while another writer holds the registry for a moment.
	t.Run("Canceled", func(t *testing.T) {
		f := newDeleteFixture(t)
		holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
		require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
		t.Cleanup(func() { holder.Unregister(ctx) })
		deleteCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := persisfile.DeleteProject(deleteCtx, f.cfg, f.server, f.registry, "weather", persisfile.DeleteProjectOptions{})
			done <- err
		}()
		waitMarked(t, f)
		writer := dirlock.New(filepath.Join(f.cfg.Paths.DataDir, "projects.lock"), nil)
		// The write of the mark may still hold the lock for a moment.
		require.Eventually(t, func() bool { return writer.TryLock() == nil },
			5*time.Second, 10*time.Millisecond)
		cancel()
		time.AfterFunc(200*time.Millisecond, func() { _ = writer.Unlock() })
		require.ErrorIs(t, <-done, context.Canceled)
		f.requireKept(t)
	})

	t.Run("LockTakenOver", func(t *testing.T) {
		for name, refused := range map[string]bool{"Released": false, "Refused": true} {
			t.Run(name, func(t *testing.T) { testLockTakenOver(t, refused) })
		}
	})
}

// testLockTakenOver proves that a delete whose lifecycle lock another
// process took over, as one may after the delete stalls, removes nothing
// and leaves the mark to the process that took the lock, whether every
// process then releases the project or the delete is refused.
func testLockTakenOver(t *testing.T, refused bool) {
	ctx := context.Background()
	if refused {
		persisfile.SetReleaseWait(t, 300*time.Millisecond, 10*time.Millisecond)
	}
	f := newDeleteFixture(t)
	holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
	require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
	t.Cleanup(func() { holder.Unregister(ctx) })
	done := make(chan error, 1)
	go func() {
		_, err := f.delete("weather", persisfile.DeleteProjectOptions{})
		done <- err
	}()
	marked := waitMarked(t, f)
	lockDir := filepath.Join(f.cfg.Paths.DataDir, "projects-lifecycle.lock")
	require.NoError(t, dirlock.ForceUnlock(lockDir))
	taker := dirlock.New(lockDir, nil)
	require.NoError(t, taker.TryLock())
	t.Cleanup(func() { _ = taker.Unlock() })

	if !refused {
		require.NoError(t, holder.SetReleasedProjects(ctx, []string{marked.DeleteMark}))
	}
	require.ErrorIs(t, <-done, project.ErrLifecycleBusy)
	p, err := f.registry.Get(ctx, "weather")
	require.NoError(t, err)
	assert.True(t, p.Deleting)
	assert.FileExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "forecast.yaml"))
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "projects", "weather"))
}

// waitMarked waits until weather is marked deleting and returns it.
func waitMarked(t *testing.T, f *deleteFixture) project.Project {
	t.Helper()
	var marked project.Project
	require.Eventually(t, func() bool {
		p, err := f.registry.Get(context.Background(), "weather")
		marked = p
		return err == nil && p.Deleting
	}, 5*time.Second, 10*time.Millisecond)
	return marked
}
