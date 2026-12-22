// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin"
)

// placementContext is the context of a run command on a host with the
// given coordinator.enabled and default execution mode. placed marks a run
// that a Dagu process launched after placing it.
func placementContext(t *testing.T, enabled bool, mode config.ExecutionMode, placed bool) *Context {
	t.Helper()
	return &Context{
		Context: context.Background(),
		Command: &cobra.Command{Use: "start"},
		Config: &config.Config{
			Coordinator:     config.Coordinator{Enabled: enabled},
			Core:            config.Core{Peer: config.Peer{Insecure: true}},
			DefaultExecMode: mode,
		},
		launch: launchEnv{runPlaced: placed},
	}
}

// A user-invoked run goes to the coordinator exactly when the API and the
// scheduler would send it there. A run that a Dagu process launched after
// placing it runs on this host.
func TestPlaceRun(t *testing.T) {
	t.Parallel()

	selector := map[string]string{"gpu": "true"}
	tests := []struct {
		name     string
		dag      *ir.DAG
		enabled  bool
		mode     config.ExecutionMode
		placed   bool
		dispatch bool
	}{
		{name: "WorkerSelector", dag: &ir.DAG{WorkerSelector: selector}, enabled: true, dispatch: true},
		{name: "DistributedMode", dag: &ir.DAG{}, enabled: true, mode: config.ExecutionModeDistributed, dispatch: true},
		{name: "LocalMode", dag: &ir.DAG{}, enabled: true},
		{name: "SelectorLocal", dag: &ir.DAG{ForceLocal: true}, enabled: true, mode: config.ExecutionModeDistributed},
		{name: "CoordinatorDisabled", dag: &ir.DAG{WorkerSelector: selector}, mode: config.ExecutionModeDistributed},
		{name: "LaunchedPlaced", dag: &ir.DAG{WorkerSelector: selector}, enabled: true, placed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			placement, err := placeRun(placementContext(t, tt.enabled, tt.mode, tt.placed), tt.dag, nil, "")
			require.NoError(t, err)
			assert.Equal(t, tt.dispatch, placement.dispatched())
			assert.Empty(t, placement.worker)
		})
	}
}

// A build workflow cannot be dispatched, so a run the rules send to the
// coordinator is refused rather than run on this host.
func TestPlaceRunBuild(t *testing.T) {
	t.Parallel()

	ctx := placementContext(t, true, config.ExecutionModeDistributed, false)
	_, err := placeRun(ctx, &ir.DAG{Type: ir.TypeBuild}, nil, "")
	require.ErrorIs(t, err, dispatch.ErrBuildRequiresLocal)
}

// A run on this host does not build a coordinator client, so a peer
// configuration that no client accepts fails only the runs it dispatches.
func TestPlaceRunLocalWithoutClient(t *testing.T) {
	t.Parallel()

	ctx := placementContext(t, true, config.ExecutionModeLocal, false)
	ctx.Config.Core.Peer.Insecure = false

	placement, err := placeRun(ctx, &ir.DAG{}, nil, "")
	require.NoError(t, err)
	assert.False(t, placement.dispatched())

	_, err = placeRun(ctx, &ir.DAG{WorkerSelector: map[string]string{"gpu": "true"}}, nil, "")
	require.ErrorContains(t, err, "invalid coordinator client configuration")
}

// A run of a namespace other than the default one is placed by the same rules
// as a run of the default namespace.
func TestPlaceRunOtherNamespace(t *testing.T) {
	t.Parallel()

	ctx := placementContext(t, true, config.ExecutionModeLocal, false)
	ctx.Config.NamespacesEnabled = true
	ctx.namespace = namespace.Namespace{Name: "weather"}

	placement, err := placeRun(ctx, &ir.DAG{WorkerSelector: map[string]string{"gpu": "true"}}, nil, "")
	require.NoError(t, err)
	assert.True(t, placement.dispatched())

	placement, err = placeRun(ctx, &ir.DAG{}, nil, "")
	require.NoError(t, err)
	assert.False(t, placement.dispatched())
}

// The launch values leave the environment of the command they are for, so a
// step of the run that starts dagu inherits none of them.
func TestClaimLaunchEnv(t *testing.T) {
	keys := []string{runenv.EnvKeyRunPlaced, runenv.EnvKeyDAGDefinitionID, runenv.EnvKeyQueueDispatchRetry, runenv.EnvKeyResumeWatch}
	t.Setenv(runenv.EnvKeyRunPlaced, "1")
	t.Setenv(runenv.EnvKeyDAGDefinitionID, "definition-1")
	t.Setenv(runenv.EnvKeyQueueDispatchRetry, "1")
	t.Setenv(runenv.EnvKeyResumeWatch, "chat/item-1")

	assert.Equal(t, launchEnv{runPlaced: true, definitionID: "definition-1", queueDispatchRetry: true, resumeWatch: "chat/item-1"}, claimLaunchEnv())
	for _, key := range keys {
		_, inherited := os.LookupEnv(key)
		assert.False(t, inherited, "%s is removed", key)
	}
	assert.Equal(t, launchEnv{}, claimLaunchEnv(), "a command no Dagu process launched claims nothing")
}

// A run the scheduler placed on this host starts locally even when the saved
// context is remote. The remote context would reject its --schedule-time.
func TestPlacedRunUsesLocalContext(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "data")
	contexts := filepath.Join(home, "contexts")
	cfgPath := filepath.Join(home, "config.yaml")
	dagPath := filepath.Join(home, "sample.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("paths:\n  data_dir: "+data+"\n  contexts_dir: "+contexts+"\n"), 0600))
	require.NoError(t, os.WriteFile(dagPath, []byte("steps:\n  - run: echo ok\n"), 0600))

	store, err := newCLIContextStore(data, contexts)
	require.NoError(t, err)
	require.NoError(t, store.Create(t.Context(), &cliContext{
		Name: "staging", ServerURL: "http://127.0.0.1:1/api/v1", APIKey: "dagu_test",
	}))
	require.NoError(t, store.Use(t.Context(), "staging"))

	builder := launcher.NewSubCmdBuilder(&config.Config{Paths: config.PathsConfig{ConfigFileUsed: cfgPath}})
	spec := builder.Start(&ir.DAG{Location: dagPath}, launcher.StartOptions{
		DAGRunID: "scheduled-run", Quiet: true, TriggerType: "scheduler", ScheduleTime: "2026-12-13T00:00:00Z",
	})
	prefix := runenv.EnvKeyRunPlaced + "="
	marker := slices.IndexFunc(spec.Env, func(value string) bool { return strings.HasPrefix(value, prefix) })
	require.NotEqual(t, -1, marker)
	t.Setenv(runenv.EnvKeyRunPlaced, strings.TrimPrefix(spec.Env[marker], prefix))

	root := &cobra.Command{Use: "dagu", SilenceErrors: true}
	root.PersistentFlags().String("context", "", "")
	root.AddCommand(Start())
	root.SetArgs(append(spec.Args, "--dagu-home", home))
	require.NoError(t, root.ExecuteContext(t.Context()))
}
