// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// MockExecutorType is a test executor type that simulates a successful chat step.
const MockExecutorType = "mock-chat"

// MockEmptyExecutorType is a test executor type that returns no messages.
const MockEmptyExecutorType = "mock-empty-chat"

// MockAskPrompt is the prompt on which a turn of MockExecutor asks the
// person a question.
const MockAskPrompt = "ask"

// MockFailPrompt is the prompt on which a turn of MockExecutor fails and
// leaves its chat waiting.
const MockFailPrompt = "fail"

// MockSlowPrompt is the prompt on which a turn of MockExecutor runs until its
// context ends, and then fails and leaves its chat waiting.
const MockSlowPrompt = "slow"

// MockExecutor is a mock implementation for testing chat message flow. Its
// turn asks "test message", or the message of a chat step's turn, and answers
// "test response" after the messages it continues. A turn on MockAskPrompt
// asks the person a question.
type MockExecutor struct {
	stdout  io.Writer
	stderr  io.Writer
	context []ir.LLMMessage
	prompt  string
}

var _ executor.Executor = (*MockExecutor)(nil)
var _ executor.ChatMessageHandler = (*MockExecutor)(nil)
var _ executor.ChatTurnAware = (*MockExecutor)(nil)
var _ executor.QuestionAsker = (*MockExecutor)(nil)

// NewMockExecutor creates a new mock chat executor.
func NewMockExecutor(_ context.Context, _ ir.Step) (executor.Executor, error) {
	return &MockExecutor{stdout: os.Stdout, stderr: os.Stderr, prompt: "test message"}, nil
}

func (m *MockExecutor) SetStdout(out io.Writer) { m.stdout = out }
func (m *MockExecutor) SetStderr(out io.Writer) { m.stderr = out }
func (m *MockExecutor) Kill(_ os.Signal) error  { return nil }
func (m *MockExecutor) Run(ctx context.Context) error {
	if m.prompt == MockSlowPrompt {
		<-ctx.Done()
		return executor.ChatWaits(ctx.Err())
	}
	if m.prompt == MockFailPrompt {
		return executor.ChatWaits(errors.New("the agent failed"))
	}
	_, _ = m.stdout.Write([]byte("mock chat response\n"))
	return nil
}
func (m *MockExecutor) SetContext(msgs []ir.LLMMessage) { m.context = msgs }
func (m *MockExecutor) SetChatMessage(message ir.ChatMessage) {
	m.prompt = message.Content
}
func (m *MockExecutor) AskedQuestion() bool { return m.prompt == MockAskPrompt }
func (m *MockExecutor) GetMessages() []ir.LLMMessage {
	return append(slices.Clone(m.context),
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: m.prompt},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "test response"},
	)
}

// MockEmptyExecutor is a mock implementation that returns no messages.
type MockEmptyExecutor struct{}

var _ executor.Executor = (*MockEmptyExecutor)(nil)
var _ executor.ChatMessageHandler = (*MockEmptyExecutor)(nil)

// NewMockEmptyExecutor creates a mock chat executor that returns no messages.
func NewMockEmptyExecutor(_ context.Context, _ ir.Step) (executor.Executor, error) {
	return &MockEmptyExecutor{}, nil
}

func (m *MockEmptyExecutor) SetStdout(_ io.Writer)  {}
func (m *MockEmptyExecutor) SetStderr(_ io.Writer)  {}
func (m *MockEmptyExecutor) Kill(_ os.Signal) error { return nil }
func (m *MockEmptyExecutor) Run(_ context.Context) error {
	return nil
}
func (m *MockEmptyExecutor) SetContext(_ []ir.LLMMessage) {}
func (m *MockEmptyExecutor) GetMessages() []ir.LLMMessage { return nil }

// RegisterMockExecutors registers mock executors for testing.
func RegisterMockExecutors() {
	executor.RegisterExecutor(MockExecutorType, NewMockExecutor, nil, registry.ExecutorCapabilities{LLM: true, Messages: true})
	executor.RegisterExecutor(MockEmptyExecutorType, NewMockEmptyExecutor, nil, registry.ExecutorCapabilities{LLM: true, Messages: true})
}
