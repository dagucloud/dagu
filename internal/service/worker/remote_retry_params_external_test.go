// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	"github.com/dagucloud/dagu/v2/internal/service/worker"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
)

func TestRemoteRetryLoadDAGUsesPreviousStatusParamsList(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	workDir := filepath.Join(root, "zscores")
	require.NoError(t, os.MkdirAll(workDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env.foo"), []byte("TARGET_TABLE=foo\n"), 0o600))

	definition := fmt.Sprintf(`
name: calculate_zscores
working_dir: %q
params:
  - name: COL
    type: string
    required: true
  - name: MESSAGE
    type: string
    required: true
dotenv:
  - ".env.${COL}"
steps:
  - name: assert_variables_defined
    run: echo "${TARGET_TABLE}"
`, workDir)
	previousStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name:       "calculate_zscores",
		DAGRunID:   "run-1",
		ParamsList: []string{"COL=foo", "MESSAGE=hello world"},
	})
	require.NoError(t, err)

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_RETRY,
		Target:         "calculate_zscores",
		Definition:     definition,
		DagRunId:       "run-1",
		PreviousStatus: previousStatus,
	}
	dag, cleanup, err := worker.LoadRemoteTaskDAGForTest(context.Background(), &config.Config{}, task)
	require.NoError(t, err)
	if cleanup != nil {
		defer cleanup()
	}

	require.Contains(t, dag.Params, "COL=foo")
	require.Contains(t, dag.Params, "MESSAGE=hello world")
	resolvedEnv, err := runtimeenv.Resolve(context.Background(), dag)
	require.NoError(t, err)
	require.Equal(t, "foo", workerTestEnvValue(resolvedEnv.Env, "TARGET_TABLE"))
}

func TestRemoteRetryLoadDAGCleansTempFileWhenPreviousStatusInvalid(t *testing.T) {
	t.Parallel()

	for name, jsonData := range map[string]string{"malformed": "{", "empty": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// A longer name is cut in the file's name, which pattern then misses.
			target := "retry-params-" + name
			pattern := filepath.Join(os.TempDir(), "dagu", "worker-dags", target+"-*.yaml")
			before, err := filepath.Glob(pattern)
			require.NoError(t, err)

			task := &coordinatorv1.Task{
				Operation:      coordinatorv1.Operation_OPERATION_RETRY,
				Target:         target,
				Definition:     "steps:\n  - name: noop\n    run: echo noop\n",
				DagRunId:       "run-1",
				PreviousStatus: &coordinatorv1.DAGRunStatusProto{JsonData: jsonData},
			}

			dag, cleanup, err := worker.LoadRemoteTaskDAGForTest(context.Background(), &config.Config{}, task)
			require.Error(t, err)
			require.Nil(t, dag)
			require.Nil(t, cleanup)

			after, err := filepath.Glob(pattern)
			require.NoError(t, err)
			require.ElementsMatch(t, before, after)
		})
	}
}

func workerTestEnvValue(env []string, key string) string {
	for _, entry := range env {
		k, value, ok := strings.Cut(entry, "=")
		if ok && k == key {
			return value
		}
	}
	return ""
}
