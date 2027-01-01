// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/persis"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/launcher"
	"github.com/dagucloud/dagu/v3/internal/test"
)

func TestNewSubCmdBuilder(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/path/to/dagu",
			ConfigFileUsed: "/path/to/config.yaml",
		},
		Core: config.Core{
			BaseEnv: config.NewBaseEnv([]string{"TEST_ENV=value"}),
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	require.NotNil(t, builder)
}

func TestSubCmdBuilderStartInheritsParentEnv(t *testing.T) {
	t.Setenv("SUBCMD_PARENT_ENV", "from-parent")

	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/path/to/dagu",
			ConfigFileUsed: "/path/to/config.yaml",
		},
		Core: config.Core{
			BaseEnv: config.NewBaseEnv([]string{"PATH=/usr/bin"}),
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{Location: "/tmp/test.yaml", RuntimeResolved: true}
	spec := builder.Start(dag, launcher.StartOptions{})

	assert.Contains(t, spec.Env, "SUBCMD_PARENT_ENV=from-parent")
	assert.True(t, spec.RuntimeResolved)
}

// A --dagu-home flag sets DAGU_HOME in the base environment only. The
// commands that inherit the parent environment must still run in that home.
func TestSubCmdBuilderParentEnvKeepsConfiguredHome(t *testing.T) {
	t.Setenv("DAGU_HOME", "/home/from-parent")

	builder := launcher.NewSubCmdBuilder(&config.Config{
		Paths: config.PathsConfig{Executable: "/path/to/dagu"},
		Core: config.Core{
			// The last entry wins, as in an environment.
			BaseEnv: config.NewBaseEnv([]string{"PATH=/usr/bin", "DAGU_HOME=/home/from-parent", "DAGU_HOME=/home/from-flag"}),
		},
	})
	dag := &ir.DAG{Name: "test-dag", Location: "/tmp/test.yaml"}

	specs := map[string]launcher.CmdSpec{
		"start":   builder.Start(dag, launcher.StartOptions{}),
		"restart": builder.Restart(dag, launcher.RestartOptions{}),
		"retry":   builder.Retry(dag, launcher.RetryOptions{DAGRunID: "run-1"}),
	}
	for name, spec := range specs {
		// Compare only the DAGU_HOME entries: a failure must not print the
		// whole environment of the test process.
		var homes []string
		for _, entry := range spec.Env {
			if strings.HasPrefix(entry, "DAGU_HOME=") {
				homes = append(homes, entry)
			}
		}
		assert.Equal(t, []string{"DAGU_HOME=/home/from-flag"}, homes, name)
	}
}

func TestSubCmdBuilderFilteredCommandsUseBaseEnv(t *testing.T) {
	t.Setenv("SUBCMD_PARENT_ENV", "from-parent")

	baseEnv := []string{"PATH=/usr/bin", "HOME=/tmp/test-home"}
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/path/to/dagu",
			ConfigFileUsed: "/path/to/config.yaml",
		},
		Core: config.Core{
			BaseEnv: config.NewBaseEnv(baseEnv),
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{
		Name:     "test-dag",
		Location: "/tmp/test.yaml",
	}

	enqueueSpec := builder.Enqueue(dag, launcher.EnqueueOptions{})
	assert.Equal(t, baseEnv, enqueueSpec.Env)
	assert.NotContains(t, enqueueSpec.Env, "SUBCMD_PARENT_ENV=from-parent")

	dequeueSpec := builder.Dequeue(dag, ir.NewDAGRunRef("test-dag", "run-1"))
	assert.Equal(t, baseEnv, dequeueSpec.Env)
	assert.NotContains(t, dequeueSpec.Env, "SUBCMD_PARENT_ENV=from-parent")
}

func TestSubCmdBuilderPropagatesDefinitionID(t *testing.T) {
	t.Setenv(runenv.EnvKeyDAGDefinitionID, "inherited")

	builder := launcher.NewSubCmdBuilder(&config.Config{
		Paths: config.PathsConfig{Executable: "/path/to/dagu"},
	})
	dag := &ir.DAG{Location: "/tmp/test.yaml"}
	want := runenv.EnvKeyDAGDefinitionID + "=definition-1"

	start := builder.Start(dag, launcher.StartOptions{DefinitionID: "definition-1"})
	enqueue := builder.Enqueue(dag, launcher.EnqueueOptions{DefinitionID: "definition-1"})
	restart := builder.Restart(dag, launcher.RestartOptions{DefinitionID: "definition-1"})
	for _, spec := range []launcher.CmdSpec{start, enqueue, restart} {
		assert.Contains(t, spec.Env, want)
		assert.NotContains(t, spec.Env, runenv.EnvKeyDAGDefinitionID+"=inherited")
	}
}

// The command of a DAG that is loaded from where the links of its file lead
// gets the path that names it. A DAG without one adds nothing.
func TestSubCmdBuilderEntryFile(t *testing.T) {
	t.Parallel()

	builder := launcher.NewSubCmdBuilder(&config.Config{Paths: config.PathsConfig{Executable: "/path/to/dagu"}})
	commands := func(dag *ir.DAG) [][]string {
		return [][]string{
			builder.Start(dag, launcher.StartOptions{}).Args,
			builder.Enqueue(dag, launcher.EnqueueOptions{}).Args,
		}
	}
	for _, args := range commands(&ir.DAG{Location: "/dags/..data-v1/etl.yaml", IdentityFile: "/dags/etl.yaml"}) {
		assert.Contains(t, args, "--entry-file=/dags/etl.yaml")
		assert.Equal(t, "/dags/..data-v1/etl.yaml", args[len(args)-1])
	}
	for _, args := range commands(&ir.DAG{Location: "/dags/etl.yaml"}) {
		assert.NotContains(t, strings.Join(args, " "), "--entry-file")
	}
}

func TestRunRetryWithBuiltExecutable(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())

	dagFile := th.DAG(t, `name: built-exec-retry
steps:
  - name: step1
    run: echo built exec retry
`)

	runID := "built-exec-retry-run"
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	logPath := filepath.Join(th.NamespacePaths.LogDir, "built-exec-retry.log")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

	status := ir.NewStatusBuilder(dagFile.DAG).Create(
		runID,
		ir.Queued,
		0,
		time.Time{},
		ir.WithAttemptID(attempt.ID()),
		ir.WithTriggerType(ir.TriggerTypeRetry),
		ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
		ir.WithLogFilePath(logPath),
	)

	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	spec := th.SubCmdBuilder.Retry(dagFile.DAG, launcher.RetryOptions{DAGRunID: runID})
	err = launcher.Run(th.Context, spec)
	require.NoError(t, err, "env=%s", strings.Join(spec.Env, "\n"))
}

func TestRunRetryWithBuiltExecutableFromQueuedQueueStatus(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())

	dagFile := th.DAG(t, `name: built-exec-queue-retry
steps:
  - name: step1
    run: echo built exec queue retry
`)

	runID := "built-exec-queue-retry-run"
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	logPath := filepath.Join(th.NamespacePaths.LogDir, dagFile.Name, runID+".log")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

	status := ir.NewStatusBuilder(dagFile.DAG).Create(
		runID,
		ir.Queued,
		0,
		time.Time{},
		ir.WithLogFilePath(logPath),
		ir.WithAttemptID(attempt.ID()),
		ir.WithHierarchyRefs(ir.NewDAGRunRef(dagFile.Name, runID), ir.DAGRunRef{}),
	)

	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	spec := th.SubCmdBuilder.Retry(dagFile.DAG, launcher.RetryOptions{DAGRunID: runID})
	err = launcher.Run(th.Context, spec)
	require.NoError(t, err, "env=%s", strings.Join(spec.Env, "\n"))
}

func TestRunRetryWithBuiltExecutableFromQueuedQueueStatusUsingSetupCommand(t *testing.T) {
	th := test.SetupCommand(t, test.WithBuiltExecutable())

	dagFile := th.DAG(t, `name: built-exec-command-queue-retry
steps:
  - name: step1
    run: echo built exec command queue retry
`)

	runID := "built-exec-command-queue-retry-run"
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	logPath := filepath.Join(th.NamespacePaths.LogDir, dagFile.Name, runID+".log")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

	status := ir.NewStatusBuilder(dagFile.DAG).Create(
		runID,
		ir.Queued,
		0,
		time.Time{},
		ir.WithLogFilePath(logPath),
		ir.WithAttemptID(attempt.ID()),
		ir.WithHierarchyRefs(ir.NewDAGRunRef(dagFile.Name, runID), ir.DAGRunRef{}),
	)

	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	spec := th.SubCmdBuilder.Retry(dagFile.DAG, launcher.RetryOptions{DAGRunID: runID})
	err = launcher.Run(th.Context, spec)
	require.NoError(t, err, "env=%s", strings.Join(spec.Env, "\n"))
}

func TestRunRetryWithBuiltExecutableFromFreshLoadedConfig(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())

	dagFile := th.DAG(t, `name: built-exec-fresh-config-retry
steps:
  - name: step1
    run: echo built exec fresh config retry
`)

	runID := "built-exec-fresh-config-retry-run"
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	logPath := filepath.Join(th.NamespacePaths.LogDir, dagFile.Name, runID+".log")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

	status := ir.NewStatusBuilder(dagFile.DAG).Create(
		runID,
		ir.Queued,
		0,
		time.Time{},
		ir.WithLogFilePath(logPath),
		ir.WithAttemptID(attempt.ID()),
		ir.WithHierarchyRefs(ir.NewDAGRunRef(dagFile.Name, runID), ir.DAGRunRef{}),
	)

	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	loader := config.NewConfigLoader(
		viper.New(),
		config.WithConfigFile(th.Config.Paths.ConfigFileUsed),
		config.WithAppHomeDir(filepath.Dir(th.Config.Paths.DAGsDir)),
	)
	freshCfg, err := loader.Load()
	require.NoError(t, err)

	spec := launcher.NewSubCmdBuilder(freshCfg).Retry(dagFile.DAG, launcher.RetryOptions{DAGRunID: runID})
	err = launcher.Run(th.Context, spec)
	require.NoError(t, err, "env=%s", strings.Join(spec.Env, "\n"))
}

// platformTestDuration returns the windows duration on Windows and the
// non-windows duration elsewhere, giving slower platforms more headroom.
func platformTestDuration(nonWindows, windows time.Duration) time.Duration {
	if goruntime.GOOS == "windows" {
		return windows
	}
	return nonWindows
}

func TestRunEnqueueWithBuiltExecutableTakesParamsLargerThanACommandLine(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())

	dagFile := th.DAG(t, `name: built-exec-enqueue-large-params
params:
  - PAYLOAD: ""
steps:
  - name: step1
    run: echo enqueued
`)

	// Larger than one Linux argument or a whole Windows command line.
	payload := strings.Repeat("x", 200*1024)
	spec := th.SubCmdBuilder.Enqueue(dagFile.DAG, launcher.EnqueueOptions{
		Params:   fmt.Sprintf(`{"PAYLOAD":%q}`, payload),
		DAGRunID: "built-exec-enqueue-large-params-run",
	})
	require.NoError(t, launcher.Run(th.Context, spec))

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dagFile.DAG)
	require.NoError(t, err)
	require.Equal(t, "built-exec-enqueue-large-params-run", status.DAGRunID)
	require.Contains(t, status.ParamsList, "PAYLOAD="+payload)
}

func TestRunStartWithBuiltExecutablePreservesExplicitEnv(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())
	t.Setenv("SUBCMD_START_EXPLICIT_ENV", "from-host")
	statusTimeout := platformTestDuration(10*time.Second, 4*time.Minute)

	dagFile := th.DAG(t, fmt.Sprintf(`name: built-exec-start-env
env:
  - EXPORTED_SECRET: ${SUBCMD_START_EXPLICIT_ENV}
steps:
  - name: capture
    run: %q
    output: RESULT
`, test.EnvOutput("EXPORTED_SECRET", "SUBCMD_START_EXPLICIT_ENV")))

	spec := th.SubCmdBuilder.Start(dagFile.DAG, launcher.StartOptions{})
	started, err := launcher.StartProcess(th.Context, spec)
	require.NoError(t, err, "env=%s", strings.Join(spec.Env, "\n"))

	var status ir.DAGRunStatus
	require.Eventually(t, func() bool {
		latest, err := th.DAGRunMgr.GetLatestStatus(th.Context, dagFile.DAG)
		if err != nil {
			return false
		}
		status = latest
		return status.Status == ir.Succeeded
	}, statusTimeout, 100*time.Millisecond)
	requireProcessCompletion(t, started, statusTimeout)
	require.Equal(t, "from-host|", test.StatusOutputValue(t, &status, "RESULT"))
}

func TestRunStartWithBuiltExecutableResolvesEnvSecretFromParentEnv(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())
	t.Setenv("SUBCMD_START_SECRET_SOURCE", "from-host")
	statusTimeout := platformTestDuration(10*time.Second, 4*time.Minute)

	dagFile := th.DAG(t, fmt.Sprintf(`name: built-exec-start-secret
secrets:
  - name: EXPORTED_SECRET
    provider: env
    key: SUBCMD_START_SECRET_SOURCE
steps:
  - name: capture
    run: %q
    output: RESULT
`, test.EnvOutput("EXPORTED_SECRET", "SUBCMD_START_SECRET_SOURCE")))

	spec := th.SubCmdBuilder.Start(dagFile.DAG, launcher.StartOptions{})
	for _, entry := range spec.Env {
		require.False(t, strings.HasPrefix(entry, "_DAGU_PRESOLVED_SECRET_"), "unexpected presolved secret transport env: %s", entry)
	}

	started, err := launcher.StartProcess(th.Context, spec)
	require.NoError(t, err, "env=%s", strings.Join(spec.Env, "\n"))

	var status ir.DAGRunStatus
	require.Eventually(t, func() bool {
		latest, err := th.DAGRunMgr.GetLatestStatus(th.Context, dagFile.DAG)
		if err != nil {
			return false
		}
		status = latest
		return status.Status == ir.Succeeded
	}, statusTimeout, 100*time.Millisecond)
	requireProcessCompletion(t, started, statusTimeout)
	require.Equal(t, masking.DefaultMaskString+"|", test.StatusOutputValue(t, &status, "RESULT"))
}

// TestSubCmdBuilderNamespace pins the arguments of every command. Each
// command addresses a namespace with --namespace, so a child never addresses one
// by its working directory.
func TestSubCmdBuilderNamespace(t *testing.T) {
	t.Parallel()
	newBuilder := func() *launcher.SubCmdBuilder {
		return launcher.NewSubCmdBuilder(&config.Config{
			Paths: config.PathsConfig{Executable: "/usr/bin/dagu", ConfigFileUsed: "/etc/dagu/config.yaml"},
		})
	}
	dag := &ir.DAG{Name: "etl", Location: "/dags/etl.yaml"}
	tests := []struct {
		name    string
		builder *launcher.SubCmdBuilder
		flags   []string
	}{
		{name: "Default", builder: newBuilder(), flags: []string{"--namespace=default"}},
		{name: "ForNamespace", builder: newBuilder().ForNamespace("weather"), flags: []string{"--namespace=weather"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := tt.builder
			tail := append(slices.Clone(tt.flags), "--config", "/etc/dagu/config.yaml")
			assert.Equal(t, [][]string{
				append(append([]string{"start", "--run-id=run-1"}, tail...), "/dags/etl.yaml"),
				append(append([]string{"enqueue", "--run-id=run-1"}, tail...), "/dags/etl.yaml"),
				append([]string{"dequeue", "etl", "--dag-run=etl:run-1"}, tail...),
				append(append([]string{"restart"}, tail...), "/dags/etl.yaml"),
				append(append([]string{"retry", "--run-id=run-1", "-q"}, tail...), "etl"),
			}, [][]string{
				b.Start(dag, launcher.StartOptions{DAGRunID: "run-1"}).Args,
				b.Enqueue(dag, launcher.EnqueueOptions{DAGRunID: "run-1"}).Args,
				b.Dequeue(dag, ir.NewDAGRunRef("etl", "run-1")).Args,
				b.Restart(dag, launcher.RestartOptions{}).Args,
				b.Retry(dag, launcher.RetryOptions{DAGRunID: "run-1"}).Args,
			})
		})
	}
}

func TestStart(t *testing.T) {
	t.Parallel()
	baseEnv := config.NewBaseEnv([]string{"PATH=/usr/bin", "HOME=/tmp/test-home"})
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/usr/bin/dagu",
			ConfigFileUsed: "/etc/dagu/config.yaml",
		},
		Core: config.Core{
			BaseEnv: baseEnv,
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{
		Name:     "test-dag",
		Location: "/path/to/dag.yaml",
	}

	t.Run("BasicStart", func(t *testing.T) {
		t.Parallel()
		opts := launcher.StartOptions{}
		spec := builder.Start(dag, opts)

		assert.Equal(t, "/usr/bin/dagu", spec.Executable)
		assert.Contains(t, spec.Args, "start")
		assert.Contains(t, spec.Args, "--config")
		assert.Contains(t, spec.Args, "/etc/dagu/config.yaml")
		assert.Contains(t, spec.Args, "/path/to/dag.yaml")
	})

	t.Run("StartWithParams", func(t *testing.T) {
		t.Parallel()
		opts := launcher.StartOptions{
			Params: "key=value",
		}
		spec := builder.Start(dag, opts)

		assert.Contains(t, spec.Args, "--params-stdin")
		assert.NotContains(t, spec.Args, "key=value")
		assert.Equal(t, "key=value", spec.Params)
	})

	t.Run("StartWithQuiet", func(t *testing.T) {
		t.Parallel()
		opts := launcher.StartOptions{
			Quiet: true,
		}
		spec := builder.Start(dag, opts)

		assert.Contains(t, spec.Args, "-q")
	})

	t.Run("StartWithDAGRunID", func(t *testing.T) {
		t.Parallel()
		opts := launcher.StartOptions{
			DAGRunID: "test-run-id",
		}
		spec := builder.Start(dag, opts)

		assert.Contains(t, spec.Args, "--run-id=test-run-id")
	})

	t.Run("StartWithEmptySourceFileOverride", func(t *testing.T) {
		t.Parallel()
		sourceFile := ""
		spec := builder.Start(dag, launcher.StartOptions{SourceFile: &sourceFile})

		assert.Contains(t, spec.Args, "--source-file=")
	})

	t.Run("StartWithAllOptions", func(t *testing.T) {
		t.Parallel()
		opts := launcher.StartOptions{
			Params:       "env=prod",
			Quiet:        true,
			DAGRunID:     "full-test-id",
			TriggerActor: "alice",
			NoReuse:      true,
		}
		spec := builder.Start(dag, opts)

		assert.Contains(t, spec.Args, "start")
		assert.Contains(t, spec.Args, "--params-stdin")
		assert.Equal(t, "env=prod", spec.Params)
		assert.Contains(t, spec.Args, "-q")
		assert.Contains(t, spec.Args, "--run-id=full-test-id")
		assert.Contains(t, spec.Args, "--trigger-actor=alice")
		assert.Contains(t, spec.Args, "--no-reuse")
		assert.Contains(t, spec.Args, "--config")
		assert.Contains(t, spec.Args, "/path/to/dag.yaml")
	})

	t.Run("StartWithWorkerSelector", func(t *testing.T) {
		t.Parallel()
		spec := builder.Start(dag, launcher.StartOptions{
			WorkerSelector: map[string]string{"zone": "b", "gpu": "yes"},
		})

		assert.Equal(t, []string{"--worker-label=gpu=yes", "--worker-label=zone=b"}, workerLabelArgsOf(spec.Args))
	})

	t.Run("StartWithoutConfigFile", func(t *testing.T) {
		t.Parallel()
		cfgNoFile := &config.Config{
			Paths: config.PathsConfig{
				Executable:     "/usr/bin/dagu",
				ConfigFileUsed: "",
			},
		}
		builderNoFile := launcher.NewSubCmdBuilder(cfgNoFile)
		opts := launcher.StartOptions{}
		spec := builderNoFile.Start(dag, opts)

		assert.NotContains(t, spec.Args, "--config")
	})
}

// workerLabelArgsOf keeps the --worker-label arguments of a spec, in order.
func workerLabelArgsOf(args []string) []string {
	var labels []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "--worker-label=") {
			labels = append(labels, arg)
		}
	}
	return labels
}

func TestEnqueue(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/usr/bin/dagu",
			ConfigFileUsed: "/etc/dagu/config.yaml",
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{
		Name:       "test-dag",
		Location:   "/path/to/dag.yaml",
		WorkingDir: "/path/to",
	}

	t.Run("BasicEnqueue", func(t *testing.T) {
		t.Parallel()
		opts := launcher.EnqueueOptions{}
		spec := builder.Enqueue(dag, opts)

		assert.Equal(t, "/usr/bin/dagu", spec.Executable)
		assert.Contains(t, spec.Args, "enqueue")
		assert.Contains(t, spec.Args, "--config")
		assert.Contains(t, spec.Args, "/etc/dagu/config.yaml")
		assert.Contains(t, spec.Args, "/path/to/dag.yaml")
		assert.Equal(t, os.Stdout, spec.Stdout)
		assert.Equal(t, os.Stderr, spec.Stderr)
	})

	t.Run("EnqueueWithParams", func(t *testing.T) {
		t.Parallel()
		opts := launcher.EnqueueOptions{
			Params: "key=value",
		}
		spec := builder.Enqueue(dag, opts)

		assert.Contains(t, spec.Args, "--params-stdin")
		assert.NotContains(t, spec.Args, "key=value")
		assert.Equal(t, "key=value", spec.Params)
	})

	t.Run("EnqueueWithEmptySourceFileOverride", func(t *testing.T) {
		t.Parallel()
		sourceFile := ""
		spec := builder.Enqueue(dag, launcher.EnqueueOptions{SourceFile: &sourceFile})

		assert.Contains(t, spec.Args, "--source-file=")
	})

	t.Run("EnqueueWithWorkerSelector", func(t *testing.T) {
		t.Parallel()
		spec := builder.Enqueue(dag, launcher.EnqueueOptions{
			WorkerSelector: map[string]string{"zone": "b", "gpu": "yes"},
		})

		assert.Equal(t, []string{"--worker-label=gpu=yes", "--worker-label=zone=b"}, workerLabelArgsOf(spec.Args))
		assert.Equal(t, "/path/to/dag.yaml", spec.Args[len(spec.Args)-1], "the DAG stays the last argument")
	})

	t.Run("EnqueueWithQuiet", func(t *testing.T) {
		t.Parallel()
		opts := launcher.EnqueueOptions{
			Quiet: true,
		}
		spec := builder.Enqueue(dag, opts)

		assert.Contains(t, spec.Args, "-q")
	})

	t.Run("EnqueueWithDAGRunID", func(t *testing.T) {
		t.Parallel()
		opts := launcher.EnqueueOptions{
			DAGRunID: "enqueue-run-id",
		}
		spec := builder.Enqueue(dag, opts)

		assert.Contains(t, spec.Args, "--run-id=enqueue-run-id")
	})

	t.Run("EnqueueWithQueue", func(t *testing.T) {
		t.Parallel()
		opts := launcher.EnqueueOptions{
			Queue: "custom-queue",
		}
		spec := builder.Enqueue(dag, opts)

		assert.Contains(t, spec.Args, "--queue")
		assert.Contains(t, spec.Args, "custom-queue")
	})

	t.Run("EnqueueWithAllOptions", func(t *testing.T) {
		t.Parallel()
		opts := launcher.EnqueueOptions{
			Params:       "env=staging",
			Quiet:        true,
			DAGRunID:     "full-enqueue-id",
			Queue:        "priority-queue",
			TriggerActor: "alice",
			NoReuse:      true,
		}
		spec := builder.Enqueue(dag, opts)

		assert.Contains(t, spec.Args, "enqueue")
		assert.Contains(t, spec.Args, "--params-stdin")
		assert.Equal(t, "env=staging", spec.Params)
		assert.Contains(t, spec.Args, "-q")
		assert.Contains(t, spec.Args, "--run-id=full-enqueue-id")
		assert.Contains(t, spec.Args, "--queue")
		assert.Contains(t, spec.Args, "priority-queue")
		assert.Contains(t, spec.Args, "--trigger-actor=alice")
		assert.Contains(t, spec.Args, "--no-reuse")
		assert.Contains(t, spec.Args, "/path/to/dag.yaml")
	})
}

func TestDequeue(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/usr/bin/dagu",
			ConfigFileUsed: "/etc/dagu/config.yaml",
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{
		Name:       "test-dag",
		Location:   "/path/to/dag.yaml",
		WorkingDir: "/path/to",
	}

	t.Run("BasicDequeue", func(t *testing.T) {
		t.Parallel()
		dagRun := ir.NewDAGRunRef("test-dag", "run-123")
		spec := builder.Dequeue(dag, dagRun)

		assert.Equal(t, "/usr/bin/dagu", spec.Executable)
		assert.Contains(t, spec.Args, "dequeue")
		// Queue name should be the first argument after "dequeue"
		assert.Equal(t, "test-dag", spec.Args[1])
		assert.Contains(t, spec.Args, "--dag-run=test-dag:run-123")
		assert.Contains(t, spec.Args, "--config")
		assert.Contains(t, spec.Args, "/etc/dagu/config.yaml")
		assert.Equal(t, os.Stdout, spec.Stdout)
		assert.Equal(t, os.Stderr, spec.Stderr)
	})

	t.Run("DequeueWithoutConfig", func(t *testing.T) {
		t.Parallel()
		cfgNoFile := &config.Config{
			Paths: config.PathsConfig{
				Executable: "/usr/bin/dagu",
			},
		}
		builderNoFile := launcher.NewSubCmdBuilder(cfgNoFile)
		dagRun := ir.NewDAGRunRef("test-dag", "run-456")
		spec := builderNoFile.Dequeue(dag, dagRun)

		assert.NotContains(t, spec.Args, "--config")
		// Queue name should be the first argument after "dequeue"
		assert.Equal(t, "test-dag", spec.Args[1])
		assert.Contains(t, spec.Args, "--dag-run=test-dag:run-456")
	})

	t.Run("DequeueWithCustomQueue", func(t *testing.T) {
		t.Parallel()
		dagWithQueue := &ir.DAG{
			Name:       "test-dag",
			Queue:      "custom-queue",
			Location:   "/path/to/dag.yaml",
			WorkingDir: "/path/to",
		}
		dagRun := ir.NewDAGRunRef("test-dag", "run-789")
		spec := builder.Dequeue(dagWithQueue, dagRun)

		// Queue name should be the custom queue, not the DAG name
		assert.Equal(t, "custom-queue", spec.Args[1])
		assert.Contains(t, spec.Args, "--dag-run=test-dag:run-789")
	})
}

func TestRestart(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/usr/bin/dagu",
			ConfigFileUsed: "/etc/dagu/config.yaml",
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{
		Name:       "test-dag",
		Location:   "/path/to/dag.yaml",
		WorkingDir: "/path/to",
	}

	t.Run("BasicRestart", func(t *testing.T) {
		t.Parallel()
		opts := launcher.RestartOptions{}
		spec := builder.Restart(dag, opts)

		assert.Equal(t, "/usr/bin/dagu", spec.Executable)
		assert.Contains(t, spec.Args, "restart")
		assert.Contains(t, spec.Args, "--config")
		assert.Contains(t, spec.Args, "/etc/dagu/config.yaml")
		assert.Contains(t, spec.Args, "/path/to/dag.yaml")
	})

	t.Run("RestartWithQuiet", func(t *testing.T) {
		t.Parallel()
		opts := launcher.RestartOptions{
			Quiet: true,
		}
		spec := builder.Restart(dag, opts)

		assert.Contains(t, spec.Args, "-q")
	})

	t.Run("RestartWithScheduleTime", func(t *testing.T) {
		t.Parallel()
		opts := launcher.RestartOptions{
			ScheduleTime: "2026-03-13T10:00:00Z",
		}
		spec := builder.Restart(dag, opts)

		assert.Contains(t, spec.Args, "--schedule-time=2026-03-13T10:00:00Z")
	})

	t.Run("RestartWithoutConfig", func(t *testing.T) {
		t.Parallel()
		cfgNoFile := &config.Config{
			Paths: config.PathsConfig{
				Executable: "/usr/bin/dagu",
			},
		}
		builderNoFile := launcher.NewSubCmdBuilder(cfgNoFile)
		opts := launcher.RestartOptions{}
		spec := builderNoFile.Restart(dag, opts)

		assert.NotContains(t, spec.Args, "--config")
	})
}

func TestRetry(t *testing.T) {
	cfg := &config.Config{
		Paths: config.PathsConfig{
			Executable:     "/usr/bin/dagu",
			ConfigFileUsed: "/etc/dagu/config.yaml",
		},
	}

	builder := launcher.NewSubCmdBuilder(cfg)
	dag := &ir.DAG{
		Name:       "test-dag",
		Location:   "/path/to/dag.yaml",
		WorkingDir: "/path/to",
	}

	t.Run("BasicRetry", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{DAGRunID: "retry-run-id"})

		assert.Equal(t, "/usr/bin/dagu", spec.Executable)
		assert.Contains(t, spec.Args, "retry")
		assert.Contains(t, spec.Args, "--run-id=retry-run-id")
		assert.Contains(t, spec.Args, "--config")
		assert.Contains(t, spec.Args, "/etc/dagu/config.yaml")
		assert.Contains(t, spec.Args, "test-dag")
	})

	t.Run("RetryWithStepName", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID: "retry-run-id",
			Step:     "step-1",
		})

		assert.Contains(t, spec.Args, "--step=step-1")
		assert.NotContains(t, spec.Args, "--downstream")
	})

	t.Run("RetryWithDownstream", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID:          "retry-run-id",
			Step:              "step-1",
			IncludeDownstream: true,
		})

		assert.Contains(t, spec.Args, "--step=step-1")
		assert.Contains(t, spec.Args, "--downstream")
	})

	t.Run("RetryOmitsDownstreamWithoutStep", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID:          "retry-run-id",
			IncludeDownstream: true,
		})

		assert.NotContains(t, spec.Args, "--downstream")
	})

	t.Run("RetryWithBypassPreconditions", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID:            "retry-run-id",
			Step:                "step-1",
			BypassPreconditions: true,
		})

		assert.Contains(t, spec.Args, "--step=step-1")
		assert.Contains(t, spec.Args, "--bypass-preconditions")
	})

	t.Run("RetryOmitsBypassPreconditionsWithoutStep", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID:            "retry-run-id",
			BypassPreconditions: true,
		})

		assert.NotContains(t, spec.Args, "--bypass-preconditions")
	})

	t.Run("RetryWithActor", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID:     "retry-run-id",
			TriggerActor: "alice",
		})

		assert.Contains(t, spec.Args, "--trigger-actor=alice")
	})

	t.Run("RetryWithRootDAGRun", func(t *testing.T) {
		t.Parallel()
		root := ir.NewDAGRunRef("root-dag", "root-run-id")
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID: "child-run-id",
			Root:     root,
		})

		assert.Contains(t, spec.Args, "--root=root-dag:root-run-id")
	})

	t.Run("RetryWithAllOptions", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID:     "full-retry-id",
			Step:         "step-2",
			TriggerActor: "alice",
		})

		assert.Contains(t, spec.Args, "retry")
		assert.Contains(t, spec.Args, "--run-id=full-retry-id")
		assert.Contains(t, spec.Args, "--step=step-2")
		assert.Contains(t, spec.Args, "test-dag")
	})

	t.Run("RetryWithTarget", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{
			DAGRunID: "retry-run-id",
			Target:   "/path/to/library/dag.yaml",
		})

		assert.Equal(t, "/path/to/library/dag.yaml", spec.Args[len(spec.Args)-1])
		assert.NotContains(t, spec.Args, "test-dag")
	})

	t.Run("RetryDoesNotMarkQueueDispatch", func(t *testing.T) {
		t.Parallel()
		spec := builder.Retry(dag, launcher.RetryOptions{DAGRunID: "retry-run-id"})

		assert.NotContains(t, spec.Env, runenv.EnvKeyQueueDispatchRetry+"=1")
	})

	t.Run("RetryStripsInheritedQueueDispatchMarker", func(t *testing.T) {
		t.Setenv(runenv.EnvKeyQueueDispatchRetry, "1")
		spec := builder.Retry(dag, launcher.RetryOptions{DAGRunID: "retry-run-id"})

		assert.NotContains(t, spec.Env, runenv.EnvKeyQueueDispatchRetry+"=1")
	})

	t.Run("RetryWithoutConfig", func(t *testing.T) {
		t.Parallel()
		cfgNoFile := &config.Config{
			Paths: config.PathsConfig{
				Executable: "/usr/bin/dagu",
			},
		}
		builderNoFile := launcher.NewSubCmdBuilder(cfgNoFile)
		spec := builderNoFile.Retry(dag, launcher.RetryOptions{DAGRunID: "retry-run-id"})

		assert.NotContains(t, spec.Args, "--config")
	})
}

func TestCmdSpec(t *testing.T) {
	t.Parallel()
	t.Run("CmdSpecStructure", func(t *testing.T) {
		t.Parallel()
		spec := launcher.CmdSpec{
			Executable: "/usr/bin/test",
			Args:       []string{"arg1", "arg2"},
			Env:        []string{"VAR=value"},
			Stdout:     os.Stdout,
			Stderr:     os.Stderr,
		}

		assert.Equal(t, "/usr/bin/test", spec.Executable)
		assert.Equal(t, []string{"arg1", "arg2"}, spec.Args)
		assert.Equal(t, []string{"VAR=value"}, spec.Env)
		assert.Equal(t, os.Stdout, spec.Stdout)
		assert.Equal(t, os.Stderr, spec.Stderr)
	})
}

func TestStartProcessReportsPIDAndCompletion(t *testing.T) {
	t.Parallel()

	result, err := launcher.StartProcess(context.Background(), exitingCommandSpec())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Positive(t, result.PID)
	require.NotNil(t, result.Done)

	requireProcessCompletion(t, result, 5*time.Second)
}

func requireProcessCompletion(t *testing.T, result *launcher.StartResult, timeout time.Duration) {
	t.Helper()
	select {
	case err, ok := <-result.Done:
		require.True(t, ok)
		require.NoError(t, err)
	case <-time.After(timeout):
		t.Fatal("started process did not exit")
	}
}

func exitingCommandSpec() launcher.CmdSpec {
	if goruntime.GOOS == "windows" {
		return launcher.CmdSpec{
			Executable: "cmd.exe",
			Args:       []string{"/c", "exit", "0"},
		}
	}
	return launcher.CmdSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", "exit 0"},
	}
}

// A launch whose executable is gone, as when the running binary was deleted,
// is told apart from any other launch failure.
func TestLaunchMarksMissingExecutable(t *testing.T) {
	t.Parallel()

	missing := launcher.CmdSpec{Executable: filepath.Join(t.TempDir(), "missing-dagu")}
	// A directory exists but cannot be executed.
	unlaunchable := launcher.CmdSpec{Executable: t.TempDir()}

	launches := map[string]func(launcher.CmdSpec) error{
		"Run": func(spec launcher.CmdSpec) error {
			return launcher.Run(context.Background(), spec)
		},
		"StartProcess": func(spec launcher.CmdSpec) error {
			_, err := launcher.StartProcess(context.Background(), spec)
			return err
		},
	}
	for name, launch := range launches {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := launch(missing)
			require.ErrorIs(t, err, launcher.ErrExecutableMissing)

			err = launch(unlaunchable)
			require.Error(t, err)
			require.NotErrorIs(t, err, launcher.ErrExecutableMissing)
		})
	}
}

// A start or retry runs where its caller placed it, so its command carries
// the placement marker once, inherited or not. An enqueue or a restart places
// its run itself.
func TestSubCmdBuilderRunPlaced(t *testing.T) {
	t.Setenv(runenv.EnvKeyRunPlaced, "1")
	builder := launcher.NewSubCmdBuilder(&config.Config{Paths: config.PathsConfig{Executable: "/usr/bin/dagu"}})
	dag := &ir.DAG{Name: "etl", Location: "/dags/etl.yaml"}
	marker := runenv.EnvKeyRunPlaced + "=1"
	count := func(env []string) int {
		return len(slices.DeleteFunc(slices.Clone(env), func(e string) bool { return e != marker }))
	}

	assert.Equal(t, 1, count(builder.Start(dag, launcher.StartOptions{}).Env))
	assert.Equal(t, 1, count(builder.Retry(dag, launcher.RetryOptions{DAGRunID: "run-1"}).Env))
	assert.Zero(t, count(builder.Enqueue(dag, launcher.EnqueueOptions{}).Env))
	assert.Zero(t, count(builder.Restart(dag, launcher.RestartOptions{}).Env))
}
