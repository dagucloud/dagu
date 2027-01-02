// Copyright The Dagu Authors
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

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	fileserviceregistry "github.com/dagucloud/dagu/v3/internal/persis/file/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/persis/testutil"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
)

// deleteFixture is a data directory with the namespace weather created.
type deleteFixture struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	registry *namespaceregistry.Registry
	weather  namespace.Namespace
}

func newDeleteFixture(t *testing.T) *deleteFixture {
	t.Helper()
	cfg := namespaceStoresConfig(t)
	cfg.Paths.UsersDir = filepath.Join(cfg.Paths.DataDir, "users")
	cfg.Paths.APIKeysDir = filepath.Join(cfg.Paths.DataDir, "apikeys")
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	weather, err := persisfile.CreateNamespace(context.Background(), cfg, registry, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.NamespacesDir, "weather", "forecast.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	return &deleteFixture{cfg: cfg, server: persisfile.NewServerStores(cfg), registry: registry, weather: weather}
}

func (f *deleteFixture) delete(name string, opts persisfile.DeleteNamespaceOptions) (namespace.Namespace, error) {
	return persisfile.DeleteNamespace(context.Background(), f.cfg, f.server, f.registry, name, opts)
}

func (f *deleteFixture) stores(t *testing.T) *persisfile.NamespaceStores {
	t.Helper()
	stores, err := persisfile.NewNamespaceStores(context.Background(), f.cfg, f.server, f.weather, persisfile.NamespaceStoreOptions{})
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
	assert.FileExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "forecast.yaml"))
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather"))
}

// TestDeleteNamespace proves Spec 102 "Delete": a delete removes the
// namespace's DAG directory, state directories, grants, each API key left
// with no role, and its registry entry.
func TestDeleteNamespace(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	intraday, err := persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "intraday"})
	require.NoError(t, err)
	onWeather := auth.NamespaceGrant{NamespaceID: f.weather.ID, Role: auth.RoleOperator}
	onIntraday := auth.NamespaceGrant{NamespaceID: intraday.ID, Role: auth.RoleViewer}

	users, err := f.server.UserStore()
	require.NoError(t, err)
	user := auth.NewUser("alice", "hash", auth.RoleViewer)
	user.NamespaceGrants = []auth.NamespaceGrant{onWeather, onIntraday}
	require.NoError(t, users.Create(ctx, user))

	keys, err := f.server.APIKeyStore()
	require.NoError(t, err)
	noServerRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	newKey := func(name string, access *auth.WorkspaceAccess, grants ...auth.NamespaceGrant) *auth.APIKey {
		key, err := auth.NewAPIKey(name, "", auth.RoleViewer, "hash-"+name, name, "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-" + name
		key.WorkspaceAccess, key.NamespaceGrants = access, grants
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

	deleted, err := f.delete("Weather", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)
	assert.Equal(t, f.weather.ID, deleted.ID)

	_, err = f.registry.Get(ctx, "weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather"))
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather"))
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "namespaces", "intraday"))

	stored, err := users.GetByID(ctx, user.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.NamespaceGrant{onIntraday}, stored.NamespaceGrants)
	for _, key := range []*auth.APIKey{onlyWeather, workspaceOnly} {
		_, err = keys.GetByID(ctx, key.ID)
		require.ErrorIs(t, err, auth.ErrAPIKeyNotFound, "%s: a key whose only role was on weather is removed", key.Name)
	}
	kept, err := keys.GetByID(ctx, both.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.NamespaceGrant{onIntraday}, kept.NamespaceGrants)
	kept, err = keys.GetByID(ctx, serverWide.ID)
	require.NoError(t, err)
	assert.Empty(t, kept.NamespaceGrants)

	_, err = persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err, "nothing of the deleted namespace refuses a new one of its name")
}

// TestDeleteNamespaceServiceAccounts proves Spec 112 "Namespace Delete": a
// delete removes the namespace's grants from service accounts, and deletes
// each account left with no role together with its keys.
func TestDeleteNamespaceServiceAccounts(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	intraday, err := persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "intraday"})
	require.NoError(t, err)
	onWeather := auth.NamespaceGrant{NamespaceID: f.weather.ID, Role: auth.RoleOperator}
	onIntraday := auth.NamespaceGrant{NamespaceID: intraday.ID, Role: auth.RoleViewer}
	noServerRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}

	accounts := f.server.ServiceAccountStore()
	newAccount := func(name string, grants ...auth.NamespaceGrant) *auth.ServiceAccount {
		account := &auth.ServiceAccount{
			ID: "id-" + name, Name: name, Role: auth.RoleViewer,
			WorkspaceAccess: noServerRole, NamespaceGrants: grants,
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
	newKey := func(name string, account *auth.ServiceAccount, grants ...auth.NamespaceGrant) *auth.APIKey {
		key, err := auth.NewAPIKey(name, "", auth.RoleViewer, "hash-"+name, name, "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-" + name
		key.WorkspaceAccess, key.NamespaceGrants = noServerRole, grants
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

	_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)

	_, err = accounts.GetByID(ctx, gone.ID)
	require.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
	for _, key := range []*auth.APIKey{goneKey, userOnlyWeather} {
		_, err = keys.GetByID(ctx, key.ID)
		require.ErrorIs(t, err, auth.ErrAPIKeyNotFound, key.Name)
	}
	got, err := accounts.GetByID(ctx, kept.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.NamespaceGrant{onIntraday}, got.NamespaceGrants)
	got, err = accounts.GetByID(ctx, unrelated.ID)
	require.NoError(t, err)
	assert.Equal(t, unrelated.NamespaceGrants, got.NamespaceGrants)
	for _, key := range []*auth.APIKey{keptKey, unrelatedKey, userBoth} {
		stored, err := keys.GetByID(ctx, key.ID)
		require.NoError(t, err, key.Name)
		assert.Equal(t, []auth.NamespaceGrant{onIntraday}, stored.NamespaceGrants, key.Name)
	}
	stored, err := keys.GetByID(ctx, staleKey.ID)
	require.NoError(t, err, "a key of an account that keeps a role stays")
	assert.Empty(t, stored.NamespaceGrants)
}

// A key created on an account while a namespace delete removes another
// account is deleted with its own account, so no key outlives its account.
func TestDeleteNamespaceDeletesKeysCreatedMeanwhile(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	onWeather := auth.NamespaceGrant{NamespaceID: f.weather.ID, Role: auth.RoleOperator}
	noServerRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	accounts := f.server.ServiceAccountStore()
	keys, err := f.server.APIKeyStore()
	require.NoError(t, err)
	newAccount := func(name string) *auth.ServiceAccount {
		account := &auth.ServiceAccount{
			ID: "id-" + name, Name: name, Role: auth.RoleViewer,
			WorkspaceAccess: noServerRole, NamespaceGrants: []auth.NamespaceGrant{onWeather},
		}
		require.NoError(t, accounts.Create(ctx, account))
		return account
	}
	newKey := func(name string, account *auth.ServiceAccount, access *auth.WorkspaceAccess) *auth.APIKey {
		key, err := auth.NewAPIKey(name, "", auth.RoleViewer, "hash-"+name, name, "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-" + name
		key.WorkspaceAccess, key.NamespaceGrants = access, []auth.NamespaceGrant{onWeather}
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
	_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{APIKeys: hooked})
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

// TestDeleteNamespaceFinishesPartialRemoval: a delete run again after one
// that removed a state directory's record but not the rest of it removes
// what is left, so a new namespace of the name finds none of it.
func TestDeleteNamespaceFinishesPartialRemoval(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	stateDir := filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather")
	require.NoError(t, os.Remove(filepath.Join(stateDir, "namespace.json")))
	leftover := filepath.Join(stateDir, "leftover.json")
	require.NoError(t, os.WriteFile(leftover, []byte("{}"), 0o600))
	_, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
	require.NoError(t, err)

	_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)
	assert.NoFileExists(t, leftover)
	_, err = persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	assert.NoFileExists(t, leftover)
}

// TestDeleteNamespaceRemovesLinkedState: a delete of a migrated namespace
// removes the state that a link migration made leads to: a state root of
// the namespace linked to namespaces/<name> in the default namespace's same
// root. A link anywhere else, as to a backup laid out alike, is removed
// alone. A protected path in that state, or a record there that cannot be
// read, refuses the delete, and a namespace not made by migration follows no
// link.
func TestDeleteNamespaceRemovesLinkedState(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	_, err := persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	defaults, err := f.cfg.NamespacePaths(namespace.DefaultName)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(defaults.LogDir, 0o750))
	defaultLogs, err := filepath.EvalSymlinks(defaults.LogDir)
	require.NoError(t, err)
	// link makes the log root of namespace name a link to target.
	link := func(t *testing.T, name, target string) {
		t.Helper()
		paths, err := f.cfg.NamespacePaths(name)
		require.NoError(t, err)
		require.NoError(t, os.RemoveAll(paths.LogDir))
		require.NoError(t, os.MkdirAll(filepath.Dir(paths.LogDir), 0o750))
		if err := os.Symlink(target, paths.LogDir); err != nil {
			t.Skipf("symbolic links are not available: %v", err)
		}
	}
	weatherLogs := filepath.Join(defaultLogs, "namespaces", "weather")
	writeFile(t, filepath.Join(weatherLogs, "run.log"))
	link(t, "weather", weatherLogs)
	_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(weatherLogs, "run.log"), "a namespace not made by migration")

	backup := filepath.Join(t.TempDir(), "namespaces", "ops")
	writeFile(t, filepath.Join(backup, "run.log"))
	link(t, "ops", backup)
	_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(backup, "run.log"), "a link migration did not make")

	_, err = persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	logs := filepath.Join(defaultLogs, "namespaces", "ops")
	writeFile(t, filepath.Join(logs, "forecast", "run.log"))
	link(t, "ops", logs)

	f.cfg.Paths.CalendarsDir = filepath.Join(logs, "calendars")
	_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{})
	require.ErrorIs(t, err, namespace.ErrDeleteRefused)
	f.cfg.Paths.CalendarsDir = ""
	require.NoError(t, os.WriteFile(filepath.Join(logs, "namespace.json"), []byte("not a record"), 0o600))
	_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{})
	require.ErrorIs(t, err, namespace.ErrDeleteRefused)
	assert.DirExists(t, logs)
	require.NoError(t, os.Remove(filepath.Join(logs, "namespace.json")))

	_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)
	assert.NoDirExists(t, logs)

	// The default namespace's logs that are themselves namespaces/default
	// on a disk have each namespace's beside them.
	disk := filepath.Join(t.TempDir(), "namespaces")
	require.NoError(t, os.MkdirAll(filepath.Join(disk, "default"), 0o750))
	require.NoError(t, os.RemoveAll(defaults.LogDir))
	if err := os.Symlink(filepath.Join(disk, "default"), defaults.LogDir); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	_, err = persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	beside := filepath.Join(disk, "ops")
	writeFile(t, filepath.Join(beside, "run.log"))
	link(t, "ops", beside)
	_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{})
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

// TestDeleteNamespaceKeepsConcurrentGrantChanges proves that removing the
// grants keeps what another process writes to a user or key right after
// the delete reads it.
func TestDeleteNamespaceKeepsConcurrentGrantChanges(t *testing.T) {
	ctx := context.Background()
	onOther := auth.NamespaceGrant{NamespaceID: "other-namespace", Role: auth.RoleViewer}

	// deleteWithUser deletes weather while change rewrites alice, granted
	// on weather and on other-namespace, and returns her as stored after.
	deleteWithUser := func(t *testing.T, change func(other *store.UserStore, id string)) *auth.User {
		t.Helper()
		f := newDeleteFixture(t)
		user := auth.NewUser("alice", "hash", auth.RoleViewer)
		user.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: f.weather.ID, Role: auth.RoleOperator}, onOther}
		col := testutil.NewMemoryBackend().Collection("users")
		other, err := store.NewUserStore(col)
		require.NoError(t, err)
		require.NoError(t, other.Create(ctx, user))
		users, err := store.NewUserStore(&changeOnGet{Collection: col, id: user.ID, change: func() { change(other, user.ID) }})
		require.NoError(t, err)

		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{Users: users})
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
		assert.Equal(t, []auth.NamespaceGrant{onOther}, stored.NamespaceGrants)
	})

	t.Run("OtherGrantRevoked", func(t *testing.T) {
		stored := deleteWithUser(t, func(other *store.UserStore, id string) {
			current, err := other.GetByID(ctx, id)
			require.NoError(t, err)
			kept := slices.DeleteFunc(slices.Clone(current.NamespaceGrants), func(g auth.NamespaceGrant) bool { return g == onOther })
			_, err = other.SyncAuthorization(ctx, id, current.Role, nil, &kept)
			require.NoError(t, err)
		})
		assert.Empty(t, stored.NamespaceGrants)
	})

	// A key whose only role was on weather gains one on other-namespace.
	t.Run("KeyGrantedElsewhere", func(t *testing.T) {
		f := newDeleteFixture(t)
		key, err := auth.NewAPIKey("ci", "", auth.RoleViewer, "hash-ci", "ci", "admin")
		require.NoError(t, err)
		key.KeyDigest = "digest-ci"
		key.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
		key.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: f.weather.ID, Role: auth.RoleOperator}}
		col := testutil.NewMemoryBackend().Collection("api_keys")
		other, err := store.NewAPIKeyStore(col)
		require.NoError(t, err)
		require.NoError(t, other.Create(ctx, key))
		keys, err := store.NewAPIKeyStore(&changeOnGet{Collection: col, id: key.ID, change: func() {
			current, err := other.GetByID(ctx, key.ID)
			require.NoError(t, err)
			current.NamespaceGrants = append(current.NamespaceGrants, onOther)
			require.NoError(t, other.Update(ctx, current))
		}})
		require.NoError(t, err)

		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{APIKeys: keys})
		require.NoError(t, err)
		stored, err := other.GetByID(ctx, key.ID)
		require.NoError(t, err, "the key has a role on other-namespace")
		assert.Equal(t, []auth.NamespaceGrant{onOther}, stored.NamespaceGrants)
	})
}

// fakeWiki reports in-place wiki pages for every migrated namespace while
// pages is set, and records the namespaces whose history it settles.
type fakeWiki struct {
	pages   bool
	settled []string
}

func (w *fakeWiki) InPlacePages(context.Context, namespace.Namespace) (bool, error) {
	return w.pages, nil
}

func (w *fakeWiki) SettleHistory(_ context.Context, p namespace.Namespace) error {
	w.settled = append(w.settled, p.Name)
	return nil
}

// TestDeleteNamespaceRefusals proves Spec 102 "Errors" for delete: each
// refusal changes nothing.
func TestDeleteNamespaceRefusals(t *testing.T) {
	ctx := context.Background()

	t.Run("Default", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.delete("DEFAULT", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDefaultNamespace)
	})
	t.Run("NotFound", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.delete("nowhere", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrNotFound)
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
		// A run waiting in a queue every namespace shares counts too.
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
				Namespace: dispatch.NamespaceScope{ID: f.weather.ID},
			}))
		}},
		"LeasedRun": {reason: "held by worker worker-1", setup: func(t *testing.T, f *deleteFixture) {
			require.NoError(t, f.server.DAGRunLeaseStore.Upsert(ctx, dispatch.DAGRunLease{
				AttemptKey: "key-1", DAGRun: ir.NewDAGRunRef("forecast", "run-1"), AttemptID: "attempt-1",
				WorkerID: "worker-1", ClaimedAt: time.Now().UnixMilli(), LastHeartbeatAt: time.Now().UnixMilli(),
				Namespace: dispatch.NamespaceScope{ID: f.weather.ID, Library: true},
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
			gitTrack(t, f.cfg.Paths.NamespacesDir, "weather/forecast.yaml")
		}},
		"RepositoryInside": {reason: "vendor", setup: func(t *testing.T, f *deleteFixture) {
			writeFile(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "vendor", "lib.yaml"))
			gitTrack(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "vendor"), "lib.yaml")
		}},
		// A checkout that the delete would remove loses its history,
		// whatever its index tracks.
		"EmptyRepositoryInside": {reason: "vendor", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "vendor"))
		}},
		"EmptyRepositoryAtDAGs": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather"))
		}},
		// A bare repository has no .git entry and no index.
		"BareRepositoryInside": {reason: "mirror.git", setup: func(t *testing.T, f *deleteFixture) {
			_, err := git.PlainInit(filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "mirror.git"), true)
			require.NoError(t, err)
		}},
		// A worktree's .git is a file, which names no index to read.
		"WorktreeAround": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.NamespacesDir, ".git"), []byte("gitdir: elsewhere\n"), 0o600))
		}},
		// namespaces_dir links into a checkout that tracks the DAG.
		"RepositoryThroughLink": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			checkout := filepath.Join(t.TempDir(), "checkout")
			require.NoError(t, os.MkdirAll(checkout, 0o750))
			require.NoError(t, os.Rename(f.cfg.Paths.NamespacesDir, filepath.Join(checkout, "namespaces")))
			require.NoError(t, os.Symlink(filepath.Join(checkout, "namespaces"), f.cfg.Paths.NamespacesDir))
			gitTrack(t, checkout, "namespaces/weather/forecast.yaml")
		}},
		"CorruptIndex": {reason: "tracks files", setup: func(t *testing.T, f *deleteFixture) {
			gitTrack(t, f.cfg.Paths.NamespacesDir)
			require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Paths.NamespacesDir, ".git", "index"), []byte("not an index"), 0o600))
		}},
		"ProtectedPath": {reason: "paths.calendars_dir", setup: func(_ *testing.T, f *deleteFixture) {
			f.cfg.Paths.CalendarsDir = filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "calendars")
		}},
		"ProtectedPathInState": {reason: "paths.calendars_dir", setup: func(_ *testing.T, f *deleteFixture) {
			f.cfg.Paths.CalendarsDir = filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather", "calendars")
		}},
		"OwnsConnections": {reason: "owns the connections alerts, mail", setup: func(t *testing.T, f *deleteFixture) {
			conns, err := f.server.ConnectionStore()
			require.NoError(t, err)
			for _, name := range []string{"mail", "alerts"} {
				_, err := conns.Create(ctx, &connection.Connection{
					Namespace: "weather", Name: name, Provider: connection.ProviderGoogle, App: "app-1",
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
			_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
			require.ErrorIs(t, err, namespace.ErrDeleteRefused)
			require.ErrorContains(t, err, refusal.reason)
			f.requireKept(t)
		})
	}

	// A namespace marked deleting takes no new connection, since its delete
	// has checked that it owns none.
	t.Run("ConnectionWhileDeleting", func(t *testing.T) {
		f := newDeleteFixture(t)
		_, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
		require.NoError(t, err)
		conns, err := f.server.ConnectionStore()
		require.NoError(t, err)
		_, err = conns.Create(ctx, &connection.Connection{
			Namespace: "weather", Name: "mail", Provider: connection.ProviderGoogle, App: "app-1",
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
		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
		f.requireKept(t)

		// Also when a check before the mark refuses it.
		_, err = f.registry.SetDeleting(ctx, f.weather.ID, true)
		require.NoError(t, err)
		gitTrack(t, f.cfg.Paths.NamespacesDir, "weather/forecast.yaml")
		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
		f.requireKept(t)
	})

	// A DAG directory that is a link leading nowhere, which a checkout
	// tracks, refuses the delete that would remove the link.
	t.Run("TrackedDanglingLink", func(t *testing.T) {
		f := newDeleteFixture(t)
		dir := filepath.Join(f.cfg.Paths.NamespacesDir, "weather")
		require.NoError(t, os.RemoveAll(dir))
		if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), dir); err != nil {
			t.Skipf("symbolic links are not available: %v", err)
		}
		gitTrack(t, f.cfg.Paths.NamespacesDir, "weather")
		_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
		_, err = os.Lstat(dir)
		require.NoError(t, err)
	})

	// A refused delete of a missing namespace leaves it missing.
	t.Run("MissingNamespace", func(t *testing.T) {
		f := newDeleteFixture(t)
		writeRunWithStatus(t, f.stores(t).DAGRunRepository, ir.Waiting)
		dagsDir := filepath.Join(f.cfg.Paths.NamespacesDir, "weather")
		require.NoError(t, os.RemoveAll(dagsDir))
		_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
		assert.NoDirExists(t, dagsDir)
		p, err := f.registry.Get(ctx, "weather")
		require.NoError(t, err)
		state, err := f.server.NamespaceState(ctx, p)
		require.NoError(t, err)
		assert.Equal(t, persisfile.NamespaceStateMissing, state)
	})

	// A browser session keeps its browser open on a profile in the
	// namespace's state directory, which the delete would remove.
	t.Run("OpenBrowserSession", func(t *testing.T) {
		f := newDeleteFixture(t)
		profile := filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather", "state", "browser", "profiles", "shop")
		require.NoError(t, os.MkdirAll(profile, 0o700))
		sessions := browserhost.NewInteractiveStore(filepath.Join(f.cfg.Paths.DataDir, browserhost.DataDirName))
		session := browserhost.Record{ID: "ab2cd3ef4g", State: browserhost.StateInteractive, Profile: "shop", UserDataDir: profile}
		require.NoError(t, sessions.Save(session))
		_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
		require.ErrorContains(t, err, `browser profile "shop" is held by browser session ab2cd3ef4g; close it with "dagu browser session close ab2cd3ef4g"`)
		f.requireKept(t)
		assert.DirExists(t, profile)

		session.State = browserhost.StateEnded
		require.NoError(t, sessions.Save(session))
		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.NoError(t, err, "an ended session holds no profile")
		assert.NoDirExists(t, profile)
	})

	t.Run("InPlaceWikiPages", func(t *testing.T) {
		f := newDeleteFixture(t)
		migrated, err := persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "ops", MigratedFrom: "ops"})
		require.NoError(t, err)
		wiki := &fakeWiki{pages: true}
		_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{Wiki: wiki})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
		require.ErrorContains(t, err, "holds pages")
		kept, err := f.registry.Get(ctx, "ops")
		require.NoError(t, err)
		assert.Equal(t, migrated.ID, kept.ID)
		assert.Empty(t, wiki.settled)

		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{Wiki: wiki})
		require.NoError(t, err, "only a migrated namespace reads a wiki folder in place")

		wiki.pages = false
		_, err = f.delete("ops", persisfile.DeleteNamespaceOptions{Wiki: wiki})
		require.NoError(t, err)
		assert.Equal(t, []string{"ops"}, wiki.settled, "the history of a deleted migrated namespace is settled")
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

// TestDeleteNamespaceAllowsUntrackingRepository proves that a git checkout
// that tracks nothing in the namespace's DAG directory, such as a dotfiles
// repository in the home directory, does not refuse the delete.
func TestDeleteNamespaceAllowsUntrackingRepository(t *testing.T) {
	f := newDeleteFixture(t)
	home := filepath.Dir(f.cfg.Paths.NamespacesDir)
	writeFile(t, filepath.Join(home, ".bashrc"))
	gitTrack(t, home, ".bashrc")

	_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather"))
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

// TestDeleteNamespaceWaitsForRelease proves that a delete removes nothing
// until every live process has recorded the release of the namespace, and
// that one that is not released in time is refused.
func TestDeleteNamespaceWaitsForRelease(t *testing.T) {
	ctx := context.Background()
	persisfile.SetReleaseWait(t, 10*time.Second, 10*time.Millisecond)
	f := newDeleteFixture(t)
	scheduler := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
	require.NoError(t, scheduler.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))
	t.Cleanup(func() { scheduler.Unregister(ctx) })

	done := make(chan error, 1)
	go func() {
		_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
		done <- err
	}()
	marked := waitMarked(t, f)
	select {
	case err := <-done:
		t.Fatalf("the delete ended before the scheduler released the namespace: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	assert.DirExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather"))

	require.NoError(t, scheduler.SetReleasedNamespaces(ctx, []string{marked.DeleteMark}))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the delete did not end once the scheduler released the namespace")
	}
	assert.NoDirExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather"))

	t.Run("NotReleased", func(t *testing.T) {
		persisfile.SetReleaseWait(t, 100*time.Millisecond, 10*time.Millisecond)
		f := newDeleteFixture(t)
		holder := fileserviceregistry.New(f.cfg.Paths.ServiceRegistryDir)
		require.NoError(t, holder.Register(ctx, serviceregistry.ServiceNameServer, serviceregistry.HostInfo{ID: "server-1"}))
		t.Cleanup(func() { holder.Unregister(ctx) })

		_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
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
		require.NoError(t, holder.SetReleasedNamespaces(ctx, []string{earlier.DeleteMark}))

		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrDeleteRefused)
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
			_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
			done <- err
		}()
		marked := waitMarked(t, f)
		gitTrack(t, f.cfg.Paths.NamespacesDir, "weather/forecast.yaml")
		require.NoError(t, holder.SetReleasedNamespaces(ctx, []string{marked.DeleteMark}))
		require.ErrorIs(t, <-done, namespace.ErrDeleteRefused)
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
			_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
			done <- err
		}()
		marked := waitMarked(t, f)
		_, err := persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "intraday"})
		require.ErrorIs(t, err, namespace.ErrLifecycleBusy)
		_, err = f.delete("weather", persisfile.DeleteNamespaceOptions{})
		require.ErrorIs(t, err, namespace.ErrLifecycleBusy)
		require.NoError(t, holder.SetReleasedNamespaces(ctx, []string{marked.DeleteMark}))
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
			_, err := persisfile.DeleteNamespace(deleteCtx, f.cfg, f.server, f.registry, "weather", persisfile.DeleteNamespaceOptions{})
			done <- err
		}()
		waitMarked(t, f)
		writer := dirlock.New(filepath.Join(f.cfg.Paths.DataDir, "namespaces.lock"), nil)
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
// process then releases the namespace or the delete is refused.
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
		_, err := f.delete("weather", persisfile.DeleteNamespaceOptions{})
		done <- err
	}()
	marked := waitMarked(t, f)
	lockDir := filepath.Join(f.cfg.Paths.DataDir, "namespaces-lifecycle.lock")
	require.NoError(t, dirlock.ForceUnlock(lockDir))
	taker := dirlock.New(lockDir, nil)
	require.NoError(t, taker.TryLock())
	t.Cleanup(func() { _ = taker.Unlock() })

	if !refused {
		require.NoError(t, holder.SetReleasedNamespaces(ctx, []string{marked.DeleteMark}))
	}
	require.ErrorIs(t, <-done, namespace.ErrLifecycleBusy)
	p, err := f.registry.Get(ctx, "weather")
	require.NoError(t, err)
	assert.True(t, p.Deleting)
	assert.FileExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "forecast.yaml"))
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather"))
}

// waitMarked waits until weather is marked deleting and returns it.
func waitMarked(t *testing.T, f *deleteFixture) namespace.Namespace {
	t.Helper()
	var marked namespace.Namespace
	require.Eventually(t, func() bool {
		p, err := f.registry.Get(context.Background(), "weather")
		marked = p
		return err == nil && p.Deleting
	}, 5*time.Second, 10*time.Millisecond)
	return marked
}
