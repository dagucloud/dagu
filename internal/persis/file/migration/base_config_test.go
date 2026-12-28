// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadWith loads a DAG with the base config at path.
func loadWith(t *testing.T, path string) (*ir.DAG, error) {
	t.Helper()
	return spec.LoadYAML(context.Background(), []byte("steps:\n  - run: echo\n"), spec.WithBaseConfig(path))
}

// Each namespace made from a workspace gets a base.yaml with the settings
// that the workspace's DAGs had on v2: those of paths.base_config, and the
// workspace's own over them. A workspace without a base config gets those of
// paths.base_config, comments included. v2's files stay as they are, and a
// later change to them does not reach the namespaces.
func TestMigrationCopiesBaseConfig(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.Paths.BaseConfig = filepath.Join(in.root, "base.yaml")
	const global = "# shared\nenv:\n  - REGION: eu\n  - TIER: global\nmax_active_steps: 3\n"
	const own = "env:\n  - TIER: billing\nhist_retention_days: 7\n"
	in.writeFile(t, "base.yaml", global)
	in.writeFile(t, "dags/workspaces/billing/base.yaml", own)

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	billing := filepath.Join(in.cfg.Paths.NamespacesDir, "billing", "base.yaml")
	dag, err := loadWith(t, billing)
	require.NoError(t, err)
	// The last value of a variable counts.
	assert.Equal(t, []string{"REGION=eu", "TIER=global", "TIER=billing"}, dag.Env)
	assert.Equal(t, 3, dag.MaxActiveSteps)
	assert.Equal(t, 7, dag.HistRetentionDays)

	con, err := os.ReadFile(filepath.Join(in.cfg.Paths.NamespacesDir, "con-2", "base.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(con), global)

	for path, want := range map[string]string{
		in.cfg.Paths.BaseConfig: global,
		filepath.Join(in.cfg.Paths.DAGsDir, "workspaces", "billing", "base.yaml"): own,
	} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, string(data))
	}
	merged, err := os.ReadFile(billing)
	require.NoError(t, err)
	assert.Contains(t, string(merged), in.cfg.Paths.BaseConfig, "the file says what it was made from")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(billing)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

// A namespace that has a base.yaml when the migration runs keeps it, and one
// whose base configs on v2 set nothing gets none. The report lists neither.
func TestMigrationKeepsBaseConfig(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.Paths.BaseConfig = filepath.Join(in.root, "base.yaml")
	in.writeFile(t, "base.yaml", "# queue: batch\n")
	in.writeFile(t, "dags/workspaces/billing/base.yaml", "queue: v2\n")
	in.writeFile(t, "namespaces/billing/base.yaml", "queue: own\n")

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	data, err := os.ReadFile(filepath.Join(in.cfg.Paths.NamespacesDir, "billing", "base.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "queue: own\n", string(data))
	assert.NoFileExists(t, filepath.Join(in.cfg.Paths.NamespacesDir, "con-2", "base.yaml"))
	report, _, err := ReadReport(in.cfg)
	require.NoError(t, err)
	for _, p := range report.Namespaces {
		assert.False(t, p.BaseConfigCopied, p.Name)
	}
}

// A workspace's base config that is not valid stops only its own namespace:
// its DAGs do not load, as on v2, and the others get their base config. The
// copy names the file whose settings it lacks.
func TestMigrationCopiesInvalidBaseConfig(t *testing.T) {
	t.Parallel()
	for name, invalid := range map[string]string{"YAML": "queue: [\n", "Env": "env:\n  - DEBUG\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := newWorkspaceInstall(t)
			in.cfg.Paths.BaseConfig = filepath.Join(in.root, "base.yaml")
			in.writeFile(t, "base.yaml", "queue: batch\nenv:\n  - REGION: eu\n")
			in.writeFile(t, "dags/workspaces/billing/base.yaml", invalid)

			require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

			billing := filepath.Join(in.cfg.Paths.NamespacesDir, "billing", "base.yaml")
			_, err := loadWith(t, billing)
			require.Error(t, err)
			copied, err := os.ReadFile(billing)
			require.NoError(t, err)
			assert.Contains(t, string(copied), "lacks the settings of:\n#   "+in.cfg.Paths.BaseConfig)
			dag, err := loadWith(t, filepath.Join(in.cfg.Paths.NamespacesDir, "con-2", "base.yaml"))
			require.NoError(t, err)
			assert.Equal(t, "batch", dag.Queue)
		})
	}
}

// Where the base.yaml cannot be written, the migration stops instead of
// letting the DAGs run without their settings, and goes on once it can.
func TestMigrationStopsWithoutBaseConfig(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the permissions of a directory stop no write")
	}
	in := newWorkspaceInstall(t)
	in.cfg.Paths.BaseConfig = filepath.Join(in.root, "base.yaml")
	in.writeFile(t, "base.yaml", "queue: batch\n")
	require.NoError(t, os.Mkdir(in.cfg.Paths.NamespacesDir, 0o500))

	err := newStateMigrator(t, in.cfg).Run(context.Background())
	require.ErrorContains(t, err, "make the directory writable")
	require.ErrorContains(t, err, in.cfg.Paths.BaseConfig)

	require.NoError(t, os.Chmod(in.cfg.Paths.NamespacesDir, 0o750))
	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))
	assert.FileExists(t, filepath.Join(in.cfg.Paths.NamespacesDir, "billing", "base.yaml"))
}

// An install that v2.32 already migrated to namespaces gets the files too. A
// workspace called default, whose name v2 gave no base config of its own,
// gets paths.base_config alone, and a namespace whose DAGs are gone stays
// gone. The report that v2.32 recorded lists the file, and no longer says that
// the namespace reads v2's files.
func TestUpgradeOfNamespacesCopiesBaseConfig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfg := v2Install(root)
	cfg.Paths.BaseConfig = filepath.Join(root, "base.yaml")
	require.NoError(t, os.WriteFile(cfg.Paths.BaseConfig, []byte("queue: batch\n"), 0o600))
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	for name, ws := range map[string]string{"default-2": "default", "gone": "gone"} {
		_, err := registry.RegisterMigrated(ctx, namespace.CreateInput{Name: name, MigratedFrom: ws})
		require.NoError(t, err)
	}
	require.NoError(t, os.MkdirAll(filepath.Join(cfg.Paths.NamespacesDir, "default-2"), 0o750))
	m := newStateMigrator(t, cfg)
	require.NoError(t, m.journal.writeStatus(statusFile{Progress: Progress{Phase: phaseDone}, Version: 7}))
	require.NoError(t, m.journal.writeJSON(reportFileName, map[string]any{
		"namespaces": []any{map[string]any{"name": "default-2", "displayName": "default", "baseConfigV2Order": true}},
		"attention": []any{
			map[string]any{"kind": attentionInPlace, "action": "A namespace reads its base config in v2's order."},
			map[string]any{"kind": attentionCopiedSetting, "action": "Remove each copy."},
		},
	}))

	require.NoError(t, m.Run(ctx))

	dag, err := loadWith(t, filepath.Join(cfg.Paths.NamespacesDir, "default-2", "base.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "batch", dag.Queue)
	assert.NoDirExists(t, filepath.Join(cfg.Paths.NamespacesDir, "gone"))

	report, found, err := ReadReport(cfg)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, report.Namespaces[0].BaseConfigCopied)
	assert.Equal(t, []string{cfg.Paths.BaseConfig}, report.Namespaces[0].BaseConfig)
	var kinds []string
	for _, group := range report.Attention {
		kinds = append(kinds, group.Kind)
		assert.NotContains(t, group.Action, "v2's order")
	}
	assert.Equal(t, []string{attentionInPlace, attentionCopiedBaseConfig, attentionCopiedSetting}, kinds)
}
