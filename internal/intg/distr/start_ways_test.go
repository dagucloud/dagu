// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Whatever starts a run, it goes to the worker and the queue that its DAG names
// with constants and params, and its steps get the env that reads a param.
func TestEveryStartPlacesTheDAG(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}
	t.Parallel()

	const doc = `
worker_selector:
  site: ${consts.site}
  kind: ${params.kind}
  zone: ${params.zone}
queue: q-${params.zone}
consts:
  - site: main
params:
  - name: kind
    default: big
  - name: zone
    %s
env:
  - ZONE: in-${params.zone}
steps:
  - name: first
    run: echo first
  - name: show
    run: echo "$ZONE"
    output: SHOWN
`
	cli := func(t *testing.T, f *testFixture, args ...string) {
		test.RunBuiltCLI(t, f.coord.Helper, nil, append(args, f.dagWrapper.Location)...)
	}
	latest := func(t *testing.T, f *testFixture) ir.DAGRunStatus {
		status, err := f.latestStatus()
		require.NoError(t, err)
		return status
	}
	schedule := func(f *testFixture) ir.DAGRunStatus {
		f.waitForQueued()
		f.startScheduler(30 * time.Second)
		return f.waitForStatus(ir.Succeeded, executionStatusTimeout())
	}
	for _, zone := range []struct{ name, field string }{
		{name: "param", field: "default: east"},
		{name: "eval_param", field: "eval: '$(echo east)'"},
	} {
		for _, way := range []struct {
			name  string
			start func(t *testing.T, f *testFixture) ir.DAGRunStatus
		}{
			{name: "start", start: func(t *testing.T, f *testFixture) ir.DAGRunStatus {
				cli(t, f, "start")
				return latest(t, f)
			}},
			{name: "only", start: func(t *testing.T, f *testFixture) ir.DAGRunStatus {
				cli(t, f, "start", "--only", "show")
				return latest(t, f)
			}},
			{name: "reuse_from", start: func(t *testing.T, f *testFixture) ir.DAGRunStatus {
				cli(t, f, "start", "--run-id", "source")
				cli(t, f, "start", "--reuse-from", "source")
				return latest(t, f)
			}},
			{name: "enqueue", start: func(t *testing.T, f *testFixture) ir.DAGRunStatus {
				cli(t, f, "enqueue")
				return schedule(f)
			}},
			{name: "catchup", start: func(t *testing.T, f *testFixture) ir.DAGRunStatus {
				_, err := f.enqueueCatchup(time.Now())
				require.NoError(t, err)
				return schedule(f)
			}},
		} {
			t.Run(way.name+"/"+zone.name, func(t *testing.T) {
				t.Parallel()
				f := newTestFixture(t, fmt.Sprintf(doc, zone.field), withCoordinatorEnabled(),
					withLabels(map[string]string{"site": "main", "kind": "big", "zone": "east"}))
				defer f.cleanup()

				status := way.start(t, f)
				require.Equal(t, ir.Succeeded, status.Status, status.Error)
				assert.Equal(t, "worker-1", status.WorkerID)
				assert.Equal(t, "q-east", status.ProcGroup)
				assert.Equal(t, []string{"kind=big", "zone=east"}, status.ParamsList)
				assert.Equal(t, "in-east", test.StatusOutputValue(t, &status, "SHOWN"))
			})
		}
	}
}

// The files of a step go to the worker from the working directory that a param
// with an eval names, and the run keeps the value that found them.
func TestComputedWorkingDirSendsItsFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}
	t.Parallel()
	root, evals := t.TempDir(), filepath.Join(t.TempDir(), "evals")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "east"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "east", "note.txt"), []byte("note"), 0o600))

	f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
working_dir: %s/${params.zone}
params:
  - name: zone
    eval: '$(echo eval >> "%s"; echo east)'
steps:
  - name: show
    run: cat note.txt
    dependencies: [note.txt]
    output: SHOWN
`, root, evals), withCoordinatorEnabled())
	defer f.cleanup()
	require.NoError(t, os.RemoveAll(evals)) // The fixture loaded the DAG.

	test.RunBuiltCLI(t, f.coord.Helper, nil, "start", f.dagWrapper.Location)
	status := f.requireRanOn(ir.Succeeded, "worker-1")
	assert.Equal(t, []string{"zone=east"}, status.ParamsList)
	assert.Equal(t, "note", test.StatusOutputValue(t, &status, "SHOWN"))
	ran, err := os.ReadFile(evals)
	require.NoError(t, err)
	assert.Equal(t, "eval\n", string(ran))
}

// The coordinator and the worker find a params schema that lies next to the DAG
// file, and place and run the DAG with its defaults. A run that sends files to
// the worker sends the schema only when a step declares it.
func TestStartReadsTheParamsSchemaNextToTheDAG(t *testing.T) {
	parallelUnlessWindows(t)

	for name, tc := range map[string]struct {
		dependencies string
		wantErr      string
	}{
		"NoFiles":    {},
		"Files":      {dependencies: "dependencies: [note.txt, deploy-params.json]"},
		"Undeclared": {dependencies: "dependencies: note.txt", wantErr: `list "deploy-params.json" of the working directory in the dependencies of a step`},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("note"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "deploy-params.json"), []byte(`{
  "type": "object",
  "properties": {"env": {"type": "string"}, "count": {"type": "integer", "default": 3}}
}`), 0o600))
			f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
queue: q-${params.count}
params:
  schema: ./deploy-params.json
  values:
    env: staging
steps:
  - run: echo "${params.env} ${params.count}"
    output: SHOWN
    %s
`, tc.dependencies), withDAGsDir(dir), withCoordinatorEnabled())
			defer f.cleanup()

			if tc.wantErr != "" {
				start := launcher.NewSubCmdBuilder(f.coord.Config).Start(f.dagWrapper.DAG, launcher.StartOptions{Quiet: true})
				require.Error(t, f.runCommand(asUser(start)))
				status := f.requireRanOn(ir.Failed, "worker-1")
				assert.Contains(t, status.Error, `params.schema "./deploy-params.json"`)
				assert.Contains(t, status.Error, tc.wantErr)
				return
			}
			test.RunBuiltCLI(t, f.coord.Helper, nil, "start", f.dagWrapper.Location, "--", "env=prod")
			status := f.requireRanOn(ir.Succeeded, "worker-1")
			assert.ElementsMatch(t, []string{"count=3", "env=prod"}, status.ParamsList)
			assert.Equal(t, "q-3", status.ProcGroup)
			assert.Equal(t, "prod 3", test.StatusOutputValue(t, &status, "SHOWN"))
		})
	}
}
