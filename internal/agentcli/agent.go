// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Driver runs the CLI as the agent of an agent.run step (Spec 091): it
// builds the command of an attempt and reads what the CLI wrote.
type Driver struct {
	// Preflight, when set, fails an attempt before its CLI starts. It checks
	// the host that runs the step.
	Preflight func() error
	// EmptyWorkDir runs the CLI in an empty folder of the attempt, which the
	// isolation of the step makes in the work directory of the run.
	EmptyWorkDir bool
	// Command returns the command of the CLI for one attempt.
	Command func(in Input) Command
	// Parse reads stdout, all that the CLI wrote there before it exited
	// with exitCode.
	Parse func(stdout io.Reader, exitCode int) (Transcript, error)
	// Watch reads a line of the stdout of the running CLI. For a line that
	// reports the connection of the CLI to its MCP servers, it returns
	// whether the CLI connected each server, by name, and true. It is nil
	// for a CLI that reports nothing of its MCP servers while it runs.
	Watch func(line []byte) (connected map[string]bool, ok bool)
	// BuiltinTools are the built-in tools of the CLI that tools.builtin of a
	// step turns on (Spec 091 "Built-in tools").
	BuiltinTools []string
	// Skills is how the CLI gets the skills of a step.
	Skills SkillDelivery
	// SchemaFile gives Command the output_schema of a step as a file, not as
	// one line of JSON.
	SchemaFile bool
	// TurnRequest, when set, reports whether a model request of the CLI with
	// body asks the model for a turn. It is set for a CLI with no limit of
	// turns of its own: the relay of the attempt then enforces
	// max_tool_iterations.
	TurnRequest func(body []byte) bool
	// BridgeMissed tells why the CLI of an attempt with transcript t did not
	// reach the tool bridge, or returns "" when it reached it. reached
	// reports whether the bridge got a request with the secret of the
	// attempt.
	BridgeMissed func(t Transcript, reached bool) string
	// GatewayMissed tells the same of the MCP gateway of the step. It is nil
	// for a CLI that agent.run gives no MCP gateway.
	GatewayMissed func(t Transcript, reached bool) string
	// ToolCalls returns the tool calls of a successful attempt with
	// transcript t. calls are the calls that the loopback MCP servers of the
	// attempt admitted, in their order.
	ToolCalls func(t Transcript, calls []Call) []string
}

// Input is what the command of one attempt of an agent.run step needs.
type Input struct {
	// Attempt holds the options and the arguments of the attempt, with
	// those of the model adapter.
	Attempt Attempt
	// ConfigDir is the empty config directory of the attempt that the model
	// adapter made.
	ConfigDir string
	// WorkDir is the empty working directory of the attempt, or "" for a
	// driver without EmptyWorkDir or a step without isolation.
	WorkDir string
	Prompt  string
	Model   string
	// Effort is empty when the step has no key effort.
	Effort string
	// System is the text of the key system with the list of the skills that
	// the tool bridge serves. It is empty when the step has neither.
	System string
	// Tools holds the tool keys of the step, or is nil when it has none.
	Tools *ir.AgentCLIConfig
	// Servers are the loopback MCP servers of the attempt, the bridge before
	// the gateway, and MCP what Deliver returned for them.
	Servers []Server
	MCP     Delivery
	// AgentDir is the agent directory of the skills that SkillFiles mounted,
	// or "" when the step has none.
	AgentDir string
	// MaxTurns is nil when the step has no key max_tool_iterations.
	MaxTurns *int
	// SchemaJSON is the output_schema of the step as one line of JSON, and
	// SchemaFile a file that holds it, which only a driver with SchemaFile
	// gets. Each is empty when the step has no output_schema.
	SchemaJSON string
	SchemaFile string
}

// Command is the command of the CLI of one attempt.
type Command struct {
	Args []string
	// Env holds the variables that the environment of the CLI gets after
	// those of the model adapter, each in place of any of the same name.
	Env []string
	// Stdin is the stdin of the CLI, or nil for none.
	Stdin io.Reader
	// Dir is the working directory of the CLI, or "" for that of the step.
	Dir string
}

// Transcript is what an attempt takes from the stdout of its CLI.
type Transcript struct {
	// Text is the text of the final answer, or "" for none.
	Text string
	// Structured is the typed result of a step with output_schema, as the
	// CLI wrote it.
	Structured json.RawMessage
	// Calls are the tool calls that the stdout lists, in order, as
	// ToolCalls reads them.
	Calls []string
	// Connected tells, by name, whether the CLI reported each MCP server as
	// connected when it started. It is nil when the CLI reported none.
	Connected map[string]bool
	// Outcome is the class of the attempt.
	Outcome Outcome
	// Usage is the token usage that the CLI reported, with no provider and
	// no model, or nil when it reported none.
	Usage *ir.ModelUsage
}

// Outcome is the class of one attempt.
type Outcome struct {
	Kind ir.AgentFailureKind
	// Reason is a short key such as max_tool_iterations or no_result.
	Reason string
	// Detail is a short text for the error, without the answer of the
	// agent.
	Detail string
}

// Call is a tool call that a loopback MCP server of an attempt admitted.
type Call struct {
	// Server is the name of the server, such as BridgeServer.
	Server string
	Tool   string
}

// SkillDelivery is how the CLI gets the skills of a step: SkillFiles or
// SkillTools.
type SkillDelivery interface {
	skillDelivery()
}

// SkillFiles mounts the folder of each skill of the step at Dir/<name> in
// the agent directory of the attempt, which Input.AgentDir names.
type SkillFiles struct {
	Dir string
}

// SkillTools serves the skills of the step through the tools load_skill and
// read_skill_file of the tool bridge, and the system text lists them.
type SkillTools struct{}

func (SkillFiles) skillDelivery() {}
func (SkillTools) skillDelivery() {}

// maxStreamLine is the longest line of the stdout of a CLI that a driver
// reads. A longer line is dropped up to its line end, so a CLI that writes
// no line end cannot fill the memory of the process.
const maxStreamLine = 64 << 20

// eachLine calls read with each line of r, without its line end, and calls
// drop for a line over maxStreamLine, which it skips. read must not keep the
// line.
func eachLine(r io.Reader, read func(line []byte), drop func()) error {
	reader := bufio.NewReader(r)
	var line []byte
	skipping := false
	for {
		chunk, err := reader.ReadSlice('\n')
		if !skipping {
			if len(line)+len(chunk) > maxStreamLine {
				line, skipping = nil, true
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if skipping {
			drop()
		} else {
			read(bytes.TrimSuffix(line, []byte("\n")))
		}
		line, skipping = line[:0], false
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
