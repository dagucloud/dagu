// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package transform

import (
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// RetryNodes restores attempt state using the DAG definition's step configuration.
func RetryNodes(dag *ir.DAG, previous []*ir.Node) ([]*runtime.Node, error) {
	steps := make(map[string]ir.Step, len(dag.Steps))
	for _, step := range dag.Steps {
		steps[step.Name] = step
	}

	nodes := make([]*runtime.Node, 0, len(previous))
	for _, node := range previous {
		if node == nil {
			continue
		}
		step, ok := steps[node.Step.Name]
		if !ok {
			return nil, fmt.Errorf("%w: %s", runtime.ErrMissingNode, node.Step.Name)
		}
		// Carry the persisted human-task snapshot; the retry plan decides
		// whether the task keeps it.
		if step.HumanTask != nil && node.Step.HumanTask != nil {
			step.HumanTask = node.Step.HumanTask
		}
		nodes = append(nodes, ToNodeWithStep(node, step))
	}
	return nodes, nil
}

// ToNode converts a persistence Node back to a runtime Node
func ToNode(n *ir.Node) *runtime.Node {
	return ToNodeWithStep(n, n.Step)
}

// ToNodeWithStep converts a persistence Node back to a runtime Node using the
// supplied step definition.
func ToNodeWithStep(n *ir.Node, step ir.Step) *runtime.Node {
	startedAt, _ := stringutil.ParseTime(n.StartedAt)
	finishedAt, _ := stringutil.ParseTime(n.FinishedAt)
	retriedAt, _ := stringutil.ParseTime(n.RetriedAt)
	children := make([]runtime.SubDAGRun, len(n.SubRuns))
	for i, r := range n.SubRuns {
		children[i] = runtime.SubDAGRun(r)
	}
	childrenRepeated := make([]runtime.SubDAGRun, len(n.SubRunsRepeated))
	for i, r := range n.SubRunsRepeated {
		childrenRepeated[i] = runtime.SubDAGRun(r)
	}
	var err error
	if n.Error != "" {
		err = errors.New(n.Error)
		if n.Unsettled {
			err = executor.Unsettled(err)
		}
	}
	return runtime.NewNode(step, runtime.NodeState{
		Status:                 n.Status,
		Stdout:                 n.Stdout,
		Stderr:                 n.Stderr,
		WorkingDir:             n.WorkingDir,
		StartedAt:              startedAt,
		FinishedAt:             finishedAt,
		RetriedAt:              retriedAt,
		RetryCount:             n.RetryCount,
		Hold:                   n.Hold,
		DoneCount:              n.DoneCount,
		Repeated:               n.Repeated,
		Continuous:             n.Continuous,
		SkippedByRetry:         n.SkippedByRetry,
		SkippedByNodeList:      n.SkippedByNodeList,
		NotRoutedBy:            slices.Clone(n.NotRoutedBy),
		RetryNodeRunsDir:       n.RetryNodeRunsDir,
		RetryNodeNamesOnly:     n.RetryNodeNamesOnly,
		Error:                  err,
		Unsettled:              n.Unsettled,
		ContinueOnMatched:      n.ContinueOnMatched,
		PreconditionResults:    slices.Clone(n.PreconditionResults),
		StatusDetails:          append([]ir.NodeStatusDetail(nil), n.StatusDetails...),
		Build:                  n.Build,
		SubRuns:                children,
		SubRunsRepeated:        childrenRepeated,
		OutputVariables:        n.OutputVariables,
		OutputValue:            n.OutputValue,
		OutputsValue:           n.OutputsValue,
		StepOutputsValue:       n.StepOutputsValue,
		MaskedOutputs:          n.MaskedOutputs.Clone(),
		HumanTaskInput:         append([]byte(nil), n.HumanTaskInput...),
		AgentState:             append([]byte(nil), n.AgentState...),
		HumanTaskCompletedBy:   n.HumanTaskCompletedBy,
		HumanTaskCompletedByID: n.HumanTaskCompletedByID,
		ChatMessages:           n.ChatMessages,
		ToolDefinitions:        n.ToolDefinitions,
		SkillDefinitions:       n.SkillDefinitions,
		AgentSession:           ir.CloneAgentSession(n.AgentSession),
		ModelUsage:             ir.CloneStepModelUsage(n.ModelUsage),
		Connection:             n.Connection.Clone(),
		Identities:             slices.Clone(n.Identities),
		ConnectionCause:        slices.Clone(n.ConnectionCause),
		MCPConnections:         slices.Clone(n.MCPConnections),
		MCPCalls:               n.MCPCalls,
		MCPRefused:             n.MCPRefused,
		Sandbox:                n.Sandbox.Clone(),
		ApprovalInputs:         n.ApprovalInputs,
		ApprovedAt:             n.ApprovedAt,
		ApprovedBy:             n.ApprovedBy,
		ApprovedByID:           n.ApprovedByID,
		RejectedAt:             n.RejectedAt,
		RejectedBy:             n.RejectedBy,
		RejectedByID:           n.RejectedByID,
		RejectionReason:        n.RejectionReason,
		ApprovalIteration:      n.ApprovalIteration,
		PushBackInputs:         n.PushBackInputs,
		PushBackHistory:        dagrun.ClonePushBackHistory(n.PushBackHistory),
		PushBackPreviousStdout: n.PushBackPreviousStdout,
		ReplacedSubRuns:        n.ReplacedSubRuns,
		Chat:                   n.Chat.Clone(),
	})
}

// newNode converts a single runtime NodeData to a persistence Node
func newNode(node runtime.NodeData) *ir.Node {
	children := make([]ir.SubDAGRun, len(node.State.SubRuns))
	for i, child := range node.State.SubRuns {
		children[i] = ir.SubDAGRun(child)
	}
	var errText string
	if node.State.Error != nil {
		errText = node.State.Error.Error()
	}
	childrenRepeated := make([]ir.SubDAGRun, len(node.State.SubRunsRepeated))
	for i, child := range node.State.SubRunsRepeated {
		childrenRepeated[i] = ir.SubDAGRun(child)
	}
	return &ir.Node{
		Step:                   node.Step,
		PreconditionResults:    slices.Clone(node.State.PreconditionResults),
		Stdout:                 node.State.Stdout,
		Stderr:                 node.State.Stderr,
		StdoutStart:            node.State.StdoutStart,
		StderrStart:            node.State.StderrStart,
		WorkingDir:             node.State.WorkingDir,
		StartedAt:              stringutil.FormatTime(node.State.StartedAt),
		FinishedAt:             stringutil.FormatTime(node.State.FinishedAt),
		Status:                 node.State.Status,
		RetriedAt:              stringutil.FormatTime(node.State.RetriedAt),
		RetryCount:             node.State.RetryCount,
		Epoch:                  node.State.Epoch,
		RetryQueued:            node.State.RetryQueued,
		Hold:                   node.State.Hold,
		DoneCount:              node.State.DoneCount,
		Repeated:               node.State.Repeated,
		Continuous:             node.State.Continuous,
		SkippedByRetry:         node.State.SkippedByRetry,
		SkippedByNodeList:      node.State.SkippedByNodeList,
		NotRoutedBy:            slices.Clone(node.State.NotRoutedBy),
		RetryNodeRunsDir:       node.State.RetryNodeRunsDir,
		RetryNodeNamesOnly:     node.State.RetryNodeNamesOnly,
		Error:                  errText,
		Unsettled:              node.State.Unsettled || executor.IsUnsettled(node.State.Error),
		ContinueOnMatched:      node.State.ContinueOnMatched,
		StatusDetails:          append([]ir.NodeStatusDetail(nil), node.State.StatusDetails...),
		ToolProgress:           slices.Clone(node.State.ToolProgress),
		WaitingFor:             node.State.WaitingFor,
		Build:                  node.State.Build,
		SubRuns:                children,
		SubRunsRepeated:        childrenRepeated,
		OutputVariables:        node.State.OutputVariables,
		OutputValue:            node.State.OutputValue,
		OutputsValue:           node.State.OutputsValue,
		StepOutputsValue:       node.State.StepOutputsValue,
		MaskedOutputs:          node.State.MaskedOutputs.Clone(),
		HumanTaskInput:         append([]byte(nil), node.State.HumanTaskInput...),
		AgentState:             append([]byte(nil), node.State.AgentState...),
		HumanTaskCompletedBy:   node.State.HumanTaskCompletedBy,
		HumanTaskCompletedByID: node.State.HumanTaskCompletedByID,
		ChatMessages:           statusChatMessages(node),
		ToolDefinitions:        node.State.ToolDefinitions,
		SkillDefinitions:       node.State.SkillDefinitions,
		AgentSession:           ir.CloneAgentSession(node.State.AgentSession),
		ModelUsage:             ir.CloneStepModelUsage(node.State.ModelUsage),
		Connection:             node.State.Connection.Clone(),
		Identities:             slices.Clone(node.State.Identities),
		ConnectionCause:        slices.Clone(node.State.ConnectionCause),
		MCPConnections:         slices.Clone(node.State.MCPConnections),
		MCPCalls:               node.State.MCPCalls,
		MCPRefused:             node.State.MCPRefused,
		Sandbox:                node.State.Sandbox.Clone(),
		ApprovalInputs:         node.State.ApprovalInputs,
		ApprovedAt:             node.State.ApprovedAt,
		ApprovedBy:             node.State.ApprovedBy,
		ApprovedByID:           node.State.ApprovedByID,
		RejectedAt:             node.State.RejectedAt,
		RejectedBy:             node.State.RejectedBy,
		RejectedByID:           node.State.RejectedByID,
		RejectionReason:        node.State.RejectionReason,
		ApprovalIteration:      node.State.ApprovalIteration,
		PushBackInputs:         node.State.PushBackInputs,
		PushBackHistory:        dagrun.ClonePushBackHistory(node.State.PushBackHistory),
		PushBackPreviousStdout: node.State.PushBackPreviousStdout,
		ReplacedSubRuns:        node.State.ReplacedSubRuns,
		Chat:                   node.State.Chat.Clone(),
	}
}

// statusChatMessages returns the messages that a status record of node holds.
// A step that talks with a person leaves it out of its records, since it
// grows with every turn: the run's messages store keeps it, and a run on a
// worker sends it with the status that it pushes.
func statusChatMessages(node runtime.NodeData) []ir.LLMMessage {
	if node.Step.TalksWithPerson() {
		return nil
	}
	return node.State.ChatMessages
}
