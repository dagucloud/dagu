// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const outputsArtifactID = "outputs"

// taskState maps a run status to the task state of RFC 023.
func taskState(status ir.Status) (a2a.TaskState, string) {
	switch status {
	case ir.Succeeded, ir.PartiallySucceeded:
		return a2a.TaskStateCompleted, ""
	case ir.Failed:
		return a2a.TaskStateFailed, "The run failed. Operators can read the details in Dagu."
	case ir.Aborted:
		return a2a.TaskStateCanceled, "The run was canceled."
	case ir.Rejected:
		return a2a.TaskStateRejected, "The run was rejected."
	case ir.Waiting:
		return a2a.TaskStateWorking, "The run waits for a person in Dagu."
	case ir.Running:
		return a2a.TaskStateWorking, ""
	case ir.NotStarted, ir.Queued:
		return a2a.TaskStateSubmitted, ""
	}
	return a2a.TaskStateWorking, ""
}

// BuildTask projects a run onto a task. It stores nothing, omits history, and
// exposes only the DAG's declared outputs of a successful run.
func BuildTask(run *Run, textOutput string) *a2a.Task {
	state, text := taskState(run.Status.Status)
	task := &a2a.Task{
		ID:        a2a.TaskID(run.Status.DAGRunID),
		ContextID: run.Status.A2AContextID,
		Status:    a2a.TaskStatus{State: state},
	}
	if task.ContextID == "" {
		task.ContextID = run.Status.DAGRunID
	}
	if state == a2a.TaskStateCompleted {
		artifact, note := outputsArtifact(run, textOutput)
		if artifact != nil {
			task.Artifacts = []*a2a.Artifact{artifact}
		}
		text = note
	}
	if text != "" {
		task.Status.Message = a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(text))
	}
	return task
}

func outputsArtifact(run *Run, textOutput string) (*a2a.Artifact, string) {
	results := ir.ProjectDAGOutputs(run.DAG, run.Status)
	if len(results) == 0 {
		return nil, ""
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		return nil, "The outputs could not be encoded and were omitted."
	}
	limit := run.DAG.MaxOutputSize
	if limit <= 0 {
		limit = ir.DefaultMaxOutputSize
	}
	if len(encoded) > limit {
		return nil, "The outputs exceed the DAG's max_output_size and were omitted."
	}
	// Only a DAG whose single declared output is textOutput projects as text;
	// a run saved with more outputs keeps the JSON artifact.
	_, declared := run.DAG.Outputs[textOutput]
	if raw, ok := results[textOutput]; ok && textOutput != "" && declared && len(run.DAG.Outputs) == 1 {
		// A pointer tells JSON null, which stays in the JSON artifact, from "".
		var text *string
		if json.Unmarshal(raw, &text) == nil && text != nil {
			part := a2a.NewTextPart(*text)
			part.MediaType = "text/plain"
			return &a2a.Artifact{
				ID:    outputsArtifactID,
				Name:  outputsArtifactID,
				Parts: a2a.ContentParts{part},
			}, ""
		}
	}
	part := a2a.NewDataPart(results)
	part.MediaType = "application/json"
	return &a2a.Artifact{
		ID:    outputsArtifactID,
		Name:  outputsArtifactID,
		Parts: a2a.ContentParts{part},
	}, ""
}
