package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestScheduledLaunchStaysLocalWithRemoteContextSelected(t *testing.T) {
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
