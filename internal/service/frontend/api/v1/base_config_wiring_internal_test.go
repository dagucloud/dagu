// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	generated "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
)

func TestRestoreSnapshotSMTP(t *testing.T) {
	t.Parallel()

	basePath := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(basePath, []byte("smtp:\n  host: current.example\n"), 0600))
	a := &API{config: &config.Config{Paths: config.PathsConfig{BaseConfig: basePath}}}
	dag := &ir.DAG{
		Name: "snapshot", YamlData: []byte("steps:\n  - run: echo original\n"),
		BaseConfigData: []byte("smtp:\n  host: old.example\nenv:\n  ORIGINAL: original\n"),
	}
	restored, _, err := a.restoreDAGRunSnapshot(context.Background(), dag, &ir.DAGRunStatus{})
	require.NoError(t, err)
	require.NotNil(t, restored.SMTP)
	assert.Equal(t, "current.example", restored.SMTP.Host)
	assert.Contains(t, restored.Env, "ORIGINAL=original")
	assert.Equal(t, dag.YamlData, restored.YamlData)
}

// A retry in a namespace made from a v2 workspace, which has no base.yaml of
// its own, keeps the mail settings of v2's base configs, the workspace's
// over paths.base_config.
func TestRestoreMigratedNamespaceSMTP(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	global := filepath.Join(dir, "base.yaml")
	require.NoError(t, os.WriteFile(global, []byte("smtp:\n  host: global.example\n  port: \"2525\"\n"), 0600))
	accounts := workspace.BaseConfigPath(filepath.Join(dir, "dags"), "accounts")
	require.NoError(t, os.MkdirAll(filepath.Dir(accounts), 0750))
	require.NoError(t, os.WriteFile(accounts, []byte("smtp:\n  host: accounts.example\n"), 0600))
	ownBase := filepath.Join(dir, "namespaces", "billing", "base.yaml")
	a := &API{config: &config.Config{Paths: config.PathsConfig{BaseConfig: ownBase}}}
	WithBaseConfigFallback(global, accounts)(a)
	dag := &ir.DAG{
		Name: "invoice", YamlData: []byte("steps:\n  - run: echo original\n"),
		BaseConfigData: []byte("smtp:\n  host: old.example\n"),
	}

	restored, _, err := a.restoreDAGRunSnapshot(context.Background(), dag, &ir.DAGRunStatus{})
	require.NoError(t, err)
	require.NotNil(t, restored.SMTP)
	assert.Equal(t, "accounts.example", restored.SMTP.Host)
	assert.Equal(t, "2525", restored.SMTP.Port)
}

func TestRestoreLegacyChildSMTP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := &config.Config{Paths: config.PathsConfig{DAGsDir: t.TempDir()}}
	basePath := workspace.BaseConfigPath(cfg.Paths.DAGsDir, "ops")
	require.NoError(t, os.MkdirAll(filepath.Dir(basePath), 0750))
	require.NoError(t, os.WriteFile(basePath, []byte("smtp:\n  host: workspace.example\n"), 0600))
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef("root", "root-run")
	parent := ir.NewDAGRunRef("parent", "parent-run")
	for _, status := range []ir.DAGRunStatus{
		{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed},
		{Name: parent.Name, DAGRunID: parent.ID, Root: root, Parent: root, Status: ir.Failed},
	} {
		definition := "steps:\n  - run: echo saved\n"
		if status.DAGRunID == root.ID {
			definition = "labels: [workspace=ops]\n" + definition
		}
		dag := &ir.DAG{Name: status.Name, YamlData: []byte(definition), BaseConfigData: []byte("{}")}
		attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), status.DAGRunID,
			persis.DAGRunCreateAttemptOptions{RootDAGRun: status.Root})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
	}
	a := &API{config: cfg, dagRunRepository: repository}
	child := &ir.DAG{Name: "child", YamlData: []byte("steps:\n  - run: echo child\n"), BaseConfigData: []byte("{}")}
	restored, _, err := a.restoreDAGRunSnapshot(ctx, child, &ir.DAGRunStatus{Root: root, Parent: parent})
	require.NoError(t, err)
	require.NotNil(t, restored.SMTP)
	assert.Equal(t, "workspace.example", restored.SMTP.Host)
}

type stubBaseConfigStore struct {
	spec string
}

func (s stubBaseConfigStore) GetSpec(context.Context) (string, error) {
	return s.spec, nil
}

func (stubBaseConfigStore) UpdateSpec(context.Context, []byte) error {
	return nil
}

type workspaceStoreStub struct {
	workspace.Store
	item *workspace.Workspace
}

func (s workspaceStoreStub) GetByName(context.Context, string) (*workspace.Workspace, error) {
	return s.item, nil
}

func TestRequireBaseConfigManagementRequiresWorkspaceProvider(t *testing.T) {
	t.Parallel()

	a := &API{baseConfigStore: stubBaseConfigStore{}}

	assert.ErrorIs(t, a.requireBaseConfigManagement(), ErrBaseConfigNotAvailable)

	a.baseConfigProvider = func(string) (dagsettings.BaseConfigStore, error) {
		return stubBaseConfigStore{}, nil
	}
	require.NoError(t, a.requireBaseConfigManagement())
}

func TestNewPanicsWhenBaseConfigStoreHasNoWorkspaceProvider(t *testing.T) {
	t.Parallel()

	require.PanicsWithValue(t,
		"api: workspace base config provider must be configured when base config store is configured",
		func() {
			New(
				nil,
				nil,
				nil,
				nil,
				runtime.Manager{},
				&config.Config{},
				nil,
				nil,
				nil,
				nil,
				WithBaseConfigStore(stubBaseConfigStore{}),
			)
		},
	)
}

func TestGetWorkspaceBaseConfigUsesProvider(t *testing.T) {
	t.Parallel()

	a := &API{
		config:          &config.Config{},
		baseConfigStore: stubBaseConfigStore{},
		baseConfigProvider: func(name string) (dagsettings.BaseConfigStore, error) {
			assert.Equal(t, "operations", name)
			return stubBaseConfigStore{spec: "max_active_runs: 2\n"}, nil
		},
		workspaceStore: workspaceStoreStub{
			item: &workspace.Workspace{Name: "operations"},
		},
	}

	response, err := a.GetWorkspaceBaseConfig(context.Background(), generated.GetWorkspaceBaseConfigRequestObject{
		WorkspaceName: "operations",
	})
	require.NoError(t, err)
	assert.Equal(t, "max_active_runs: 2\n", response.(generated.GetWorkspaceBaseConfig200JSONResponse).Spec)
}

// Saving a workspace's base config follows permissions.write_dags, as saving
// the server's base config does.
func TestUpdateWorkspaceBaseConfigNeedsWriteDAGs(t *testing.T) {
	t.Parallel()

	for _, allowed := range []bool{false, true} {
		store := &countingBaseConfigStore{}
		a := &API{
			config: &config.Config{
				Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionWriteDAGs: allowed}},
			},
			baseConfigStore: stubBaseConfigStore{},
			baseConfigProvider: func(string) (dagsettings.BaseConfigStore, error) {
				return store, nil
			},
			workspaceStore: workspaceStoreStub{
				item: &workspace.Workspace{Name: "operations"},
			},
		}

		_, err := a.UpdateWorkspaceBaseConfig(context.Background(), generated.UpdateWorkspaceBaseConfigRequestObject{
			WorkspaceName: "operations",
			Body:          &generated.UpdateWorkspaceBaseConfigJSONRequestBody{Spec: "env: []\n"},
		})
		if allowed {
			require.NoError(t, err)
			assert.Equal(t, 1, store.updates)
			continue
		}
		require.ErrorIs(t, err, errPermissionDenied)
		assert.Zero(t, store.updates)
	}
}

// The llm block of a base config can list skills, which the validation reads
// from the skills directory of the DAGs directory.
func TestBaseConfigValidationFindsTheSkills(t *testing.T) {
	t.Parallel()

	dagsDir := t.TempDir()
	folder := filepath.Join(dagsDir, "skills", "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: tone\ndescription: Voice\n---\nBe kind.\n"), 0o600))
	validate := func(spec string) []string {
		a := &API{
			config:          &config.Config{Paths: config.PathsConfig{DAGsDir: dagsDir}},
			baseConfigStore: stubBaseConfigStore{},
			baseConfigProvider: func(string) (dagsettings.BaseConfigStore, error) {
				return stubBaseConfigStore{spec: spec}, nil
			},
			workspaceStore: workspaceStoreStub{item: &workspace.Workspace{Name: "operations"}},
		}
		response, err := a.GetWorkspaceBaseConfig(context.Background(), generated.GetWorkspaceBaseConfigRequestObject{
			WorkspaceName: "operations",
		})
		require.NoError(t, err)
		return response.(generated.GetWorkspaceBaseConfig200JSONResponse).Errors
	}

	assert.Empty(t, validate("llm:\n  provider: local\n  model: m\n  skills: [tone]\n"))
	errs := validate("llm:\n  provider: local\n  model: m\n  skills: [nothing]\n")
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `skill "nothing" does not exist`)
}

type countingBaseConfigStore struct {
	stubBaseConfigStore
	updates int
}

func (s *countingBaseConfigStore) UpdateSpec(context.Context, []byte) error {
	s.updates++
	return nil
}

// A base config schedule that names a calendar the server cannot resolve is
// refused on update and reported on read, so it never reaches the DAGs that
// inherit the schedule.
func TestBaseConfigValidationChecksCalendars(t *testing.T) {
	t.Parallel()

	calendars := filepath.Join(t.TempDir(), "calendars")
	require.NoError(t, os.MkdirAll(calendars, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(calendars, "office.yaml"), []byte("holidays: []\n"), 0o600))
	newAPI := func(spec string) (*API, *countingBaseConfigStore) {
		store := &countingBaseConfigStore{stubBaseConfigStore: stubBaseConfigStore{spec: spec}}
		return &API{
			config: &config.Config{
				Paths:  config.PathsConfig{CalendarsDir: calendars},
				Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionWriteDAGs: true}},
			},
			baseConfigStore: store,
			baseConfigProvider: func(string) (dagsettings.BaseConfigStore, error) {
				return store, nil
			},
		}, store
	}
	update := func(spec string) (*countingBaseConfigStore, error) {
		a, store := newAPI("")
		_, err := a.UpdateBaseConfig(context.Background(), generated.UpdateBaseConfigRequestObject{
			Body: &generated.UpdateBaseConfigJSONRequestBody{Spec: spec},
		})
		return store, err
	}

	store, err := update("calendar: ofice\nschedule: '0 9 * * *'\n")
	apiErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected an API error, got %v", err)
	assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	assert.Contains(t, apiErr.Message, `unknown calendar "ofice"; available: office, weekdays`)
	assert.Zero(t, store.updates, "an invalid base config must not be saved")

	a, _ := newAPI("calendar: ofice\nschedule: '0 9 * * *'\n")
	response, err := a.GetBaseConfig(context.Background(), generated.GetBaseConfigRequestObject{})
	require.NoError(t, err)
	errs := response.(generated.GetBaseConfig200JSONResponse).Errors
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `unknown calendar "ofice"`)

	store, err = update("calendar: office\nschedule: '0 9 * * *'\n")
	require.NoError(t, err)
	assert.Equal(t, 1, store.updates)
}
