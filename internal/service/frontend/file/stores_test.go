// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/audit"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
)

func storesTestConfig(tmpDir string, ia config.InitialAdmin) *config.Config {
	return &config.Config{
		Paths: config.PathsConfig{
			UsersDir:    filepath.Join(tmpDir, "users"),
			APIKeysDir:  filepath.Join(tmpDir, "apikeys"),
			WebhooksDir: filepath.Join(tmpDir, "webhooks"),
			DataDir:     filepath.Join(tmpDir, "data"),
		},
		Server: config.Server{
			Auth: config.Auth{
				Mode: config.AuthModeBuiltin,
				Builtin: config.AuthBuiltin{
					Token: config.TokenConfig{
						Secret: "test-secret-for-jwt-signing",
						TTL:    24 * time.Hour,
					},
					InitialAdmin: ia,
				},
			},
		},
	}
}

// newTestBuiltinAuth sets up builtin auth for the default project.
func newTestBuiltinAuth(t *testing.T, cfg *config.Config) (builtinAuth, error) {
	t.Helper()
	server := persisfile.NewServerStores(cfg)
	settings, err := persisfile.NewProjectSettings(cfg, server, project.DefaultName)
	require.NoError(t, err)
	return newBuiltinAuth(t.Context(), cfg, server, settings)
}

func TestNewBuiltinAuthServiceAutoProvision(t *testing.T) {
	t.Parallel()

	t.Run("ProvisionsAdminWhenNoUsers", func(t *testing.T) {
		t.Parallel()
		cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{
			Username: "testadmin",
			Password: "securepass123",
		})

		result, err := newTestBuiltinAuth(t, cfg)
		require.NoError(t, err)
		assert.False(t, result.setupRequired, "setup should not be required after auto-provisioning")

		count, err := result.service.CountUsers(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)

		user, err := result.userStore.GetByUsername(t.Context(), "testadmin")
		require.NoError(t, err)
		assert.Equal(t, "testadmin", user.Username)
		assert.Equal(t, authmodel.RoleAdmin, user.Role)
	})

	t.Run("SkipsWhenUsersExist", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		cfg := storesTestConfig(tmpDir, config.InitialAdmin{
			Username: "testadmin",
			Password: "securepass123",
		})

		store, err := persiststore.NewUserStore(persisfile.NewCollection(cfg.Paths.UsersDir))
		require.NoError(t, err)
		existing := authmodel.NewUser("existinguser", "$2a$12$K8gHXqrFdFvMwJBG0VlJGuAGz3FwBmTm8xnNQblN2tCxrQgPLmwHa", authmodel.RoleAdmin)
		require.NoError(t, store.Create(t.Context(), existing))

		result, err := newTestBuiltinAuth(t, cfg)
		require.NoError(t, err)
		assert.False(t, result.setupRequired)

		count, err := result.service.CountUsers(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
	})

	t.Run("SkipsWhenNotConfigured", func(t *testing.T) {
		t.Parallel()
		cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{})

		result, err := newTestBuiltinAuth(t, cfg)
		require.NoError(t, err)
		assert.True(t, result.setupRequired, "setup should be required when initial_admin is not configured")
	})

	t.Run("FailsOnInvalidPassword", func(t *testing.T) {
		t.Parallel()
		cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{
			Username: "testadmin",
			Password: "short",
		})

		_, err := newTestBuiltinAuth(t, cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to auto-provision initial admin user")
	})

	t.Run("Idempotent", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		cfg := storesTestConfig(tmpDir, config.InitialAdmin{
			Username: "testadmin",
			Password: "securepass123",
		})

		result, err := newTestBuiltinAuth(t, cfg)
		require.NoError(t, err)
		assert.False(t, result.setupRequired)

		result, err = newTestBuiltinAuth(t, cfg)
		require.NoError(t, err)
		assert.False(t, result.setupRequired)

		count, err := result.service.CountUsers(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
	})
}

func TestNewBuiltinAuthServiceUserCanAuthenticate(t *testing.T) {
	t.Parallel()
	cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{
		Username: "authadmin",
		Password: "mypassword123",
	})

	result, err := newTestBuiltinAuth(t, cfg)
	require.NoError(t, err)

	user, err := result.service.Authenticate(t.Context(), "authadmin", "mypassword123")
	require.NoError(t, err)
	assert.Equal(t, "authadmin", user.Username)
	assert.Equal(t, authmodel.RoleAdmin, user.Role)

	_, err = result.service.Authenticate(t.Context(), "authadmin", "wrongpassword")
	require.Error(t, err)
}

func TestResolveTokenSecret(t *testing.T) {
	t.Parallel()

	t.Run("configured secret takes precedence", func(t *testing.T) {
		t.Parallel()
		cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{})
		ctx := t.Context()
		authDir := filepath.Join(cfg.Paths.DataDir, "auth")
		require.NoError(t, os.MkdirAll(authDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(authDir, "token_secret"), []byte("file-secret"), 0o600))

		secret, err := resolveTokenSecret(ctx, cfg)
		require.NoError(t, err)
		assert.Equal(t, []byte(cfg.Server.Auth.Builtin.Token.Secret), secret.SigningKey())
	})

	t.Run("persistent secret is used when configuration is empty", func(t *testing.T) {
		t.Parallel()
		cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{})
		ctx := t.Context()
		cfg.Server.Auth.Builtin.Token.Secret = ""

		first, err := resolveTokenSecret(ctx, cfg)
		require.NoError(t, err)
		second, err := resolveTokenSecret(ctx, cfg)
		require.NoError(t, err)
		assert.Equal(t, first.SigningKey(), second.SigningKey())
	})
}

func TestNewStoresFailsWhenEventStorageIsUnavailable(t *testing.T) {
	t.Parallel()

	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("not a directory"), 0o600))
	cfg := &config.Config{
		EventStore: config.EventStoreConfig{Enabled: true},
		Paths:      config.PathsConfig{EventStoreDir: filepath.Join(blocker, "events")},
	}

	_, err := newStores(t, cfg)
	require.ErrorContains(t, err, "failed to initialize event store")
}

func TestNewStoresProvidesWorkspaceBaseConfig(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			DAGsDir:        filepath.Join(root, "dags"),
			WikiDir:        filepath.Join(root, "wiki"),
			DataDir:        filepath.Join(root, "data"),
			BaseConfig:     filepath.Join(root, "base.yaml"),
			RemoteNodesDir: filepath.Join(root, "remote-nodes"),
			WorkspacesDir:  filepath.Join(root, "workspaces"),
			ViewsDir:       filepath.Join(root, "views"),
		},
		Server: config.Server{Auth: config.Auth{Mode: config.AuthModeNone}},
	}

	stores, err := newStores(t, cfg)
	require.NoError(t, err)
	require.NotNil(t, stores.WorkspaceBaseConfig)

	workspaceStore, err := stores.WorkspaceBaseConfig("operations")
	require.NoError(t, err)
	require.NoError(t, workspaceStore.UpdateSpec(t.Context(), []byte("max_active_runs: 2\n")))
	spec, err := workspaceStore.GetSpec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "max_active_runs: 2\n", spec)
}

// While connections are off, the server builds no connection store and
// creates none of its directories. Turned on, it builds the store.
func TestNewStoresConnections(t *testing.T) {
	t.Parallel()

	for _, connectionsOn := range []bool{false, true} {
		root := t.TempDir()
		cfg := &config.Config{
			Paths: config.PathsConfig{
				DAGsDir:        filepath.Join(root, "dags"),
				WikiDir:        filepath.Join(root, "wiki"),
				DataDir:        filepath.Join(root, "data"),
				RemoteNodesDir: filepath.Join(root, "remote-nodes"),
				WorkspacesDir:  filepath.Join(root, "workspaces"),
				ViewsDir:       filepath.Join(root, "views"),
			},
			Server:             config.Server{Auth: config.Auth{Mode: config.AuthModeNone}},
			ConnectionsEnabled: connectionsOn,
		}

		stores, err := newStores(t, cfg)
		require.NoError(t, err)
		assert.Equal(t, connectionsOn, stores.Connections != nil)
		for _, dir := range []string{"oauth-apps", "connections", "connection-tokens", "connection-catalogs"} {
			_, err := os.Stat(filepath.Join(cfg.Paths.DataDir, dir))
			assert.Equal(t, connectionsOn, err == nil, dir)
		}
	}
}

// The server's API, connect engine, and broker write through one
// connection store, which reports each status change and removal to the
// handler that the server sets, and nothing for a write that changes
// neither.
func TestNewStoresReportConnectionChanges(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			DAGsDir:        filepath.Join(root, "dags"),
			WikiDir:        filepath.Join(root, "wiki"),
			DataDir:        filepath.Join(root, "data"),
			RemoteNodesDir: filepath.Join(root, "remote-nodes"),
			WorkspacesDir:  filepath.Join(root, "workspaces"),
			ViewsDir:       filepath.Join(root, "views"),
		},
		Server:             config.Server{Auth: config.Auth{Mode: config.AuthModeNone}},
		ConnectionsEnabled: true,
	}
	stores, err := newStores(t, cfg)
	require.NoError(t, err)
	var changes atomic.Int32
	stores.ConnectEvents.HandleChanged(func() { changes.Add(1) })

	ctx := t.Context()
	conn, err := stores.Connections.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work", Provider: connection.ProviderOAuth2, App: "app", Grant: connection.GrantClientCredentials,
	})
	require.NoError(t, err)
	update := func(fn func(*connection.TokenState)) {
		_, err := stores.Connections.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
			fn(st)
			return nil
		})
		require.NoError(t, err)
	}
	update(func(st *connection.TokenState) { st.StatusReason = "refused" })
	assert.Zero(t, changes.Load())
	update(func(st *connection.TokenState) { st.Status = connection.TokenStatusConnected })
	assert.Equal(t, int32(1), changes.Load())
	require.NoError(t, stores.Connect.Remove(ctx, conn))
	assert.Equal(t, int32(2), changes.Load())
}

// While projects are on, the server records the status change of a
// project's connection in that project's event store, where the project's
// notification monitor reads it, and the notification connection's in the
// default project's.
func TestNewStoresRecordConnectionEventsInProject(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			DAGsDir:     filepath.Join(root, "dags"),
			ProjectsDir: filepath.Join(root, "projects"),
			DataDir:     filepath.Join(root, "data"),
		},
		Server:             config.Server{Auth: config.Auth{Mode: config.AuthModeNone}},
		ProjectsEnabled:    true,
		ConnectionsEnabled: true,
	}
	cfg.EventStore.Enabled = true
	stores, err := newStores(t, cfg)
	require.NoError(t, err)
	require.NotNil(t, stores.RecordConnectionStatus)
	for _, key := range []connection.Key{{Workspace: "ops", Name: "mail"}, {Name: "notify"}} {
		stores.RecordConnectionStatus(t.Context(), broker.StatusChange{Connection: key, ConnectionID: key.Name,
			ConnectionFrom: connection.TokenStatusConnected, ConnectionTo: connection.TokenStatusNeedsReconnect})
	}

	recorded := func(name string) []string {
		paths, err := persisfile.ProjectStorePaths(cfg, name)
		require.NoError(t, err)
		collector, err := fileeventstore.NewCollector(paths.EventStoreDir, 0)
		require.NoError(t, err)
		require.NoError(t, collector.DrainOnce(t.Context()))
		store, err := fileeventstore.New(paths.EventStoreDir)
		require.NoError(t, err)
		result, err := store.Query(t.Context(), eventstore.QueryFilter{Kind: eventstore.KindConnection})
		require.NoError(t, err)
		var keys []string
		for _, event := range result.Entries {
			change, err := eventstore.ConnectionChangeFromEvent(event)
			require.NoError(t, err)
			keys = append(keys, change.Connections[0].Key())
		}
		return keys
	}
	assert.Equal(t, []string{"ops/mail"}, recorded("ops"))
	assert.Equal(t, []string{".notification/notify"}, recorded(project.DefaultName))
}

// A server whose secret store failed to start cannot mask the stored secret
// values, so its audit entries must not carry the masked marker.
func TestNewStoresMarksNoAuditEntryWithoutSecretStore(t *testing.T) {
	// An empty key falls through to the key file, which the blocker hides.
	t.Setenv("DAGU_ENCRYPTION_KEY", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "auth"), []byte("not a directory"), 0o600))
	cfg := &config.Config{
		Paths: config.PathsConfig{
			DAGsDir:        filepath.Join(root, "dags"),
			WikiDir:        filepath.Join(root, "wiki"),
			DataDir:        dataDir,
			AdminLogsDir:   filepath.Join(root, "admin"),
			RemoteNodesDir: filepath.Join(root, "remote-nodes"),
			WorkspacesDir:  filepath.Join(root, "workspaces"),
			ViewsDir:       filepath.Join(root, "views"),
		},
		Server: config.Server{
			Auth:  config.Auth{Mode: config.AuthModeNone},
			Audit: config.AuditConfig{Enabled: true},
		},
	}
	stores, err := newStores(t, cfg)
	require.NoError(t, err)
	require.Nil(t, stores.Secret, "the secret store must fail to start")

	require.NoError(t, stores.Audit.Append(t.Context(), audit.NewEntry(audit.CategoryTerminal, "command", "u", "alice")))

	result, err := stores.Audit.Query(t.Context(), audit.QueryFilter{})
	require.NoError(t, err)
	require.Len(t, result.Entries, 1)
	assert.False(t, result.Entries[0].Masked)
}

func TestNewWikiStoreCreatesWikiDirectory(t *testing.T) {
	t.Parallel()

	wikiDir := filepath.Join(t.TempDir(), "nested", "wiki")
	wikiStore, err := newWikiStore(&config.Config{Paths: config.PathsConfig{WikiDir: wikiDir}})

	require.NoError(t, err)
	assert.NotNil(t, wikiStore)
	info, statErr := os.Stat(wikiDir)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir())
}

func TestNewWikiStoreReturnsDirectoryCreationError(t *testing.T) {
	t.Parallel()

	blockingFile := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blockingFile, []byte("content"), 0o600))
	wikiStore, err := newWikiStore(&config.Config{
		Paths: config.PathsConfig{WikiDir: filepath.Join(blockingFile, "wiki")},
	})

	require.Error(t, err)
	assert.Nil(t, wikiStore)
}

func TestNewWikiStoreDataLayoutCompatibility(t *testing.T) {
	t.Parallel()

	t.Run("fresh store uses Wiki data directory", func(t *testing.T) {
		dataDir := t.TempDir()
		wikiStore, err := newWikiStore(&config.Config{Paths: config.PathsConfig{
			WikiDir: filepath.Join(t.TempDir(), "wiki"),
			DataDir: dataDir,
		}})
		require.NoError(t, err)
		require.NoError(t, wikiStore.Create(t.Context(), "runbook", "first"))
		require.NoError(t, wikiStore.Update(t.Context(), "runbook", "second"))

		_, err = os.Stat(filepath.Join(dataDir, "wiki", "revisions.json"))
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(dataDir, "docs"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("existing legacy data directory stays in place", func(t *testing.T) {
		dataDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dataDir, "docs"), 0o750))
		wikiStore, err := newWikiStore(&config.Config{Paths: config.PathsConfig{
			WikiDir: filepath.Join(t.TempDir(), "wiki"),
			DataDir: dataDir,
		}})
		require.NoError(t, err)
		require.NoError(t, wikiStore.Create(t.Context(), "runbook", "first"))
		require.NoError(t, wikiStore.Update(t.Context(), "runbook", "second"))

		_, err = os.Stat(filepath.Join(dataDir, "docs", "revisions.json"))
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(dataDir, "wiki"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("ambiguous data directories are rejected", func(t *testing.T) {
		dataDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dataDir, "wiki"), 0o750))
		require.NoError(t, os.Mkdir(filepath.Join(dataDir, "docs"), 0o750))

		wikiStore, err := newWikiStore(&config.Config{Paths: config.PathsConfig{
			WikiDir: filepath.Join(t.TempDir(), "wiki"),
			DataDir: dataDir,
		}})
		require.Error(t, err)
		assert.Nil(t, wikiStore)
		assert.Contains(t, err.Error(), "both")
	})
}

// TestStoresBumpDAGChangeMarker verifies that editing the global or a workspace
// base configuration signals DAG changes to schedulers on other hosts.
func TestStoresBumpDAGChangeMarker(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		update func(t *testing.T, stores frontend.Stores)
	}{
		{
			name: "GlobalBaseConfig",
			update: func(t *testing.T, stores frontend.Stores) {
				require.NotNil(t, stores.BaseConfig)
				require.NoError(t, stores.BaseConfig.UpdateSpec(t.Context(), []byte("env:\n  - A=1\n")))
			},
		},
		{
			name: "WorkspaceBaseConfig",
			update: func(t *testing.T, stores frontend.Stores) {
				store, err := stores.WorkspaceBaseConfig("team")
				require.NoError(t, err)
				require.NoError(t, store.UpdateSpec(t.Context(), []byte("env:\n  - A=1\n")))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			cfg := storesTestConfig(tmpDir, config.InitialAdmin{})
			cfg.Paths.DAGsDir = filepath.Join(tmpDir, "dags")
			cfg.Paths.BaseConfig = filepath.Join(tmpDir, "base.yaml")
			require.NoError(t, os.MkdirAll(filepath.Join(cfg.Paths.DAGsDir, "workspaces", "team"), 0o750))

			stores, err := newStores(t, cfg)
			require.NoError(t, err)

			markerPath := defaultSettings(t, cfg, persisfile.NewServerStores(cfg)).DAGChangeMarkerPath()
			require.NotEmpty(t, markerPath)
			require.NoFileExists(t, markerPath)
			tc.update(t, stores)
			assert.FileExists(t, markerPath)
		})
	}
}

// newStores opens the stores of a server that serves the default project.
func newStores(t *testing.T, cfg *config.Config) (frontend.Stores, error) {
	t.Helper()
	server := persisfile.NewServerStores(cfg)
	return NewStores(t.Context(), cfg, server, defaultSettings(t, cfg, server))
}

func defaultSettings(t *testing.T, cfg *config.Config, server *persisfile.ServerStores) *persisfile.ProjectSettings {
	t.Helper()
	settings, err := persisfile.NewProjectSettings(cfg, server, project.DefaultName)
	require.NoError(t, err)
	return settings
}

func initialServiceAccountKeyFile(t *testing.T) (path, key string) {
	t.Helper()
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	raw[0] |= 1
	key = "dagu_" + stringutil.Base58Encode(raw)
	path = filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(path, []byte(key+"\n"), 0o600))
	return path, key
}

func TestNewBuiltinAuthProvisionsInitialServiceAccounts(t *testing.T) {
	t.Parallel()

	newEntry := func(name, file string) authmodel.InitialServiceAccount {
		return authmodel.InitialServiceAccount{
			Name:            name,
			Role:            authmodel.RoleOperator,
			WorkspaceAccess: authmodel.AllWorkspaceAccess(),
			AllowedSurfaces: []authmodel.APIKeySurface{authmodel.APIKeySurfaceA2A},
			APIKeyFile:      file,
		}
	}

	t.Run("ConcurrentStartsAcceptTheKey", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		fileA, keyA := initialServiceAccountKeyFile(t)
		fileB, keyB := initialServiceAccountKeyFile(t)
		cfg := storesTestConfig(tmpDir, config.InitialAdmin{})
		cfg.Server.Auth.Builtin.InitialServiceAccounts = []authmodel.InitialServiceAccount{
			newEntry("orqlet-a2a", fileA), newEntry("orqlet-b2b", fileB),
		}

		results := make([]builtinAuth, 3)
		errs := make([]error, len(results))
		var wg sync.WaitGroup
		for i := range results {
			wg.Go(func() { results[i], errs[i] = newTestBuiltinAuth(t, cfg) })
		}
		wg.Wait()

		for i, result := range results {
			require.NoError(t, errs[i])
			for _, key := range []string{keyA, keyB} {
				got, err := result.service.ValidateAPIKey(t.Context(), key)
				require.NoError(t, err)
				assert.Equal(t, authmodel.RoleOperator, got.Role)
			}
		}
		accounts, err := results[0].service.ListServiceAccounts(t.Context())
		require.NoError(t, err)
		require.Len(t, accounts, 2)
		for _, account := range accounts {
			assert.Len(t, account.Keys, 1)
		}
	})

	t.Run("InvalidFileFailsStartup", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "key")
		require.NoError(t, os.WriteFile(file, []byte("dagu_notakey"), 0o600))
		cfg := storesTestConfig(t.TempDir(), config.InitialAdmin{})
		cfg.Server.Auth.Builtin.InitialServiceAccounts = []authmodel.InitialServiceAccount{newEntry("bad", file)}

		_, err := newTestBuiltinAuth(t, cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "initial_service_accounts")
		assert.NotContains(t, err.Error(), "notakey")
	})
}
