// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// The tool bridge runs a tool DAG while the CLI agent of the step, an
// untrusted process, can still change the work directory of its run. Until
// D03 settles how a tool DAG may read the inputs that the agent sets, a tool
// DAG of an agent.run step is refused when one of these inputs could steer
// what a trusted child run opens or where it runs, or when its child run could
// outlive the call.

// checkAgentToolDAG refuses a tool DAG of an agent.run step that reads an input
// of params, which the agent sets, in an env value, a working directory, the
// artifact directory or a stdin, stdout or stderr path; that has a human task,
// or a step that runs another DAG or runs on nodes; or that would run on a
// worker.
func checkAgentToolDAG(ctx context.Context, dag *ir.DAG, params []toolParam) error {
	if err := checkAgentToolLocal(ctx, dag); err != nil {
		return err
	}
	inputs := map[string]bool{runenv.EnvKeyDAGParamsJSON: true, runenv.EnvKeyDAGParamsJSONCompat: true}
	for _, p := range params {
		inputs[p.Name] = true
	}
	raw, err := rawDAG(ctx, dag)
	if err != nil {
		return err
	}
	fields := []struct{ field, text string }{{"working_dir", raw.WorkingDir}}
	if raw.Artifacts != nil {
		fields = append(fields, struct{ field, text string }{"artifacts.dir", raw.Artifacts.Dir})
	}
	for _, entry := range raw.Env {
		fields = append(fields, struct{ field, text string }{"env", entry})
	}
	if err := refuseAgentInputs(dag, "", fields, inputs); err != nil {
		return err
	}

	h := dag.HandlerOn
	steps := []*ir.Step{h.Init, h.Success, h.Failure, h.Abort, h.Exit, h.Wait}
	for i := range dag.Steps {
		steps = append(steps, &dag.Steps[i])
	}
	for len(steps) > 0 {
		step := steps[0]
		steps = steps[1:]
		if step == nil {
			continue
		}
		switch {
		case step.HumanTask != nil:
			return fmt.Errorf("tool DAG %q: step %q is a human task, whose child run can wait after the call ends; a tool DAG of agent.run cannot have one yet", dag.Name, step.Name)
		case step.SubDAG != nil || step.Parallel != nil:
			return fmt.Errorf("tool DAG %q: step %q runs another DAG, which a tool DAG of agent.run cannot do yet", dag.Name, step.Name)
		case step.Nodes != nil || step.ExecutorConfig.Type == ir.ExecutorTypeNodes:
			return fmt.Errorf("tool DAG %q: step %q runs on nodes, which a tool DAG of agent.run cannot do yet", dag.Name, step.Name)
		}
		fields := []struct{ field, text string }{
			{"working_dir", step.Dir}, {"stdin", step.Stdin}, {"stdout", step.Stdout}, {"stderr", step.Stderr},
		}
		for _, entry := range step.Env {
			fields = append(fields, struct{ field, text string }{"env", entry})
		}
		if err := refuseAgentInputs(dag, step.Name, fields, inputs); err != nil {
			return err
		}
		if step.Foreach != nil {
			for i := range step.Foreach.Steps {
				steps = append(steps, &step.Foreach.Steps[i])
			}
		}
	}
	return nil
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

// refuseAgentInputs returns an error for the first field whose text reads an
// input that the agent sets, in any form that Dagu or a shell expands.
func refuseAgentInputs(dag *ir.DAG, step string, fields []struct{ field, text string }, inputs map[string]bool) error {
	for _, f := range fields {
		ref, _, found := modelRef(f.text, inputs, true)
		if !found {
			continue
		}
		if strings.HasPrefix(ref, "${") && strings.Contains(f.text, ref+"}") {
			ref += "}"
		}
		where := "the field " + f.field
		if step != "" {
			where = fmt.Sprintf("the field %s of step %q", f.field, step)
		}
		return fmt.Errorf("tool DAG %q: %s refers to %s, an input that the agent sets; a tool DAG of agent.run reads such an input only in a command", dag.Name, where, ref)
	}
	return nil
}
