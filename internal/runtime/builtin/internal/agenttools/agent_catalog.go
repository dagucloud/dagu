// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// The tool bridge runs a tool DAG as a child run outside the sandbox while
// the CLI agent of the step keeps running. Until D03 (#4189) decides
// how a tool DAG reads an input that the agent sets, a tool of agent.run takes
// no input from the agent, and its child run must end within the call.

// checkAgentToolDAG refuses a tool DAG of an agent.run step when visible, the
// inputs that the entry does not fix, is not empty, when a worker got it by
// name from the coordinator, when its child run would go to a worker or wait
// after the call, or when a step of it is not a command step that runs on
// this host. local reports a local DAG of the file of the step.
func checkAgentToolDAG(ctx context.Context, dag *ir.DAG, local bool, visible []toolParam) error {
	if len(visible) > 0 {
		return fmt.Errorf("tool DAG %q: the entry does not fix the input %q, which the agent would set; a tool of agent.run takes no input from the agent until D03 (#4189) decides how a tool DAG reads one", dag.Name, visible[0].Name)
	}
	if err := checkAgentToolFile(ctx, dag, local); err != nil {
		return err
	}
	if err := checkAgentToolLocal(ctx, dag); err != nil {
		return err
	}
	if dag.Container != nil || dag.SSH != nil {
		return fmt.Errorf("tool DAG %q: it runs its steps in a container or over SSH, which a tool DAG of agent.run cannot do yet", dag.Name)
	}
	if len(dag.LocalDAGs) > 0 {
		return fmt.Errorf("tool DAG %q: its file holds more than one DAG, whose bases a call cannot pin yet; a tool DAG of agent.run must be the only DAG of its file", dag.Name)
	}
	if dag.IsAgent() {
		return fmt.Errorf("tool DAG %q: a DAG of type agent can wait for a person after the call ends, which a tool DAG of agent.run cannot do yet", dag.Name)
	}
	h := dag.HandlerOn
	steps := []*ir.Step{h.Init, h.Success, h.Failure, h.Abort, h.Exit, h.Wait}
	for i := range dag.Steps {
		steps = append(steps, &dag.Steps[i])
	}
	for len(steps) > 0 {
		step := steps[0]
		steps = steps[1:]
		switch {
		case step == nil:
		case step.Approval != nil:
			return fmt.Errorf("tool DAG %q: step %q has approval, whose child run waits after the call ends; a tool DAG of agent.run cannot have one yet", dag.Name, step.Name)
		case step.Foreach != nil:
			// The items of a foreach run its body as steps of the same run.
			for i := range step.Foreach.Steps {
				steps = append(steps, &step.Foreach.Steps[i])
			}
		case !localCommandStep(step):
			return fmt.Errorf("tool DAG %q: step %q is not a command step that runs on this host; a tool DAG of agent.run runs only such steps, which end within the call and start no other run", dag.Name, step.Name)
		}
	}
	return nil
}

// localCommandStep reports whether step runs a command as a process of this
// host, which a stop of the child run ends.
func localCommandStep(step *ir.Step) bool {
	return (step.ExecutorConfig.IsCommand() || step.ExecutorConfig.Type == "shell") &&
		step.Container == nil && step.Nodes == nil && step.SubDAG == nil && step.Parallel == nil &&
		step.HumanTask == nil && step.Router == nil
}

// checkAgentToolFile refuses, on a worker, a tool DAG found by name that has
// no file: one that the worker got from the coordinator, which sends only its
// text. It lacks the base config and the file of a local run, so its child
// run would differ from the one of a local run. A local DAG runs as the DAG
// of its file does.
func checkAgentToolFile(ctx context.Context, dag *ir.DAG, local bool) error {
	if local || runctx.GetContext(ctx).LogWriterFactory == nil || dag.Location != "" {
		return nil
	}
	return fmt.Errorf("tool DAG %q: this worker got it by name from the coordinator, without the base config and the file that a local run gives it; on a worker, put a tool DAG of agent.run in the file of its step", dag.Name)
}

// checkAgentToolLocal refuses a tool DAG whose child run would go to a worker:
// the cancellation of such a run can return before the run ends.
func checkAgentToolLocal(ctx context.Context, dag *ir.DAG) error {
	if dag.ForceLocal {
		return nil
	}
	distributed := runctx.GetContext(ctx).DefaultExecMode == config.ExecutionModeDistributed
	packaged := strings.TrimSpace(dag.SourceFile) == "" && executor.HasDAGFileDependencies(dag)
	if len(dag.WorkerSelector) > 0 || distributed || packaged {
		return fmt.Errorf("tool DAG %q: its child run would go to a worker, which a tool DAG of agent.run cannot do yet; set worker_selector: local", dag.Name)
	}
	return nil
}
