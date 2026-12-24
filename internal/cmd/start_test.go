// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestStartCommand(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	dagStart := th.DAG(t, `max_active_runs: 1
steps:
  - name: "1"
    run: "true"
`)

	dagStartWithParams := th.DAG(t, `params: "p1 p2"
steps:
  - name: "1"
    run: "echo \"params is $1 and $2\""
`)
	dagStartWithSingleParam := th.DAG(t, `params: "p1"
steps:
  - name: "1"
    run: "echo \"params is $1\""
`)

	dagStartWithDAGRunID := th.DAG(t, `steps:
  - name: "1"
    run: "true"
`)

	tests := []test.CmdTest{
		{
			Name:        "StartDAG",
			Args:        []string{"start", dagStart.Location},
			ExpectedOut: []string{"Step started"},
		},
		{
			Name:        "StartDAGWithDefaultParams",
			Args:        []string{"start", dagStartWithParams.Location},
			ExpectedOut: []string{`params="[1=p1 2=p2]"`},
		},
		{
			Name:        "StartDAGWithParams",
			Args:        []string{"start", `--params="p3 p4"`, dagStartWithParams.Location},
			ExpectedOut: []string{`params="[1=p3 2=p4]"`},
		},
		{
			Name:        "StartDAGWithParamsAfterDash",
			Args:        []string{"start", dagStartWithParams.Location, "--", "p5", "p6"},
			ExpectedOut: []string{`params="[1=p5 2=p6`},
		},
		{
			Name:        "StartDAGWithSpacedParamAfterDash",
			Args:        []string{"start", dagStartWithSingleParam.Location, "--", "Something here"},
			ExpectedOut: []string{`params="[1=Something here]"`},
		},
		{
			Name:        "StartDAGWithRequestID",
			Args:        []string{"start", dagStartWithDAGRunID.Location, "--run-id", "CfmC9GPywTC24bXbY1yEU7eQANNvpdxAPJXdSKTSaCVC"},
			ExpectedOut: []string{"CfmC9GPywTC24bXbY1yEU7eQANNvpdxAPJXdSKTSaCVC"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.Name, func(t *testing.T) {
			th.RunCommand(t, cmd.Start(), tc)
		})
	}
}

func TestStartCommandResolvesRelativeNestedDAGPath(t *testing.T) {
	th := test.SetupCommand(t)
	relativePath := filepath.Join("nested", "relative.yaml")
	th.CreateDAGFile(t, relativePath, `
steps:
  - name: run
    run: "true"
`)
	t.Chdir(th.Config.Paths.DAGsDir)

	th.RunCommand(t, cmd.Start(), test.CmdTest{
		Name:        "StartRelativeNestedDAG",
		Args:        []string{"start", relativePath},
		ExpectedOut: []string{"Step started"},
	})
}

// A test file does not start: its name resolves to no DAG, and its path
// fails to load as a DAG. Both errors point at dagu test.
func TestStartRejectsTestFile(t *testing.T) {
	th := test.SetupCommand(t)
	th.CreateDAGFile(t, "release.test.yaml", "cases:\n  - name: deploys\n")
	t.Chdir(th.Config.Paths.DAGsDir)

	for _, arg := range []string{"release.test", "./release.test.yaml"} {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", arg}})
		require.ErrorIs(t, err, spec.ErrTestFile, arg)
		require.ErrorContains(t, err, "dagu test", arg)
	}
}

func TestStartCommand_BuiltExecutablePreservesExplicitEnv(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t, test.WithBuiltExecutable())

	dag := th.DAG(t, `name: built-start-explicit-env
env:
  - EXPORTED_SECRET: ${CMD_START_EXPLICIT_ENV}
steps:
  - name: "capture"
    run: printf '%s|%s' "$EXPORTED_SECRET" "${CMD_START_EXPLICIT_ENV:-}"
    output: RESULT
`)

	test.RunBuiltCLI(t, th.Helper, []string{"CMD_START_EXPLICIT_ENV=from-host"}, "start", dag.Location)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, status.Status)
	require.Equal(t, "from-host|", test.StatusOutputValue(t, &status, "RESULT"))
}

func TestCmdStart_BackwardCompatibility(t *testing.T) {
	t.Parallel()

	t.Run("ShouldRejectParametersAfterWithoutSeparator", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagContent := `
params: KEY1=default1 KEY2=default2
steps:
  - name: step1
    run: echo $KEY1 $KEY2
`
		dagFile := th.CreateDAGFile(t, "test-params.yaml", dagContent)

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagFile, "KEY1=value1", "KEY2=value2"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "use '--' before parameters")
	})

	t.Run("ShouldAcceptParamsFlag", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagContent := `
params: KEY=default
steps:
  - name: step1
    run: echo $KEY
`
		dagFile := th.CreateDAGFile(t, "test-params-flag.yaml", dagContent)

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagFile, "--params", "KEY=value"},
		})
		require.NoError(t, err)

		dag, err := spec.Load(th.Context, dagFile)
		require.NoError(t, err)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)
		require.Equal(t, "KEY=value", status.Params)
	})
}

func TestCmdStart_PositionalParamValidation(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	dagFile := th.CreateDAGFile(t, "test-positional-params.yaml", `
params: "p1 p2"
steps:
  - name: step1
    run: echo $1 $2
`)
	dagNoParamsFile := th.CreateDAGFile(t, "test-no-params.yaml", `
steps:
  - name: step1
    run: echo $1
`)

	t.Run("AllowsTooFewAfterDash", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagFile, "--", "only-one"},
		})
		require.NoError(t, err)
	})

	t.Run("RejectsTooManyAfterDash", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagFile, "--", "one", "two", "three"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "too many positional params: expected at most 2, got 3")
	})

	t.Run("AllowsTooFewWithParamsFlag", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--params", "only-one", dagFile},
		})
		require.NoError(t, err)
	})

	t.Run("AllowsNamedOnlyWithPositionalDefaults", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--params", "p1=value1 p2=value2", dagFile},
		})
		require.NoError(t, err)
	})

	t.Run("AllowsJSONParamsWithoutPositionalValidation", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--params", `{"p1":"value"}`, dagFile},
		})
		require.NoError(t, err)
	})

	t.Run("AllowsJSONAfterDashWithoutPositionalValidation", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagFile, "--", `{"p1":"value"}`},
		})
		require.NoError(t, err)

		dag, err := spec.Load(th.Context, dagFile)
		require.NoError(t, err)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)
		require.Contains(t, status.Params, "p1=value")
	})

	t.Run("AllowsPositionalWhenNoParamsDeclared", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagNoParamsFile, "--", "success"},
		})
		require.NoError(t, err)
	})
}

// Inherited stdin must remain available to the caller, such as a shell loop.
// These cases replace process stdin and must remain sequential.
func TestRunPreservesStdin(t *testing.T) {
	for _, commandName := range []string{"start", "enqueue"} {
		t.Run(commandName, func(t *testing.T) {
			th := test.SetupCommand(t)
			dag := th.DAG(t, `params: VALUE=default
steps:
  - name: print
    run: echo $VALUE
`)
			const input = "VALUE=from-stdin\n"
			pipeCommandStdin(t, input)
			command := cmd.Start()
			if commandName == "enqueue" {
				command = cmd.Enqueue()
			}
			th.RunCommand(t, command, test.CmdTest{
				Args: []string{commandName, dag.Location},
			})

			status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			require.Equal(t, "VALUE=default", status.Params)
			remaining, err := io.ReadAll(os.Stdin)
			require.NoError(t, err)
			require.Equal(t, input, string(remaining))
		})
	}
}

// Closed stdin must only fail commands that select it as their parameter source.
// These cases replace process stdin and must remain sequential.
func TestRunClosedStdin(t *testing.T) {
	stdin, err := os.Open(os.DevNull)
	require.NoError(t, err)
	require.NoError(t, stdin.Close())
	original := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() { os.Stdin = original })

	for _, commandName := range []string{"start", "enqueue"} {
		t.Run(commandName, func(t *testing.T) {
			for _, tt := range []struct {
				name   string
				flags  []string
				dash   []string
				params string
				fails  bool
			}{
				{name: "Selected", flags: []string{"--params-stdin"}, fails: true},
				{name: "Inherited", params: "VALUE=default"},
				{name: "Flag", flags: []string{"--params-stdin", "--params=VALUE=flag"}, params: "VALUE=flag"},
				{name: "EmptyFlag", flags: []string{"--params-stdin", "--params="}, params: "VALUE=default"},
				{name: "Dash", flags: []string{"--params-stdin"}, dash: []string{"--", "VALUE=dash"}, params: "VALUE=dash"},
				{name: "EmptyDash", flags: []string{"--params-stdin"}, dash: []string{"--"}, params: "VALUE=default"},
			} {
				t.Run(tt.name, func(t *testing.T) {
					th := test.SetupCommand(t)
					dag := th.DAG(t, "params: VALUE=default\nsteps:\n  - name: print\n    run: echo $VALUE\n")
					args := append([]string{commandName, "--run-id=closed-stdin"}, tt.flags...)
					args = append(args, dag.Location)
					args = append(args, tt.dash...)
					command := cmd.Start()
					if commandName == "enqueue" {
						command = cmd.Enqueue()
					}
					err := th.RunCommandWithError(t, command, test.CmdTest{Args: args})
					if tt.fails {
						require.ErrorContains(t, err, "params from stdin")
						_, err = th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, "closed-stdin"))
						require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
						return
					}
					require.NoError(t, err)
					status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
					require.NoError(t, err)
					require.Equal(t, tt.params, status.Params)
				})
			}
		})
	}
}

// The cases run the dagu binary with the params on its own stdin, so they
// leave the stdin of the test process alone and run in parallel.
func TestCmdStart_StdinParams(t *testing.T) {
	t.Parallel()

	positionalDAG := `params: "p1 p2"
steps:
  - name: "1"
    run: "echo \"params is $1 and $2\""
`
	namedDAG := `params: KEY1=default1 KEY2=default2
steps:
  - name: "1"
    run: "echo $KEY1 $KEY2"
`

	t.Run("PipedPositionalParams", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, positionalDAG)
		output, err := runWithStdin(th, "s1 s2\n", "start", "--params-stdin", dag.Location)
		require.NoError(t, err, "output: %s", output)
		require.Contains(t, output, `params="[1=s1 2=s2]`)
		assertLatestParams(t, th, dag.Location, "1=s1 2=s2")
	})

	for _, tt := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "Quoted", input: `"hello world"`, want: "1=hello world"},
		{name: "EmptyValue", input: `""`, want: "1="},
		{name: "QuotedSpaces", input: `" hello world "`, want: "1= hello world "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			th := test.SetupCommand(t, test.WithBuiltExecutable())
			dag := th.DAG(t, "params: default\nsteps:\n  - name: print\n    run: echo ok\n")
			output, err := runWithStdin(th, tt.input, "start", "--params-stdin", dag.Location)
			require.NoError(t, err, "output: %s", output)
			assertLatestParams(t, th, dag.Location, tt.want)
		})
	}

	t.Run("PipedNamedParamsAcrossLines", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, namedDAG)
		output, err := runWithStdin(th, "KEY1=\"hello world\"\nKEY2=\"\"\n", "start", "--params-stdin", dag.Location)
		require.NoError(t, err, "output: %s", output)
		assertLatestParams(t, th, dag.Location, "KEY1=hello world KEY2=")
	})

	t.Run("PipedJSONParams", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, `params: KEY=default
steps:
  - name: "1"
    run: "echo $KEY"
`)
		output, err := runWithStdin(th, `{"KEY":"v1"}`, "start", "--params-stdin", dag.Location)
		require.NoError(t, err, "output: %s", output)
		assertLatestParams(t, th, dag.Location, "KEY=v1")
	})

	t.Run("EmptyStdinBehavesLikeNoParams", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, namedDAG)
		output, err := runWithStdin(th, "", "start", "--params-stdin", dag.Location)
		require.NoError(t, err, "output: %s", output)
		assertLatestParams(t, th, dag.Location, "KEY1=default1 KEY2=default2")
	})

	t.Run("WhitespaceStdinBehavesLikeNoParams", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, namedDAG)
		output, err := runWithStdin(th, "  \n\t\n", "start", "--params-stdin", dag.Location)
		require.NoError(t, err, "output: %s", output)
		assertLatestParams(t, th, dag.Location, "KEY1=default1 KEY2=default2")
	})

	t.Run("ParamsFlagTakesPrecedenceOverStdin", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, positionalDAG)
		output, err := runWithStdin(th, "s1 s2\n", "start", "--params-stdin", `--params="c1 c2"`, dag.Location)
		require.NoError(t, err, "output: %s", output)
		assertLatestParams(t, th, dag.Location, "1=c1 2=c2")
	})

	t.Run("DashArgsTakePrecedenceOverStdin", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, positionalDAG)
		output, err := runWithStdin(th, "s1 s2\n", "start", "--params-stdin", dag.Location, "--", "d1", "d2")
		require.NoError(t, err, "output: %s", output)
		assertLatestParams(t, th, dag.Location, "1=d1 2=d2")
	})

	t.Run("RejectsTooManyPositionalFromStdin", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dag := th.DAG(t, positionalDAG)
		output, err := runWithStdin(th, "one two three\n", "start", "--params-stdin", dag.Location)
		require.Error(t, err)
		require.Contains(t, output, "too many positional params: expected at most 2, got 3")
	})
}

// runWithStdin runs the dagu binary with args and input on its stdin, and
// returns its output.
func runWithStdin(th test.Command, input string, args ...string) (string, error) {
	command := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag(args, th.Config)...) //nolint:gosec // Test executes the repository binary.
	command.Env = th.ChildEnv
	command.Stdin = strings.NewReader(input)
	output, err := command.CombinedOutput()
	return string(output), err
}

// pipeCommandStdin replaces process stdin with a pipe holding input until the
// test ends. The caller must not be parallel.
func pipeCommandStdin(t *testing.T, input string) {
	t.Helper()

	stdin, writer, err := os.Pipe()
	require.NoError(t, err)
	originalStdin := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() {
		os.Stdin = originalStdin
		require.NoError(t, stdin.Close())
	})
	_, err = writer.WriteString(input)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
}

func assertLatestParams(t *testing.T, th test.Command, dagPath, want string) {
	t.Helper()

	dag, err := spec.Load(th.Context, dagPath)
	require.NoError(t, err)
	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, status.Status)
	require.Equal(t, want, status.Params)
}

func TestCmdStart_FromRunID(t *testing.T) {
	t.Parallel()

	t.Run("RejectsStdinParams", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--from-run-id=source", "--params-stdin", "dag.yaml"},
		})
		require.ErrorContains(t, err, "parameters cannot be provided when using --from-run-id")
	})

	t.Run("ReschedulesWithStoredParameters", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dag := th.DAG(t, `params: "alpha beta"
steps:
  - name: "echo"
    run: "echo $1 $2"
`)

		// Kick off an initial run so we have history to clone.
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dag.Location},
		})

		ctx := context.Background()
		originalStatus, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, originalStatus.Status)

		newRunID := "rescheduled_run"
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{
				"start",
				fmt.Sprintf("--from-run-id=%s", originalStatus.DAGRunID),
				fmt.Sprintf("--run-id=%s", newRunID),
				dag.Name,
			},
		})

		require.Eventually(t, func() bool {
			status, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, newRunID)
			return err == nil && status != nil && status.Status == ir.Succeeded
		}, 5*time.Second, 100*time.Millisecond)

		newStatus, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, newRunID)
		require.NoError(t, err)
		require.NotNil(t, newStatus)
		require.Equal(t, originalStatus.Params, newStatus.Params)
		require.Equal(t, originalStatus.ParamsList, newStatus.ParamsList)
	})

}

func TestCmdStart_Only(t *testing.T) {
	t.Parallel()

	const chainDAG = `steps:
  - id: first
    run: echo first
  - name: second step
    id: second
    run: echo second
  - id: third
    run: echo third
`
	// consume echoes the value produce published through a legacy output
	// variable, so the carried value shows up in consume's own output.
	const outputsDAG = `steps:
  - id: produce
    run: echo from-source
    output: VALUE
  - id: consume
    depends: produce
    run: echo got-${VALUE}
    output: RESULT
`

	t.Run("SkipsOthers", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, chainDAG)

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=third", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, ir.Succeeded, status.Status)
		require.Equal(t, ir.TriggerTypeManual, status.TriggerType)
		require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSkipped, ir.NodeSucceeded}, nodeStatuses(status))
	})

	t.Run("ByID", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, chainDAG)

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=second", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSucceeded, ir.NodeSkipped}, nodeStatuses(status))
	})

	t.Run("OutputsFrom", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--outputs-from=source", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSucceeded}, nodeStatuses(status))
		require.Equal(t, "RESULT=got-from-source", outputVariable(t, status.Nodes[1], "RESULT"))
	})

	// A carried step that changed since its run is refused with what changed,
	// and --allow-changed reuses its outputs anyway and records the change.
	t.Run("ChangedStep", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})
		require.NoError(t, os.WriteFile(dag.Location, []byte(strings.Replace(outputsDAG, "echo from-source", "echo from-edit", 1)), 0o600))

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=refused", "--only=consume", "--outputs-from=source", dag.Location},
		})
		require.ErrorContains(t, err, "step produce cannot be reused from run source: the step changed since that run; pass --allow-changed to reuse the changed steps anyway")

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=allowed", "--only=consume", "--outputs-from=source", "--allow-changed", dag.Location},
		})
		status := readRunStatus(t, th, dag.Name, "allowed")
		require.Equal(t, "RESULT=got-from-source", outputVariable(t, status.Nodes[1], "RESULT"))
		require.Len(t, status.ReusedInputs, 1)
		require.Equal(t, []ir.StepChange{ir.StepChangeStep}, status.ReusedInputs[0].Changes)
	})

	// --reuse-from runs only the steps that changed since a run, and the
	// steps after them; the others carry their outputs from that run.
	t.Run("ReuseFrom", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})
		require.NoError(t, os.WriteFile(dag.Location, []byte(strings.Replace(outputsDAG, "echo got-", "echo now-", 1)), 0o600))

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=reused", "--reuse-from=source", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "reused")
		require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSucceeded}, nodeStatuses(status))
		require.Equal(t, "RESULT=now-from-source", outputVariable(t, status.Nodes[1], "RESULT"))

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=both", "--reuse-from=source", "--only=consume", dag.Location},
		})
		require.ErrorContains(t, err, "--reuse-from chooses the steps to run itself")
	})

	// A run that takes steps from another takes the values that it computed for
	// its params too, and says which param keeps it from doing so.
	t.Run("ReusesComputedParams", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("the eval reads /dev/urandom")
		}
		th := test.SetupCommand(t)
		const evalDAG = `params:
  - name: x
    eval: "$(od -An -N8 -tx1 /dev/urandom | tr -d ' \\n')"
` + outputsDAG
		dag := th.DAG(t, evalDAG)
		edit := func(replacements ...string) {
			require.NoError(t, os.WriteFile(dag.Location, []byte(strings.NewReplacer(replacements...).Replace(evalDAG)), 0o600))
		}
		start := func(args ...string) error {
			return th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
				Args: append(append([]string{"start"}, args...), dag.Location),
			})
		}
		for _, id := range []string{"source", "other"} {
			require.NoError(t, start("--run-id="+id))
		}
		source := readRunStatus(t, th, dag.Name, "source")
		require.Len(t, source.ParamsList, 1)

		require.NoError(t, start("--run-id=selected", "--only=consume", "--outputs-from=source"))
		require.NoError(t, start("--run-id=named", "--only=consume", "--output-from=produce=source"))
		edit("echo got-", "echo now-")
		require.NoError(t, start("--run-id=reused", "--reuse-from=source"))
		for _, id := range []string{"selected", "named", "reused"} {
			status := readRunStatus(t, th, dag.Name, id)
			require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSucceeded}, nodeStatuses(status), id)
			require.Equal(t, source.ParamsList, status.ParamsList, id)
		}

		// Two runs that computed different values give none.
		err := start("--run-id=mixed", "--only=consume", "--outputs-from=source", "--output-from=produce=other")
		require.ErrorContains(t, err, "step produce cannot be reused from run other: the parameters (x) changed since that run")

		edit("-N8", "-N4", "echo got-", "echo now-")
		err = start("--run-id=refused", "--only=consume", "--outputs-from=source")
		require.ErrorContains(t, err, "step produce cannot be reused from run source: the parameters (x) changed since that run")
		var stderr bytes.Buffer
		reuse := cmd.Start()
		reuse.SetErr(&stderr)
		th.RunCommand(t, reuse, test.CmdTest{Args: []string{"start", "--run-id=rerun", "--reuse-from=source", dag.Location}})
		require.Contains(t, stderr.String(), "reusing no step from run source: the parameters (x) changed since that run")
		rerun := readRunStatus(t, th, dag.Name, "rerun")
		require.Equal(t, []ir.NodeStatus{ir.NodeSucceeded, ir.NodeSucceeded}, nodeStatuses(rerun))
		require.Len(t, rerun.ParamsList, 1)
		require.NotEqual(t, source.ParamsList, rerun.ParamsList)
	})

	// A run that reuses no step computes its params anew.
	t.Run("ReusesNoComputedParamWithoutAStep", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("the eval reads /dev/urandom")
		}
		th := test.SetupCommand(t)
		dag := th.DAG(t, `params:
  - name: x
    eval: "$(od -An -N8 -tx1 /dev/urandom | tr -d ' \\n')"
`+outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=source", dag.Location}})
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=again", "--reuse-from=source", dag.Location}})

		again := readRunStatus(t, th, dag.Name, "again")
		require.Equal(t, []ir.NodeStatus{ir.NodeSucceeded, ir.NodeSucceeded}, nodeStatuses(again))
		require.Len(t, again.ParamsList, 1)
		require.NotEqual(t, readRunStatus(t, th, dag.Name, "source").ParamsList, again.ParamsList)
	})

	// --output-from names the run that gives the outputs of one skipped step,
	// and the run records that run with the times of the source step.
	t.Run("OutputFrom", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--output-from=produce=source", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSucceeded}, nodeStatuses(status))
		require.Equal(t, "RESULT=got-from-source", outputVariable(t, status.Nodes[1], "RESULT"))
		source := readRunStatus(t, th, dag.Name, "source")
		require.Len(t, status.ReusedInputs, 1)
		reused := status.ReusedInputs[0]
		require.Equal(t, "produce", reused.Step)
		require.Equal(t, "source", reused.RunID)
		require.Equal(t, ir.ReusedInputViaRun, reused.Via)
		require.NotEmpty(t, reused.StartedAt)
		require.Equal(t, source.Nodes[0].StartedAt, reused.StartedAt)
		require.Equal(t, source.Nodes[0].FinishedAt, reused.FinishedAt)
	})

	// The run of --output-from wins over --outputs-from for its step.
	t.Run("OutputFromWinsOverOutputsFrom", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, `steps:
  - id: produce
    run: echo from-${DAG_RUN_ID}
    output: VALUE
  - id: consume
    depends: produce
    run: echo got-${VALUE}
    output: RESULT
`)
		for _, id := range []string{"first", "second"} {
			th.RunCommand(t, cmd.Start(), test.CmdTest{
				Args: []string{"start", "--run-id=" + id, dag.Location},
			})
		}

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--outputs-from=first", "--output-from=produce=second", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, "RESULT=got-from-second", outputVariable(t, status.Nodes[1], "RESULT"))
		require.Len(t, status.ReusedInputs, 1)
		require.Equal(t, "second", status.ReusedInputs[0].RunID)
	})

	t.Run("OutputFromRunOfAnotherDAG", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		other := th.DAG(t, "steps:\n  - id: other\n    run: echo other\n")
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=elsewhere", other.Location},
		})

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--output-from=produce=elsewhere", dag.Location},
		})
		require.ErrorContains(t, err, "step produce cannot be reused from run elsewhere: the run does not exist for DAG "+dag.Name)
		requireNoRun(t, th, dag.Name, "only")
	})

	t.Run("OutputFromMissingRun", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--output-from=produce=missing", dag.Location},
		})
		require.ErrorContains(t, err, "step produce cannot be reused from run missing: the run does not exist for DAG "+dag.Name)
		requireNoRun(t, th, dag.Name, "only")
	})

	t.Run("OutputFromFailedStep", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, `steps:
  - id: produce
    run: exit 1
    output: VALUE
  - id: consume
    depends: produce
    run: echo got-${VALUE}
`)
		_ = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--output-from=produce=source", dag.Location},
		})
		require.ErrorContains(t, err, "step produce cannot be reused from run source: the step did not succeed there")
		requireNoRun(t, th, dag.Name, "only")
	})

	t.Run("OutputFromSelectedStep", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})

		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--output-from=consume=source", dag.Location},
		})
		require.ErrorContains(t, err, `names step "consume", which is selected to run`)
		requireNoRun(t, th, dag.Name, "only")
	})

	// The deprecated --output stands in for the skipped producer without any
	// earlier run, and records no source run.
	t.Run("SetsOutput", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--output=produce.VALUE=given", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, []ir.NodeStatus{ir.NodeSkipped, ir.NodeSucceeded}, nodeStatuses(status))
		require.Equal(t, "RESULT=got-given", outputVariable(t, status.Nodes[1], "RESULT"))
		require.Empty(t, status.ReusedInputs)
	})

	t.Run("OutputOverridesSource", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--outputs-from=source", "--output=produce.VALUE=given", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, "RESULT=got-given", outputVariable(t, status.Nodes[1], "RESULT"))
	})

	// A failed producer publishes no outputs, so none are carried into the
	// selected step.
	t.Run("FailedSource", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, `steps:
  - id: produce
    run: |
      echo from-source
      exit 1
    output: VALUE
  - id: consume
    depends: produce
    run: echo got-${VALUE}
    output: RESULT
`)
		_ = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=source", dag.Location},
		})

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--outputs-from=source", dag.Location},
		})

		status := readRunStatus(t, th, dag.Name, "only")
		require.Equal(t, ir.NodeSucceeded, status.Nodes[1].Status)
		require.NotContains(t, outputVariable(t, status.Nodes[1], "RESULT"), "from-source")
	})

	rejects := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "UnknownStep", args: []string{"--only=missing"}, wantErr: `unknown step "missing"`},
		{name: "NeedsOnly", args: []string{"--outputs-from=source"}, wantErr: "--outputs-from requires --only"},
		{name: "FromRunID", args: []string{"--only=first", "--from-run-id=source"}, wantErr: "--only cannot be combined with --from-run-id"},
		{name: "SubDAGRun", args: []string{"--only=first", "--run-id=child", "--parent=parent:run", "--root=parent:run"}, wantErr: "--only cannot be combined with --parent"},
		{name: "OutputFromNeedsOnly", args: []string{"--output-from=first=source"}, wantErr: "--output-from requires --only"},
		{name: "OutputFromWithoutRun", args: []string{"--only=third", "--output-from=first"}, wantErr: `invalid --output-from "first": expected <step>=<run-id>`},
		{name: "OutputFromWithoutStep", args: []string{"--only=third", "--output-from==source"}, wantErr: `invalid --output-from "=source": expected <step>=<run-id>`},
		{name: "OutputFromTwice", args: []string{"--only=third", "--output-from=first=a", "--output-from=first=b"}, wantErr: `--output-from names step "first" more than once`},
		{name: "OutputNeedsOnly", args: []string{"--output=first.value=x"}, wantErr: "--output requires --only"},
		{name: "OutputWithoutValue", args: []string{"--only=third", "--output=first.value"}, wantErr: `invalid --output "first.value": expected <step>.<name>=<value>`},
		{name: "OutputWithoutName", args: []string{"--only=third", "--output=first=x"}, wantErr: `invalid --output "first": expected <step>.<name>=<value>`},
		{name: "OutputTwice", args: []string{"--only=third", "--output=first.value=a", "--output=first.value=b"}, wantErr: `--output sets "first.value" more than once`},
		{name: "OutputOfSelectedStep", args: []string{"--only=third", "--output=third.value=x"}, wantErr: `cannot set outputs of step "third": it is selected to run`},
		{name: "ReuseFromEmpty", args: []string{"--reuse-from= "}, wantErr: "--reuse-from must name a run"},
		{name: "ReuseFromSubDAGRun", args: []string{"--reuse-from=source", "--run-id=child", "--parent=parent:run", "--root=parent:run"}, wantErr: "--reuse-from cannot be combined with --parent"},
	}
	for _, tt := range rejects {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			th := test.SetupCommand(t)
			dag := th.DAG(t, chainDAG)

			err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
				Args: append(append([]string{"start"}, tt.args...), dag.Location),
			})
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	t.Run("ActiveSource", func(t *testing.T) {
		t.Parallel()
		th := test.SetupCommand(t)
		dag := th.DAG(t, outputsDAG)
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), "source", persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := ir.InitialStatus(dag.DAG)
		status.DAGRunID = "source"
		status.AttemptID = attempt.ID()
		status.Status = ir.Queued
		writeStatus(t, th.Context, attempt, status)

		err = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=only", "--only=consume", "--outputs-from=source", dag.Location},
		})
		require.ErrorContains(t, err, "outputs are reused only from a finished run")
	})
}

// With a run key, a run dagu start begins reports its trigger to Dagu
// Console only when --trigger-type was passed, also when it runs only some
// of its steps. Not parallel: the run key comes from the environment.
func TestCmdStart_JobRunTrigger(t *testing.T) {
	console := newJobConsole(t)

	const twoSteps = `steps:
  - id: first
    run: echo first
  - id: second
    run: echo second
`
	for name, tc := range map[string]struct {
		flags []string
		want  string
	}{
		"AllSteps":      {want: ""},
		"OnlySome":      {flags: []string{"--only=second"}, want: ""},
		"PassedTrigger": {flags: []string{"--only=second", "--trigger-type=scheduler"}, want: "scheduler"},
	} {
		t.Run(name, func(t *testing.T) {
			th := test.SetupCommand(t)
			dag := th.DAG(t, twoSteps)

			args := append(append([]string{"start"}, tc.flags...), dag.Location)
			th.RunCommand(t, cmd.Start(), test.CmdTest{Args: args})

			status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			console.requireAttemptReported(t, status.AttemptID, tc.want)
		})
	}

	t.Run("ServerReportsRuns", func(t *testing.T) {
		th := test.SetupCommand(t)
		dag := th.DAG(t, twoSteps)
		lease := cmd.CloudReportLeaseForTest(th.Config)
		require.NoError(t, lease.TryLock())
		t.Cleanup(func() { _ = lease.Unlock() })
		reportsBefore := len(console.reports())

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--trigger-type=scheduler", dag.Location},
		})

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)
		require.Len(t, console.reports(), reportsBefore)
	})
}

// jobConsole is a fake Dagu Console that keeps the job reports it takes.
type jobConsole struct {
	*httptest.Server
	mu   sync.Mutex
	runs []jobReport
}

type jobReport struct {
	Active   map[string]any `json:"active"`
	Finished map[string]any `json:"finished"`
}

// newJobConsole starts a fake Console that the commands the test runs report
// to with a run key from the environment. A run key goes only to an https
// Console, through Go's default transport, so that transport trusts this one
// until the test ends; a test using it must not be parallel.
func newJobConsole(t *testing.T) *jobConsole {
	t.Helper()
	c := &jobConsole{}
	c.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Console reads a body sent with Content-Encoding: gzip decompressed.
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, "invalid gzip body", http.StatusBadRequest)
				return
			}
			body = zr
		}
		var report jobReport
		if err := json.NewDecoder(body).Decode(&report); err == nil {
			c.mu.Lock()
			c.runs = append(c.runs, report)
			c.mu.Unlock()
		}
		_, _ = io.WriteString(w, `{"stored":1}`)
	}))
	t.Cleanup(c.Close)
	transport := http.DefaultTransport
	http.DefaultTransport = c.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	t.Setenv("DAGU_CLOUD_RUN_KEY", "drk_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("DAGU_LICENSE_CLOUD_URL", c.URL)
	return c
}

// requireAttemptReported checks that Console took reports on the attempt
// attemptID, its finish last, and that each carries trigger.
func (c *jobConsole) requireAttemptReported(t *testing.T, attemptID, trigger string) {
	t.Helper()
	var reports []jobReport
	for _, report := range c.reports() {
		if report.run()["attempt_id"] == attemptID {
			reports = append(reports, report)
		}
	}
	require.NotEmpty(t, reports, "attempt %s was not reported", attemptID)
	require.NotNil(t, reports[len(reports)-1].Finished, "the attempt's finish is reported last")
	for _, report := range reports {
		require.Equal(t, trigger, report.run()["trigger_type"])
	}
}

func (c *jobConsole) reports() []jobReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]jobReport(nil), c.runs...)
}

// run is the run a report carries, in progress or finished.
func (r jobReport) run() map[string]any {
	if r.Active != nil {
		return r.Active
	}
	return r.Finished
}

func readRunStatus(t *testing.T, th test.Command, dagName, dagRunID string) *ir.DAGRunStatus {
	t.Helper()
	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagName, dagRunID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	return status
}

// requireNoRun makes sure that a rejected start left no run behind.
func requireNoRun(t *testing.T, th test.Command, dagName, dagRunID string) {
	t.Helper()
	_, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagName, dagRunID))
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
}

func nodeStatuses(status *ir.DAGRunStatus) []ir.NodeStatus {
	statuses := make([]ir.NodeStatus, 0, len(status.Nodes))
	for _, node := range status.Nodes {
		statuses = append(statuses, node.Status)
	}
	return statuses
}

func outputVariable(t *testing.T, node *ir.Node, key string) string {
	t.Helper()
	require.NotNil(t, node.OutputVariables)
	value, ok := node.OutputVariables.Load(key)
	require.True(t, ok, "output variable %s not recorded", key)
	return value.(string)
}

func TestCmdStart_DuplicateRunIDDoesNotOverwriteExistingAttempt(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	dag := th.DAG(t, `name: duplicate-start-dag
steps:
  - name: "1"
    run: "true"
`)

	runID := "existing-run"
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	status := ir.InitialStatus(dag.DAG)
	status.DAGRunID = runID
	status.AttemptID = attempt.ID()
	writeStatus(t, th.Context, attempt, status)

	err = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", "--run-id", runID, dag.Location},
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "already exists")

	latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)
	require.Equal(t, attempt.ID(), latestAttempt.ID())

	latestStatus, err := latestAttempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.NotStarted, latestStatus.Status)
	require.Empty(t, latestStatus.Error)
}

func TestCmdStart_AcceptsLegacyProcArtifactsDuringContextInit(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	dag := th.DAG(t, `name: start-after-legacy-proc
steps:
  - name: "1"
    run: "true"
`)

	writeLegacyCommandProcFile(
		t,
		th.Config.Paths.ProcDir,
		"legacy-group",
		"legacy-dag",
		"legacy-run",
		time.Now().UTC().Add(-time.Minute),
		time.Now().UTC().Add(-10*time.Second),
	)

	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", dag.Location},
	})
	require.NoError(t, err)
}

func writeLegacyCommandProcFile(
	t *testing.T,
	procDir, groupName, dagName, dagRunID string,
	createdAt, heartbeatAt time.Time,
) string {
	t.Helper()

	path := filepath.Join(
		procDir,
		groupName,
		dagName,
		fmt.Sprintf("proc_%s_%s.proc", createdAt.UTC().Format("20060102_150405Z"), dagRunID),
	)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))

	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, uint64(heartbeatAt.UTC().Unix())) //nolint:gosec
	require.NoError(t, os.WriteFile(path, buf, 0o600))
	require.NoError(t, os.Chtimes(path, heartbeatAt, heartbeatAt))

	return path
}

// A run that fails before its first step is listed as failed, with the reason,
// in which the secrets that are resolved by then are masked.
func TestStartCommand_RecordsFailedSetup(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, field, step, want string
		// repairable is set if the run succeeds once the file is gone that is in
		// the place of a directory.
		repairable bool
	}{
		{name: "Tools", want: "prepare DAG tools", field: `
retry_policy: {limit: 2, interval_sec: 1}
tools:
  registry: {type: local, path: ./missing.yaml}
  packages:
    - {package: example/tool, version: v1.0.0, commands: [tool]}
`},
		{name: "LogDir", want: "failed to initialize log file", field: "log_dir: ./file/logs\n", repairable: true},
		{name: "ArtifactDir", want: "failed to initialize artifact directory", field: "artifacts: {enabled: true, dir: ./file/artifacts}\n", repairable: true},
		{name: "Dependencies", want: "prepare DAG file dependencies", step: "    dependencies: missing.txt\n"},
		{name: "Secret", want: "*******.txt", step: "    dependencies: s3cr3t.txt\n",
			field: "secrets: [{name: TOKEN, provider: env, key: SETUP_TOKEN}]\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			th := test.SetupCommand(t, test.WithBuiltExecutable())
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
			dag := th.DAG(t, fmt.Sprintf("working_dir: %q\nparams: {REGION: tokyo}\n%ssteps:\n  - run: exit 0\n%s", dir,
				strings.ReplaceAll(tt.field, "./", filepath.ToSlash(dir)+"/"), tt.step))

			readStatus := func(runID string) *ir.DAGRunStatus {
				attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
				require.NoError(t, err)
				status, err := attempt.ReadStatus(th.Context)
				require.NoError(t, err)
				return status
			}

			// A quiet command, as the server starts it, ends within the run.
			for i, args := range [][]string{{"-q"}, nil} {
				runID := fmt.Sprintf("run-%d", i)
				args = append([]string{"start", "--run-id", runID}, args...)
				_, err := test.RunBuiltCLICommand(t, th.Helper, []string{"SETUP_TOKEN=s3cr3t"}, append(args, dag.Location, "--", "REGION=osaka")...)
				require.Error(t, err)

				status := readStatus(runID)
				require.Equal(t, ir.Failed, status.Status)
				require.Contains(t, status.Error, tt.want)
				require.NotContains(t, status.Error, "s3cr3t")
				require.Equal(t, []string{"REGION=osaka"}, status.ParamsList)
				require.Equal(t, ir.TriggerTypeManual, status.TriggerType)
				if dag.RetryPolicy != nil {
					require.Equal(t, dag.RetryPolicy.Limit, status.AutoRetryLimit)
				}
			}

			if tt.repairable {
				require.NoError(t, os.Remove(filepath.Join(dir, "file")))
				test.RunBuiltCLI(t, th.Helper, nil, "retry", "--run-id", "run-1", dag.Name)
				retried := readStatus("run-1")
				require.Equal(t, ir.Succeeded, retried.Status)
				require.FileExists(t, retried.Log)
			}
		})
	}
}

// A DAG with a restart_policy has one run at a time: no command starts a run
// next to the active one. Once none is active, a manual start works again.
func TestStartCommand_ServiceDAGRunsOneAtATime(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `restart_policy: always
restart_wait_sec: 1
steps:
  - name: "1"
    run: "echo ok"
`)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=ended", dag.Location}})
	th.RunCommand(t, cmd.Enqueue(), test.CmdTest{Args: []string{"enqueue", "--run-id=queued", dag.Location}})

	for _, tt := range []struct {
		name    string
		command *cobra.Command
		args    []string
	}{
		{"Start", cmd.Start(), []string{"start", dag.Location}},
		{"StartStep", cmd.Start(), []string{"start", "--only=1", dag.Location}},
		{"StartFromRun", cmd.Start(), []string{"start", "--from-run-id=ended", dag.Name}},
		{"Enqueue", cmd.Enqueue(), []string{"enqueue", dag.Location}},
		{"Retry", cmd.Retry(), []string{"retry", "--run-id=ended", dag.Name}},
	} {
		err := th.RunCommandWithError(t, tt.command, test.CmdTest{Args: tt.args})
		require.ErrorContains(t, err, "restart_policy", tt.name)
	}

	th.RunCommand(t, cmd.Dequeue(), test.CmdTest{Args: []string{"dequeue", dag.ProcGroup(), "--dag-run", dag.Name + ":queued"}})
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=back", dag.Location}})
}

// Other DAGs can run next to an active run.
func TestStartCommand_OtherDAGRunsNextToActiveRun(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `steps:
  - name: "1"
    run: "echo ok"
`)
	th.RunCommand(t, cmd.Enqueue(), test.CmdTest{Args: []string{"enqueue", "--run-id=queued", dag.Location}})
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=next", dag.Location}})
}

// The scheduler follows the current definition, so a run whose snapshot predates
// the restart_policy is refused like any other.
func TestStartCommand_ServiceDAGFollowsCurrentDefinition(t *testing.T) {
	t.Parallel()

	const steps = `steps:
  - name: "1"
    run: "echo ok"
`
	th := test.SetupCommand(t)
	dag := th.DAG(t, steps)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=ended", dag.Location}})

	require.NoError(t, os.WriteFile(dag.Location, []byte("restart_policy: always\nrestart_wait_sec: 1\n"+steps), 0600))
	th.RunCommand(t, cmd.Enqueue(), test.CmdTest{Args: []string{"enqueue", "--run-id=queued", dag.Location}})

	err := th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id=ended", dag.Name}})
	require.ErrorContains(t, err, "restart_policy")
	err = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--from-run-id=ended", dag.Name}})
	require.ErrorContains(t, err, "restart_policy")
}

// The current definition decides whether a DAG is disabled. A run's own is
// found by the file the run came from, also for a DAG named otherwise.
func TestStartCommand_DisabledDAGFollowsCurrentDefinition(t *testing.T) {
	t.Parallel()

	const steps = `name: renamed_dag
steps:
  - name: "1"
    run: "echo ok"
`
	th := test.SetupCommand(t)
	dag := th.DAG(t, steps)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=ended", dag.Location}})

	require.NoError(t, os.WriteFile(dag.Location, []byte("disabled: true\n"+steps), 0600))
	for _, tt := range []struct {
		name    string
		command *cobra.Command
		args    []string
	}{
		{"Start", cmd.Start(), []string{"start", dag.Location}},
		{"Enqueue", cmd.Enqueue(), []string{"enqueue", dag.Location}},
		{"StartFromRun", cmd.Start(), []string{"start", "--from-run-id=ended", dag.Name}},
		{"Retry", cmd.Retry(), []string{"retry", "--run-id=ended", dag.Name}},
	} {
		err := th.RunCommandWithError(t, tt.command, test.CmdTest{Args: tt.args})
		require.ErrorIs(t, err, ir.ErrDAGDisabled, tt.name)
	}
}

// A run removes the build env file its launcher wrote for it, so the file
// does not outlive a launcher that ends first.
func TestStartRemovesItsBuildEnvFile(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t, test.WithBuiltExecutable())
	dag := th.DAG(t, "steps:\n  - command: echo ok\n")
	env, cleanup, err := buildenv.Prepare(buildenv.NewSnapshot([]string{"KEY=value"}, false))
	require.NoError(t, err)
	t.Cleanup(func() { _ = cleanup() })

	start := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"start", "-q", dag.Location}, th.Config)...) //nolint:gosec // Test executes the repository binary.
	start.Env = append(th.ChildEnv, env...)
	output, err := start.CombinedOutput()
	require.NoError(t, err, "output: %s", output)

	_, err = os.Stat(strings.TrimPrefix(env[0], buildenv.PresolvedEnvFileKey+"="))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// A Dagu process that launches a run passes the command the run's definition
// ID, and the run is filed under it. The run's steps must not inherit it: a
// step that enqueues another DAG would file that run under this DAG's name.
func TestStartStepsDoNotInheritDefinitionID(t *testing.T) {
	th := test.SetupCommand(t)
	probe := test.ForOS(
		`printf '%s' "${DAGU_DAG_DEFINITION_ID:-none}"`,
		`if ($env:DAGU_DAG_DEFINITION_ID) { Write-Output $env:DAGU_DAG_DEFINITION_ID } else { Write-Output 'none' }`,
	)
	dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: probe
    run: %q
    output: INHERITED
`, probe))
	t.Setenv(runenv.EnvKeyDAGDefinitionID, "launched")

	th.RunCommand(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", "--run-id=probe", dag.Location},
	})

	status := readRunStatus(t, th, "launched", "probe")
	require.Equal(t, "INHERITED=none", outputVariable(t, status.Nodes[0], "INHERITED"))
}
