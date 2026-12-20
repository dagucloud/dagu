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

// BuildTask namespaces a run onto a task. It stores nothing, omits history, and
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
	return &a2a.Artifact{
		ID:    outputsArtifactID,
		Name:  outputsArtifactID,
		Parts: a2a.ContentParts{outputsPart(run.DAG, results, textOutput)},
	}, ""
}

// outputsPart is a text part holding the result of textOutput when the DAG
// stored with the run publishes that string output alone, as publication
// requires of the current DAG, and a data part holding every result otherwise.
func outputsPart(dag *ir.DAG, results map[string]json.RawMessage, textOutput string) *a2a.Part {
	if len(dag.Outputs) == 1 && ir.IsStringDAGOutput(dag, textOutput) {
		// JSON null decodes to a nil pointer, so only a string becomes text.
		var text *string
		if json.Unmarshal(results[textOutput], &text) == nil && text != nil {
			part := a2a.NewTextPart(*text)
			part.MediaType = "text/plain"
			return part
		}
	}
	part := a2a.NewDataPart(results)
	part.MediaType = "application/json"
	return part
}
