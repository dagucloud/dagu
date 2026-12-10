// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// IsPotentiallyReusableBuildStep reports whether a producer can reuse a path
// output without executing again. Its attempt-only outputs are unavailable.
func IsPotentiallyReusableBuildStep(dag *DAG, step Step) bool {
	if dag == nil || dag.Type != TypeBuild || step.ID == "" || len(step.Outputs) != 1 || step.Outputs[0].Path == "" {
		return false
	}
	if step.Output != "" || len(step.StructuredOutput) > 0 || step.StdoutOutputs != nil {
		return false
	}
	if step.HumanTask != nil || step.Approval != nil || step.RepeatPolicy.RepeatMode != "" ||
		step.Parallel != nil || step.Foreach != nil || step.SubDAG != nil {
		return false
	}
	if dag.Container != nil || step.Container != nil {
		return false
	}
	executorType := step.ExecutorConfig.Type
	return executorType == "" || executorType == "command" || executorType == "shell"
}
