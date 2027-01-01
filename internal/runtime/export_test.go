// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// SetupChatMessages exports setupChatMessages for testing.
func (r *Runner) SetupChatMessages(ctx context.Context, node *Node) {
	r.setupChatMessages(ctx, node)
}

// SetupPushBackConversation exports setupPushBackConversation for testing.
func (r *Runner) SetupPushBackConversation(ctx context.Context, node *Node) error {
	return r.setupPushBackConversation(ctx, node)
}

// CheckDryRunStep exposes checkDryRunStep for testing.
func CheckDryRunStep(ctx context.Context, step ir.Step) error {
	return checkDryRunStep(ctx, step)
}

// DryRunChecksFor exposes dryRunChecksFor for testing.
func DryRunChecksFor(step string, err error) []DryRunCheck {
	return dryRunChecksFor(step, err)
}

// SortDryRunChecks exposes sortDryRunChecks for testing.
func SortDryRunChecks(stepOrder []string, checks []DryRunCheck) {
	sortDryRunChecks(stepOrder, checks)
}

// StepSupportsChatMessages exposes stepSupportsChatMessages for testing.
func StepSupportsChatMessages(step ir.Step) bool {
	return stepSupportsChatMessages(step)
}

// AppendShellCommandFlag exposes appendShellCommandFlag for testing.
func AppendShellCommandFlag(shell string, args []string) []string {
	return appendShellCommandFlag(shell, args)
}

// CloseStdoutFile closes the stdout log of the step early for testing, so that
// the step cannot save it when it ends.
func (n *Node) CloseStdoutFile() error {
	return n.outputs.stdoutFile.Close()
}

// SetChat sets the chat state of a chat step for testing.
func (n *Node) SetChat(chat *ir.NodeChat) {
	n.Data.mu.Lock()
	defer n.Data.mu.Unlock()
	n.inner.State.Chat = chat
}

// SetApprovalIteration sets the approval iteration count for testing.
func (n *Node) SetApprovalIteration(iteration int) {
	n.Data.mu.Lock()
	defer n.Data.mu.Unlock()
	n.inner.State.ApprovalIteration = iteration
}

// SetPushBackInputs sets the latest push-back inputs for testing.
func (n *Node) SetPushBackInputs(inputs map[string]string) {
	n.Data.mu.Lock()
	defer n.Data.mu.Unlock()
	n.inner.State.PushBackInputs = maps.Clone(inputs)
}

// SetPushBackHistory sets push-back history for testing.
func (n *Node) SetPushBackHistory(history []ir.PushBackEntry) {
	n.Data.mu.Lock()
	defer n.Data.mu.Unlock()
	n.inner.State.PushBackHistory = dagrun.ClonePushBackHistory(history)
}

// SetPushBackPreviousStdout sets the previous stdout log path for testing.
func (n *Node) SetPushBackPreviousStdout(path string) {
	n.Data.mu.Lock()
	defer n.Data.mu.Unlock()
	n.inner.State.PushBackPreviousStdout = path
}

// ChildRunSummary exports childRunSummary for testing.
func ChildRunSummary(ctx context.Context, childRunID string, outputsReported bool) string {
	return childRunSummary(ctx, childRunID, outputsReported)
}

// ExecuteWithProgress runs a step as the runner does, and reports live
// executor side-channel updates to onProgress.
func (e *StepExecutor) ExecuteWithProgress(ctx context.Context, node *Node, onSetup, onProgress func()) error {
	var setup []func()
	if onSetup != nil {
		setup = append(setup, onSetup)
	}
	return e.execute(ctx, node, setup, onProgress, waitHooks{report: onProgress})
}

// WaitForConditions waits for the wait_for of the node's step in a run whose
// steps end with run.
func WaitForConditions(ctx context.Context, node *Node, run context.Context) error {
	return waitForConditions(ctx, node, waitHooks{run: run, report: func() {}})
}

// SetWaitCheckInterval sets waitCheckInterval until the test ends. A
// test that calls it does not run in parallel.
func SetWaitCheckInterval(t testing.TB, interval time.Duration) {
	previous := waitCheckInterval
	waitCheckInterval = interval
	t.Cleanup(func() { waitCheckInterval = previous })
}

// SetLiveModelUsageInterval sets liveModelUsageInterval until the test ends.
func SetLiveModelUsageInterval(t testing.TB, interval time.Duration) {
	previous := liveModelUsageInterval
	liveModelUsageInterval = interval
	t.Cleanup(func() { liveModelUsageInterval = previous })
}

// SetOutputValue sets the output of the step, and its variable if the step
// names one, for testing.
func (n *Node) SetOutputValue(value *string) {
	if name := n.Step().Output; name != "" {
		n.Data.setVariable(name, *value)
	}
	n.Data.mu.Lock()
	defer n.Data.mu.Unlock()
	n.inner.State.OutputValue = value
}
