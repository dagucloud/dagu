// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewContext_StaticCommandIgnoresBrokenContextStore(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configPath := writeTestConfig(t, home, filepath.Join(home, "blocked-contexts"))
	require.NoError(t, os.WriteFile(filepath.Join(home, "blocked-contexts"), []byte("x"), 0o600))

	command := &cobra.Command{Use: "schema"}
	initFlags(command)
	command.Flags().String("context", "", "")
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))
	require.NoError(t, command.Flags().Set("config", configPath))

	ctx, err := NewContext(command, nil)
	require.NoError(t, err)
	assert.Nil(t, ctx.ContextStore)
	assert.Equal(t, localContextName, ctx.ContextName)
}

func TestNewContext_CommandWithoutContextFlagDefaultsToLocal(t *testing.T) {
	t.Parallel()

	home := t.TempDir()

	command := &cobra.Command{Use: "status"}
	initFlags(command)
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))

	ctx, err := NewContext(command, nil)
	require.NoError(t, err)
	assert.Equal(t, localContextName, ctx.ContextName)
	assert.False(t, ctx.IsRemote())
}

func TestNewContext_ContextSubcommandInitializesContextStore(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	parent := &cobra.Command{Use: "context"}
	command := &cobra.Command{Use: "list"}
	parent.AddCommand(command)
	initFlags(command)
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))

	ctx, err := NewContext(command, nil)
	require.NoError(t, err)
	require.NotNil(t, ctx.ContextStore)
	assert.Equal(t, localContextName, ctx.ContextName)
}

func TestNewContext_FallsBackToLocalWhenCurrentContextCannotResolve(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	contextsDir := filepath.Join(home, "contexts")
	require.NoError(t, os.MkdirAll(contextsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(contextsDir, "current"), []byte("missing"), 0o600))

	command := &cobra.Command{Use: "status"}
	initFlags(command)
	command.Flags().String("context", "", "")
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))

	ctx, err := NewContext(command, nil)
	require.NoError(t, err)
	assert.Equal(t, localContextName, ctx.ContextName)
	assert.False(t, ctx.IsRemote())
}

func TestNewContext_LocalExplicitSurvivesBrokenContextStore(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configPath := writeTestConfig(t, home, filepath.Join(home, "blocked-contexts"))
	require.NoError(t, os.WriteFile(filepath.Join(home, "blocked-contexts"), []byte("x"), 0o600))

	command := &cobra.Command{Use: "status"}
	initFlags(command)
	command.Flags().String("context", "", "")
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))
	require.NoError(t, command.Flags().Set("config", configPath))
	require.NoError(t, command.Flags().Set("context", "local"))

	ctx, err := NewContext(command, nil)
	require.NoError(t, err)
	assert.Equal(t, localContextName, ctx.ContextName)
	assert.False(t, ctx.IsRemote())
}

func TestNewContext_RemoteExplicitFailsWhenContextStoreUnavailable(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configPath := writeTestConfig(t, home, filepath.Join(home, "blocked-contexts"))
	require.NoError(t, os.WriteFile(filepath.Join(home, "blocked-contexts"), []byte("x"), 0o600))

	command := &cobra.Command{Use: "status"}
	initFlags(command)
	command.Flags().String("context", "", "")
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))
	require.NoError(t, command.Flags().Set("config", configPath))
	require.NoError(t, command.Flags().Set("context", "prod"))

	_, err := NewContext(command, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to initialize context store")
}

func TestNewContext_RemoteSkipsLocalEventStore(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	contextsDir := filepath.Join(home, "contexts")
	eventStoreDir := filepath.Join(home, "events")
	store, err := newCLIContextStore(filepath.Join(home, "data"), contextsDir)
	require.NoError(t, err)
	require.NoError(t, store.Create(t.Context(), &cliContext{
		Name:      "prod",
		ServerURL: "https://example.com",
		APIKey:    "dagu_test_123",
	}))

	configPath := filepath.Join(home, "config.yaml")
	configData := "paths:\n  contexts_dir: " + contextsDir + "\n  event_store_dir: " + eventStoreDir + "\nevent_store:\n  enabled: true\n"
	require.NoError(t, os.WriteFile(configPath, []byte(configData), 0o600))

	command := &cobra.Command{Use: "status"}
	initFlags(command)
	command.Flags().String("context", "", "")
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))
	require.NoError(t, command.Flags().Set("config", configPath))
	require.NoError(t, command.Flags().Set("context", "prod"))

	ctx, err := NewContext(command, nil)
	require.NoError(t, err)
	require.True(t, ctx.IsRemote())
	require.NoDirExists(t, eventStoreDir)
}

func TestNewContext_NamespacesDirFlag(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	namespacesDir := filepath.Join(home, "team-namespaces")
	command := &cobra.Command{Use: "status"}
	initFlags(command, namespacesDirFlag)
	command.SetContext(context.Background())
	require.NoError(t, command.Flags().Set("dagu-home", home))
	require.NoError(t, command.Flags().Set("namespaces-dir", namespacesDir))

	ctx, err := NewContext(command, []commandLineFlag{namespacesDirFlag})
	require.NoError(t, err)
	assert.Equal(t, namespacesDir, ctx.Config.Paths.NamespacesDir)
}

// With paths.data_dir set to the Dagu home, the default namespaces_dir is
// <data_dir>/namespaces, which holds namespace state.
func TestNewContext_OverlappingPaths(t *testing.T) {
	t.Parallel()

	newCommand := func(t *testing.T, switchOn bool) (*cobra.Command, string) {
		t.Helper()
		home := t.TempDir()
		// Quoted, so a temp path with a YAML control character stays whole.
		content := "paths:\n  data_dir: " + strconv.Quote(home) + "\n"
		if switchOn {
			content += "experimental_namespaces: true\n"
		}
		configPath := filepath.Join(home, "config.yaml")
		require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))

		command := &cobra.Command{Use: "status"}
		initFlags(command)
		command.SetContext(context.Background())
		require.NoError(t, command.Flags().Set("dagu-home", home))
		require.NoError(t, command.Flags().Set("config", configPath))
		return command, home
	}

	t.Run("Refused", func(t *testing.T) {
		t.Parallel()
		command, home := newCommand(t, true)

		_, err := NewContext(command, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "paths.namespaces_dir "+strconv.Quote(filepath.Join(home, "namespaces"))+" is <data_dir>/namespaces")
		assert.NoDirExists(t, filepath.Join(home, "contexts"), "refused before any store starts")
	})

	t.Run("SwitchOff", func(t *testing.T) {
		t.Parallel()
		command, _ := newCommand(t, false)

		_, err := NewContext(command, nil)
		require.NoError(t, err)
	})
}

// With namespaces on, a command that reads state migrates it before any store
// opens it. With namespaces off, nothing about migration is written.
func TestNewContext_MigratesState(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		switchOn bool
	}{
		{name: "SwitchOn", switchOn: true},
		{name: "SwitchOff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			configPath := filepath.Join(home, "config.yaml")
			content := "# empty\n"
			if tc.switchOn {
				content = "experimental_namespaces: true\n"
			}
			require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))
			command := &cobra.Command{Use: "status"}
			initFlags(command)
			command.SetContext(context.Background())
			require.NoError(t, command.Flags().Set("dagu-home", home))
			require.NoError(t, command.Flags().Set("config", configPath))

			ctx, err := NewContext(command, nil)
			require.NoError(t, err)

			migrationDir := filepath.Join(ctx.Config.Paths.DataDir, "migration")
			if !tc.switchOn {
				assert.NoDirExists(t, migrationDir)
				return
			}
			status, err := os.ReadFile(filepath.Join(migrationDir, "status.json"))
			require.NoError(t, err)
			assert.Contains(t, string(status), `"phase": "done"`)
		})
	}
}

func writeTestConfig(t *testing.T, home, contextsDir string) string {
	t.Helper()
	configPath := filepath.Join(home, "config.yaml")
	content := "paths:\n  contexts_dir: " + contextsDir + "\n"
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))
	return configPath
}

// A subcommand named like a top-level command keeps the config and context
// scope of its own family.
func TestCommandFamilyNameUsesPathBelowRoot(t *testing.T) {
	t.Parallel()

	root := &cobra.Command{Use: "dagu"}
	start := &cobra.Command{Use: "start"}
	group := &cobra.Command{Use: "backfill"}
	nested := &cobra.Command{Use: "start"}
	group.AddCommand(nested)
	root.AddCommand(start, group)

	assert.Equal(t, "start", commandFamilyName(start))
	assert.Equal(t, "backfill start", commandFamilyName(nested))
	assert.Equal(t, commandScopeContextAware, scopeForCommand(commandFamilyName(start)))
	assert.Equal(t, commandScopeLocalOnly, scopeForCommand(commandFamilyName(nested)))
	assert.Equal(t, config.ServiceAgent, serviceForCommand(commandFamilyName(start)))
	// backfill start reads the scheduler's backfill_max_slots, which only
	// the full config loads.
	assert.Equal(t, config.ServiceNone, serviceForCommand(commandFamilyName(nested)))
}
