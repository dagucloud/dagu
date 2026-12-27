// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

const sampleDAG = "etl"

var sampleState = dagrun.StateRef{Scope: dagrun.StateScopeGlobal, Store: sampleDAG, Key: "cursor"}

// Each namespace, the default one included, keeps the same DAG's records apart
// from the others, in its own state directory.
func TestNamespaceStoresKeepNamespacesApart(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	server := persisfile.NewServerStores(cfg)

	secretIDs := map[string]string{}
	opened := map[string]*persisfile.NamespaceStores{}
	for _, name := range []string{namespace.DefaultName, "weather"} {
		stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: name}, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		opened[name] = stores
		secretIDs[name] = writeSample(t, stores, name)
	}

	for name, stores := range opened {
		assertSample(t, readersOf(ctx, stores), secretIDs[name], name)
	}
	for _, name := range []string{namespace.DefaultName, "weather"} {
		state := filepath.Join(cfg.Paths.DataDir, "namespaces", name)
		for _, dir := range []string{"runs", "settings/secrets", "state/dag-state", "state/queue"} {
			assert.DirExists(t, filepath.Join(state, filepath.FromSlash(dir)))
		}
	}
	assert.Equal(t, filepath.Join(cfg.Paths.NamespacesDir, "weather"), opened["weather"].Paths.DAGsDir)
	assert.NoDirExists(t, opened["weather"].Paths.DAGsDir, "creating the namespace makes its DAG directory, not opening its stores")
}

// Another repository of a namespace's DAG files, as a CLI command opens,
// neither makes the namespace's DAG directory nor seeds it with example DAGs.
// Only the default namespace's DAG directory gets them.
func TestNamespaceStoresOnSeedNoExamples(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	cfg.Core.SkipExamples = false
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), namespace.Namespace{Name: "weather"}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)

	_, err = stores.OpenDAGRepository()
	require.NoError(t, err)
	assert.NoDirExists(t, stores.Paths.DAGsDir)

	require.NoError(t, os.MkdirAll(stores.Paths.DAGsDir, 0o750))
	_, err = stores.OpenDAGRepository()
	require.NoError(t, err)
	entries, err := os.ReadDir(stores.Paths.DAGsDir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A namespace's own queues leave out the queues config.yaml defines, which
// every namespace shares.
func TestNamespaceStoresOnOwnQueues(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	cfg.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: "shared", MaxActiveRuns: 1}}}
	server := persisfile.NewServerStores(cfg)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{ID: "id-weather", Name: "weather"},
		persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	require.NoError(t, stores.QueueStore.Enqueue(ctx, "shared", queue.QueuePriorityLow, ir.NewDAGRunRef("report", "r1")))
	require.NoError(t, stores.QueueStore.Enqueue(ctx, sampleDAG, queue.QueuePriorityLow, ir.NewDAGRunRef(sampleDAG, "r2")))

	own, err := stores.OwnQueueStore().Summaries(ctx)

	require.NoError(t, err)
	require.Len(t, own, 1)
	assert.Equal(t, sampleDAG, own[0].Name)
}

// Every namespace encrypts its secrets with the server's key and keeps no key
// of its own, so its secrets decrypt on any server with that key.
func TestNamespaceStoresEncryptWithServerKey(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), namespace.Namespace{Name: "weather"}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	secretID := writeSample(t, stores, "hunter2")

	assert.FileExists(t, filepath.Join(cfg.Paths.DataDir, "auth", "encryption_key"))
	require.NoError(t, filepath.WalkDir(stores.Paths.StateDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		assert.NotEqual(t, "encryption_key", d.Name(), "key in namespace state: %s", path)
		return nil
	}))

	elsewhere, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), "weather")
	require.NoError(t, err)
	value, _, err := elsewhere.SecretStore(ctx).ReadValue(ctx, secretID)
	require.NoError(t, err)
	assert.Equal(t, "hunter2", value)

	t.Setenv("DAGU_ENCRYPTION_KEY", "another server's key")
	other, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), "weather")
	require.NoError(t, err)
	_, _, err = other.SecretStore(ctx).ReadValue(ctx, secretID)
	assert.Error(t, err)
}

// A run record that holds an absolute path under the v2 log directory or the
// v2 directory of work directories reads it under the namespace's directory
// for each migrated namespace. A new namespace had no runs on v2, so it reads
// the path as stored.
func TestNamespaceStoresMapV2RunPaths(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	server := persisfile.NewServerStores(cfg)
	v2Log := filepath.Join(cfg.Paths.LogDir, sampleDAG, "run.log")
	v2WorkDir := filepath.Join(cfg.Paths.DAGRunWorkDir, sampleDAG, "run", "root")

	for _, tc := range []struct {
		namespace namespace.Namespace
		mapped    bool
	}{
		{namespace: namespace.Namespace{Name: "billing", MigratedFrom: "billing"}, mapped: true},
		{namespace: namespace.Namespace{Name: "weather"}, mapped: false},
	} {
		t.Run(tc.namespace.Name, func(t *testing.T) {
			stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, tc.namespace, persisfile.NamespaceStoreOptions{})
			require.NoError(t, err)
			writeRun(t, stores.DAGRunRepository, ir.DAGRunStatus{Log: v2Log, WorkingDir: v2WorkDir})

			wantLog, wantWorkDir := v2Log, v2WorkDir
			if tc.mapped {
				wantLog = filepath.Join(stores.Paths.LogDir, sampleDAG, "run.log")
				wantWorkDir = filepath.Join(stores.Paths.DAGRunWorkDir, sampleDAG, "run", "root")
			}
			run := readRun(t, stores.DAGRunRepository)
			assert.Equal(t, wantLog, run.Log)
			assert.Equal(t, wantWorkDir, run.WorkingDir)
		})
	}
}

// A run of the default namespace writes its log in the namespace's log
// directory, and its record reads that file back.
func TestNamespaceStoresOnDefaultRunLog(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)

	logFile, err := logpath.Generate(ctx, stores.Paths.LogDir, "", sampleDAG, "run-1")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(logFile), 0o750))
	require.NoError(t, os.WriteFile(logFile, []byte("hello"), 0o600))
	writeRun(t, stores.DAGRunRepository, ir.DAGRunStatus{Log: logFile})

	assert.FileExists(t, readRun(t, stores.DAGRunRepository).Log)
}

// A DAG edit in the default namespace bumps the change marker that the
// scheduler polls.
func TestNamespaceStoresOnDAGChangeMarker(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	marker := defaultDAGChangeMarkerPath(t, cfg)
	require.NotEmpty(t, marker)
	require.NoFileExists(t, marker)

	require.NoError(t, stores.DAGRepository.Create(ctx, "beta", []byte("steps:\n  - name: s\n    command: echo hi\n")))
	assert.FileExists(t, marker)
}

// Each namespace, the default one included, keeps its run events, the state
// of its notification and incident monitors, and its DAG change marker in
// its own state directory, whatever paths.event_store_dir says.
func TestNamespaceSettingsOnKeepNamespaceState(t *testing.T) {
	cfg := namespaceStoresConfig(t)
	cfg.Paths.EventStoreDir = filepath.Join(t.TempDir(), "events")
	server := persisfile.NewServerStores(cfg)
	for _, name := range []string{namespace.DefaultName, "weather"} {
		settings, err := persisfile.NewNamespaceSettings(cfg, server, name)
		require.NoError(t, err)
		state := filepath.Join(cfg.Paths.DataDir, "namespaces", name, "state")
		assert.Equal(t, filepath.Join(state, "events"), settings.Paths.EventStoreDir)
		for _, file := range []string{settings.NotificationStateFile(), settings.IncidentStateFile(), settings.DAGChangeMarkerPath()} {
			assert.True(t, strings.HasPrefix(file, state+string(filepath.Separator)), file)
		}
	}
}

// The default namespace and another namespace each hold a webhook for a DAG of
// the same name, each in its own settings.
func TestNamespaceSettingsOnKeepWebhooksApart(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	server := persisfile.NewServerStores(cfg)

	ids := map[string]string{}
	stores := map[string]*store.WebhookStore{}
	for _, name := range []string{namespace.DefaultName, "weather"} {
		settings, err := persisfile.NewNamespaceSettings(cfg, server, name)
		require.NoError(t, err)
		webhooks, err := settings.WebhookStore(nil)
		require.NoError(t, err)
		webhook, err := auth.NewWebhook(sampleDAG, "hash-"+name, "dagu_wh_", "test")
		require.NoError(t, err)
		require.NoError(t, webhooks.Create(ctx, webhook))
		ids[name], stores[name] = webhook.ID, webhooks
	}

	for name, webhooks := range stores {
		got, err := webhooks.GetByDAGName(ctx, sampleDAG)
		require.NoError(t, err)
		assert.Equal(t, ids[name], got.ID, name)
		assert.FileExists(t, filepath.Join(cfg.Paths.DataDir, "namespaces", name, "settings", "webhooks", ids[name]+".json"))
	}
}

// namespaceStoresConfig sets apart every path that places a namespace store, as
// an operator may, so a store that ignores the namespace's paths shows.
func namespaceStoresConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("DAGU_ENCRYPTION_KEY", "")
	root := t.TempDir()
	data := filepath.Join(root, "data")
	cfg := &config.Config{}
	cfg.Core.SkipExamples = true
	cfg.Paths = config.PathsConfig{
		DAGsDir:            filepath.Join(root, "dags"),
		NamespacesDir:      filepath.Join(root, "namespaces"),
		DataDir:            data,
		LogDir:             filepath.Join(root, "logs"),
		ArtifactDir:        filepath.Join(data, "artifacts"),
		DAGRunsDir:         filepath.Join(root, "dag-runs"),
		DAGRunWorkDir:      filepath.Join(data, "dag-run-work"),
		DAGStateDir:        filepath.Join(root, "dag-state"),
		QueueDir:           filepath.Join(root, "queue"),
		ProcDir:            filepath.Join(root, "proc"),
		SuspendFlagsDir:    filepath.Join(data, "suspend"),
		ViewsDir:           filepath.Join(data, "views"),
		WebhooksDir:        filepath.Join(root, "webhooks"),
		ServiceRegistryDir: filepath.Join(data, "service-registry"),
	}
	return cfg
}

// writeSample writes a run, a DAG state entry, a queue item, and a secret
// that carry value, and returns the secret's ID.
func writeSample(t *testing.T, stores *persisfile.NamespaceStores, value string) string {
	t.Helper()
	ctx := context.Background()
	writeRun(t, stores.DAGRunRepository, ir.DAGRunStatus{Params: value})
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	_, err = stores.StateStore.Put(ctx, sampleState, raw, dagrun.StatePutOptions{})
	require.NoError(t, err)
	require.NoError(t, stores.QueueStore.Enqueue(ctx, sampleDAG, queue.QueuePriorityLow, ir.NewDAGRunRef(sampleDAG, value)))
	return writeSecret(t, stores, value)
}

// writeSecret writes a secret whose value is value, and returns its ID.
func writeSecret(t *testing.T, stores *persisfile.NamespaceStores, value string) string {
	t.Helper()
	ctx := context.Background()
	secrets := stores.SecretStore(ctx)
	require.NotNil(t, secrets)
	sec, err := secret.New(secret.CreateInput{Ref: "db", ProviderType: secret.ProviderDaguManaged, CreatedBy: "test"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, secrets.Create(ctx, sec, &secret.WriteValueInput{Value: value, CreatedBy: "test"}))
	return sec.ID
}

// sampleReaders reads back what writeSample wrote.
type sampleReaders struct {
	runs    *persis.DAGRunRepository
	state   dagrun.StateStore
	queue   queue.QueueStore
	secrets secret.Store
}

func readersOf(ctx context.Context, stores *persisfile.NamespaceStores) sampleReaders {
	return sampleReaders{
		runs:    stores.DAGRunRepository,
		state:   stores.StateStore,
		queue:   stores.QueueStore,
		secrets: stores.SecretStore(ctx),
	}
}

func assertSample(t *testing.T, r sampleReaders, secretID, value string) {
	t.Helper()
	ctx := context.Background()
	assert.Equal(t, value, readRun(t, r.runs).Params)

	entry, err := r.state.Get(ctx, sampleState)
	require.NoError(t, err)
	assert.JSONEq(t, `"`+value+`"`, string(entry.Value))

	items, err := r.queue.List(ctx, sampleDAG)
	require.NoError(t, err)
	require.Len(t, items, 1)
	ref, err := items[0].Data()
	require.NoError(t, err)
	assert.Equal(t, value, ref.ID)

	require.NotNil(t, r.secrets)
	got, _, err := r.secrets.ReadValue(ctx, secretID)
	require.NoError(t, err)
	assert.Equal(t, value, got)
}

func writeRun(t *testing.T, runs *persis.DAGRunRepository, status ir.DAGRunStatus) {
	t.Helper()
	ctx := context.Background()
	status.Name, status.DAGRunID, status.Status = sampleDAG, "run-1", ir.Succeeded
	attempt, err := runs.CreateAttempt(ctx, &ir.DAG{Name: sampleDAG}, time.Now(), status.DAGRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
}

func readRun(t *testing.T, runs *persis.DAGRunRepository) *ir.DAGRunStatus {
	t.Helper()
	ctx := context.Background()
	attempt, err := runs.FindAttempt(ctx, ir.NewDAGRunRef(sampleDAG, "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	return status
}

// Without the server's key, git sync settings without credentials still
// read and save, and credentials are refused, so a server that cannot
// resolve its key still starts and keeps a git sync that needs none.
func TestNamespaceSettingsGitSyncWithoutKey(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the process cannot write")
	}
	t.Setenv("DAGU_ENCRYPTION_KEY", "")
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}}
	// An empty key file in a directory the server cannot write leaves it
	// no key to read and none to make.
	keyDir := filepath.Dir(crypto.KeyFile(cfg.Paths.DataDir))
	require.NoError(t, os.MkdirAll(keyDir, 0o700))
	require.NoError(t, os.WriteFile(crypto.KeyFile(cfg.Paths.DataDir), nil, 0o600))
	require.NoError(t, os.Chmod(keyDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(keyDir, 0o700) })

	settings, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	gitSync, err := settings.GitSyncStore()
	require.NoError(t, err)
	plain := &gitsync.Config{Enabled: true, Repository: "https://example.com/acme/dags.git", Branch: "main"}
	require.NoError(t, gitSync.Save(t.Context(), plain))
	got, err := gitSync.Get(t.Context())
	require.NoError(t, err)
	assert.True(t, got.Enabled)

	withToken := *plain
	withToken.Auth = gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "secret"}
	require.Error(t, gitSync.Save(t.Context(), &withToken))
}
