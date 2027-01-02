// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Agent is what the engine of agent.run runs for one attempt: the command
// of the CLI and the reading of what the CLI wrote. *Driver and TextAgent
// implement it.
type Agent interface {
	// Command returns the command of the CLI for one attempt.
	Command(in Input) (Command, error)
	// Parse reads stdout, all that the CLI wrote there before it exited with
	// exitCode.
	Parse(stdout io.Reader, exitCode int) (Transcript, error)
}

// Driver runs the CLI as the agent of an agent.run step (Spec 091): it
// builds the command of an attempt and reads the stream of the CLI. A
// capability that the CLI lacks is nil, and a step that needs it fails when
// Dagu loads the DAG.
type Driver struct {
	// Preflight, when set, fails an attempt on the host before its CLI
	// starts. It checks the host that runs the step.
	Preflight func() error
	// SystemDir is the folder of a Linux system from which the CLI loads
	// settings, rules, hooks or skills that no argument removes, or "". A
	// CLI in a sandbox finds the folder empty (Spec 117, "Agents").
	SystemDir string
	// Build and Read are Command and Parse of the driver.
	Build func(in Input) (Command, error)
	Read  func(stdout io.Reader, exitCode int) (Transcript, error)
	// Watch reads a line of the stdout of the running CLI. For a line that
	// reports the connection of the CLI to its MCP servers, it returns
	// whether the CLI connected each server, by name, and true. It is nil
	// for a CLI that reports nothing of its MCP servers while it runs.
	Watch func(line []byte) (connected map[string]bool, ok bool)
	// Activities returns the reader of what the agent of one attempt says and
	// does in the stream that Build asks for, as Live.Activities does. It is
	// nil for a CLI whose work Dagu does not show while it runs.
	Activities func() func(line []byte) []Activity
	// System reports that the CLI takes the key system as Input.System. A
	// CLI without it takes no system text.
	System bool
	// SignIn runs an attempt without a model connection on the sign-in that
	// the CLI has on the host. It is nil for a CLI whose attempts need a
	// connection.
	SignIn *HostSignIn
	// Tools turns the built-in tools of the CLI on one by one. It is nil
	// for a CLI that cannot turn its own tools off: the CLI keeps them, and
	// a step cannot choose them.
	Tools *ToolControl
	// Skills is how the CLI gets the skills of a step: SkillFiles or
	// SkillTools.
	Skills SkillDelivery
	// Schema reports that the CLI takes the output_schema of a step as
	// Input.SchemaJSON and returns a typed result.
	Schema bool
	// Turns keeps max_tool_iterations.
	Turns Turns
	// BridgeMissed tells why the CLI of an attempt with transcript t did not
	// reach the tool bridge, or returns "" when it reached it. reached
	// reports whether the bridge got a request with the secret of the
	// attempt. It is set for a CLI with MCP.
	BridgeMissed func(t Transcript, reached bool) string
	// GatewayMissed tells the same of the MCP gateway of the step. It is nil
	// for a CLI that agent.run gives no MCP gateway.
	GatewayMissed func(t Transcript, reached bool) string
	// ToolCalls returns the tool calls of a successful attempt with
	// transcript t. calls are the calls that the loopback MCP servers of the
	// attempt admitted, in their order.
	ToolCalls func(t Transcript, calls []Call) []string
}

// Command implements Agent. The CLI gets the stdin of the step after the
// prompt, a blank line apart.
func (d *Driver) Command(in Input) (Command, error) {
	in.Prompt, in.Stdin = FoldScript(in.Prompt, in.Stdin), ""
	return d.Build(in)
}

// bridgeUnreached is the BridgeMissed of a CLI that connects to its MCP
// servers before its first model request and runs on, telling nothing,
// without one that it cannot reach, so the bridge decides whatever the
// outcome: the attempt missed it when it got no request with the secret of
// the attempt.
func bridgeUnreached(_ Transcript, reached bool) string {
	return unreached("tool bridge", reached)
}

// gatewayUnreached is the GatewayMissed of such a CLI, which the MCP gateway
// decides as the bridge decides bridgeUnreached.
func gatewayUnreached(_ Transcript, reached bool) string {
	return unreached("MCP gateway", reached)
}

// unreached tells why the CLI missed the loopback MCP server server, or
// returns "" when the server got a request with the secret of the attempt.
func unreached(server string, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the " + server
}

// streamCalls is the ToolCalls of a CLI whose stream lists each call.
func streamCalls(t Transcript, _ []Call) []string {
	return t.Calls
}

// Parse implements Agent.
func (d *Driver) Parse(stdout io.Reader, exitCode int) (Transcript, error) {
	return d.Read(stdout, exitCode)
}

// ToolControl is how a CLI turns on the built-in tools of Spec 090 ("The
// builtin category") that a step names. A nil ToolControl gives no tool.
type ToolControl struct {
	// Builtin maps each built-in tool that the CLI can give to the settings
	// of the CLI that turn it on, such as the names of its own tools. Tools
	// that share a setting turn on only together.
	Builtin map[string][]string
	// Conflicts lists the pairs of tools of Builtin that the CLI cannot turn
	// on together.
	Conflicts [][2]string
}

// Gives reports whether the CLI can turn on the built-in tool name.
func (t *ToolControl) Gives(name string) bool {
	if t == nil {
		return false
	}
	_, ok := t.Builtin[name]
	return ok
}

// Settings returns the settings that turn on the tools of b, in the order of
// b's names and without repeats.
func (t *ToolControl) Settings(b *ir.BuiltinTools) []string {
	var settings []string
	for _, name := range b.Names() {
		for _, setting := range t.Builtin[name] {
			if !slices.Contains(settings, setting) {
				settings = append(settings, setting)
			}
		}
	}
	return settings
}

// Together returns the other tools that turn on only with the tool name,
// sorted.
func (t *ToolControl) Together(name string) []string {
	if t == nil {
		return nil
	}
	var together []string
	for other, settings := range t.Builtin {
		if other != name && slices.ContainsFunc(settings, func(s string) bool { return slices.Contains(t.Builtin[name], s) }) {
			together = append(together, other)
		}
	}
	slices.Sort(together)
	return together
}

// Turns is how the CLI keeps max_tool_iterations: CLITurns or RelayTurns.
type Turns interface {
	turns()
}

// CLITurns gives the CLI the limit as Input.MaxTurns, and the CLI ends the
// attempt at the limit.
type CLITurns struct{}

// RelayTurns counts the model turns of the CLI at the relay of the attempt,
// which refuses each turn past the limit. IsTurn reports whether a model
// request asks the model for a turn: a request that the CLI makes for
// itself, such as for a title or a compaction, does not. A CLI with
// RelayTurns has a model adapter.
type RelayTurns struct {
	IsTurn func(header http.Header, body []byte) bool
}

func (CLITurns) turns()   {}
func (RelayTurns) turns() {}

// TextAgent runs a CLI that has no driver as harness.run runs it, and takes
// what the CLI wrote to stdout as the text of the final answer (Spec 091,
// "Text and ACP agents").
type TextAgent struct {
	Invocation Invocation
}

// maxTextResult is the most bytes of stdout that a text agent reads.
const maxTextResult = maxStreamLine

// Command implements Agent: the command of harness.run for the prompt and
// the stdin of the step, with the args of the step before the arguments
// that Dagu builds.
func (t TextAgent) Command(in Input) (Command, error) {
	attempt := Attempt{Options: in.Attempt.Options, Args: slices.Concat(in.Args, in.Attempt.Args)}
	args, stdin, err := t.Invocation.Args(attempt, in.Prompt, in.Stdin)
	return Command{Args: args, Stdin: stdin}, err
}

// Parse implements Agent. The text is the whole stdout without one line end
// at its end. Exit code 0 is a success that the relay confirms, and any
// other is an error with the reason exit.
func (TextAgent) Parse(stdout io.Reader, exitCode int) (Transcript, error) {
	text, err := io.ReadAll(io.LimitReader(stdout, maxTextResult+1))
	if err != nil {
		return Transcript{}, err
	}
	if len(text) > maxTextResult {
		return Transcript{}, fmt.Errorf("the CLI wrote more than %d bytes to stdout", maxTextResult)
	}
	text = bytes.TrimSuffix(text, []byte("\n"))
	text = bytes.TrimSuffix(text, []byte("\r"))
	outcome := Outcome{Kind: ir.AgentKindOK}
	if exitCode != 0 {
		outcome = Outcome{Kind: ir.AgentKindError, Reason: reasonExit, Detail: fmt.Sprintf("the CLI exited with code %d", exitCode)}
	}
	return Transcript{Text: string(text), Outcome: outcome, RelayConfirms: true}, nil
}

// reasonExit is the reason of an attempt of a text agent whose CLI exited
// with an error.
const reasonExit = "exit"

// Files writes the files of one attempt for its CLI. The files end with the
// attempt.
type Files interface {
	// Private writes content to the new file name, a slash path in the
	// private folder of the attempt (Input.ConfigDir), and returns its path.
	// Only the user of the CLI can read the file, and the CLI can change it.
	Private(name string, content []byte) (string, error)
	// ReadOnly writes content to a new file named name, the only file of
	// its folder, which only the user of the CLI can read, and returns its
	// path.
	ReadOnly(name string, content []byte) (string, error)
}

// Input is what the command of one attempt of an agent.run step needs.
type Input struct {
	// Attempt holds the options and the arguments of the attempt, with
	// those of the model adapter.
	Attempt Attempt
	// ConfigDir is the private folder of the attempt, which only the user of
	// the CLI can use: the config directory of the model adapter.
	ConfigDir string
	// WorkDir is the working directory of the CLI: the working directory of
	// the step when the step turns on a built-in tool, and an empty folder
	// of the attempt otherwise (Spec 091, "Working directory").
	WorkDir string
	// Files writes the files of the attempt.
	Files  Files
	Prompt string
	// Stdin is the text that the agent gets after the prompt, or "" for
	// none. A driven CLI gets it in its prompt, a blank line apart.
	Stdin string
	// Args are the arguments of the key args of the attempt. The CLI gets
	// them as written, after any subcommand and before the arguments that
	// Dagu builds.
	Args  []string
	Model string
	// Effort is empty when the step has no key effort.
	Effort string
	// System is the text of the key system with the list of the skills that
	// the tool bridge serves, or "" when the step has neither. Only a CLI
	// with System reads it.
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
	// MaxTurns is the key max_tool_iterations, or nil when the step has
	// none. Only a CLI with CLITurns reads it.
	MaxTurns *int
	// SchemaJSON is the output_schema of the step as one line of JSON, or
	// "" when it has none. Only a CLI with Schema reads it.
	SchemaJSON string
	// Turn is the turn of the conversation that the attempt runs, or nil
	// for an attempt of no conversation. Only a CLI with Conversation reads
	// it.
	Turn *Turn
}

// Command is the command of the CLI of one attempt, which runs in
// Input.WorkDir.
type Command struct {
	Args []string
	// Env holds the variables that the environment of the CLI gets after
	// those of the model adapter, each in place of any of the same name.
	Env []string
	// Stdin is the whole stdin of the CLI, or nil for none. A CLI that reads
	// its prompt from stdin gets it here.
	Stdin []byte
	// Usage, when set, is where the CLI writes the token usage of the
	// attempt. The usage of its stdout does not count then.
	Usage *UsageFile
}

// UsageFile is a file where the CLI writes the token usage of its attempt.
type UsageFile struct {
	// Path is the file, which the CLI creates.
	Path string
	// Decode returns the token usage of content, with no provider and no
	// model, or nil when content reports none.
	Decode func(content []byte) (*ir.ModelUsage, error)
}

// The names of the files that hold the system text and the output schema of
// an attempt for a CLI that reads them from a file.
const (
	systemFileName = "system.md"
	schemaFileName = "schema.json"
)

// systemFile writes the system text of in to a read-only file of the
// attempt and returns its path, or "" when in has none.
func systemFile(in Input) (string, error) {
	return readOnlyFile(in, systemFileName, in.System, "the system file")
}

// schemaFile writes the output schema of in to a read-only file of the
// attempt and returns its path, or "" when in has none.
func schemaFile(in Input) (string, error) {
	return readOnlyFile(in, schemaFileName, in.SchemaJSON, "the schema file")
}

// readOnlyFile writes content, unless it is empty, to the read-only file
// name of the attempt of in, which what names in an error.
func readOnlyFile(in Input, name, content, what string) (string, error) {
	if content == "" {
		return "", nil
	}
	path, err := in.Files.ReadOnly(name, []byte(content))
	if err != nil {
		return "", fmt.Errorf("write %s: %w", what, err)
	}
	return path, nil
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
	// RelayConfirms reports that an OK outcome rests on the exit code alone,
	// which can be 0 after a failed model request: on a model connection,
	// the reason that the gateway gave the latest request decides it then.
	RelayConfirms bool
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

// SkillDelivery is how a provider gets the skills of an agent.run step:
// SkillFiles or SkillTools for a driven CLI, and SkillWorkDir for another
// provider.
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

// SkillWorkDir gives the skills of the step as harness.run gives them (Spec
// 067 "Skills"): a copy of each in the working directory of the step, where
// the CLI runs, and a line at the end of the prompt that names them.
type SkillWorkDir struct{}

func (SkillFiles) skillDelivery()   {}
func (SkillTools) skillDelivery()   {}
func (SkillWorkDir) skillDelivery() {}

// maxStreamLine is the most bytes of one line of the stdout of a CLI that a
// driver reads, its line end not counted. A longer line is dropped up to its
// line end, so a CLI that writes no line end cannot fill the memory of the
// process.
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
		chunk = bytes.TrimSuffix(chunk, []byte("\n"))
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
			read(line)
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
