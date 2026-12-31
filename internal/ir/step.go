// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Step contains the runtime information for a step in a DAG.
// A step is created from parsing a DAG file written in YAML.
// It marshals/unmarshals to/from JSON when it is saved in the execution history.
type Step struct {
	// ID is the optional unique identifier for the step.
	ID string `json:"id,omitempty"`
	// Name is the name of the step.
	Name string `json:"name"`
	// Description is the description of the step. This is optional.
	Description string `json:"description,omitempty"`
	// Shell is the shell program to execute the command. This is optional.
	Shell string `json:"shell,omitempty"`
	// ShellPackages is the list of packages to install. This is used only when the shell is `nix-shell`.
	ShellPackages []string `json:"shellPackages,omitempty"`
	// ShellArgs is the list of arguments for the shell program.
	ShellArgs []string `json:"shellArgs,omitempty"`
	// Dir is the working directory for the step.
	Dir string `json:"dir,omitempty"`
	// ExecutorConfig contains the configuration for the executor.
	ExecutorConfig ExecutorConfig `json:"executorConfig,omitzero"`
	// ActionWith is the with object of a step written with action, as
	// written, before any of its inputs move into other fields. Only a load
	// that asks for it sets it, and it is never persisted.
	ActionWith map[string]any `json:"-"`
	// CmdWithArgs is the command with arguments for display purposes.
	// Deprecated: Use Commands[0].CmdWithArgs instead. Kept for JSON backward compatibility.
	CmdWithArgs string `json:"cmdWithArgs,omitempty"`
	// CmdArgsSys is the command with arguments for the system.
	// Deprecated: Kept for JSON backward compatibility.
	CmdArgsSys string `json:"cmdArgsSys,omitempty"`
	// Command specifies only the command without arguments.
	// Deprecated: Use Commands field instead. Kept for JSON backward compatibility.
	Command string `json:"command,omitempty"`
	// ShellCmdArgs is the shell command with arguments.
	ShellCmdArgs string `json:"shellCmdArgs,omitempty"`
	// Script is the script to be executed.
	Script string `json:"script,omitempty"`
	// Args contains the arguments for the command.
	// Deprecated: Use Commands field instead. Kept for JSON backward compatibility.
	Args []string `json:"args,omitempty"`
	// Commands is the source of truth for commands to execute.
	// Each entry represents a command to be executed sequentially.
	// For single commands, this will contain exactly one entry.
	Commands []CommandEntry `json:"commands,omitempty"`
	// HarnessPromptFiles contains ordered, literal paths relative to the authored DAG.
	// The runtime resolves them to a single prompt before creating the harness executor.
	HarnessPromptFiles []string `json:"harnessPromptFiles,omitempty"`
	// HarnessMCPServers are the MCP servers of a harness.run step, in the
	// order written (Spec 067 "MCP servers"): nil without the key, and empty
	// with an empty list.
	HarnessMCPServers []MCPServer `json:"harnessMCPServers,omitzero"`
	// HarnessSkills are the skills of the skills directory that a harness.run
	// step names in with.skills, in the order written (Spec 067 "Skills").
	// Its skills from GitHub stay in the executor config.
	HarnessSkills []SkillEntry `json:"harnessSkills,omitempty"`
	// Stdin is the file whose contents are piped to the standard input.
	Stdin string `json:"stdin,omitempty"`
	// Stdout is the file to store the standard output.
	Stdout string `json:"stdout,omitempty"`
	// StdoutArtifact is the artifact-relative file path to store standard output.
	StdoutArtifact string `json:"stdoutArtifact,omitempty"`
	// StdoutOutputs maps standard output into the DAG/action outputs object.
	StdoutOutputs *StepOutputsConfig `json:"stdoutOutputs,omitempty"`
	// Stderr is the file to store the standard error.
	Stderr string `json:"stderr,omitempty"`
	// StderrArtifact is the artifact-relative file path to store standard error.
	StderrArtifact string `json:"stderrArtifact,omitempty"`
	// LogOutput specifies how stdout and stderr are handled in log files for this step.
	// Overrides the DAG-level LogOutput setting. Empty string means inherit from DAG.
	LogOutput LogOutputMode `json:"logOutput,omitempty"`
	// Output is the variable name to store captured stdout.
	Output string `json:"output,omitempty"`
	// StructuredOutput publishes post-processed step-scoped outputs for ${step.output.*} access.
	StructuredOutput map[string]StepOutputEntry `json:"structuredOutput,omitempty"`
	// OutputSchema validates stdout JSON before publishing step-scoped output.
	OutputSchema map[string]any `json:"outputSchema,omitzero"`
	// Outputs declares named step outputs.
	Outputs []StepOutputDeclaration `json:"outputs,omitempty"`
	// Inputs declares named regular-file inputs for build execution.
	Inputs []StepInputDeclaration `json:"inputs,omitempty"`
	// Dependencies declares DAG-local files required by the step.
	Dependencies []string `json:"dependencies,omitempty"`
	// Depends contains the list of step names to depend on.
	Depends []string `json:"depends,omitempty"`
	// InferredDepends lists producers derived from step-output references or matching build paths.
	// Entries order execution like Depends but are reported separately.
	InferredDepends []InferredDependency `json:"inferredDepends,omitempty"`
	// ExplicitlyNoDeps indicates the depends field was explicitly set to empty
	ExplicitlyNoDeps bool `json:"-"`
	// ContinueOn contains the conditions to continue on failure or skipped.
	ContinueOn ContinueOn `json:"continueOn,omitzero"`
	// FailOn contains the conditions that fail a step whose command succeeded.
	FailOn FailOn `json:"failOn,omitzero"`
	// RetryPolicy contains the retry policy for the step.
	RetryPolicy RetryPolicy `json:"retryPolicy,omitzero"`
	// RepeatPolicy contains the repeat policy for the step.
	RepeatPolicy RepeatPolicy `json:"repeatPolicy,omitzero"`
	// RepeatPolicyIgnored indicates the step was written with repeat policy
	// settings that never repeat it.
	RepeatPolicyIgnored bool `json:"-"`
	// RepeatPolicyOff indicates the step was written with repeat: false.
	RepeatPolicyOff bool `json:"-"`
	// NegativePolicyValues describes the negative numbers that the retry and
	// repeat policies were written with. Each counts as 0.
	NegativePolicyValues []string `json:"-"`
	// MailOnError is the flag to send mail on error.
	MailOnError bool `json:"mailOnError,omitempty"`
	// Preconditions contains the conditions to be met before running the step.
	Preconditions []*Condition `json:"preconditions,omitempty"`
	// SignalOnStop is the signal to send on stop.
	SignalOnStop string `json:"signalOnStop,omitempty"`
	// SubDAG contains the information about a sub DAG to be executed.
	SubDAG *SubDAG `json:"childDag,omitempty"`
	// WorkerSelector specifies required worker labels for execution.
	WorkerSelector map[string]string `json:"workerSelector,omitempty"`
	// Parallel contains the configuration for parallel execution.
	Parallel *ParallelConfig `json:"parallel,omitempty"`
	// Foreach contains the configuration for inline item-body iteration.
	Foreach *ForeachConfig `json:"foreach,omitempty"`
	// Nodes runs the step once per matched inventory node (RFC 013).
	Nodes *NodeTargets `json:"nodes,omitempty"`
	// Env contains environment variables for the step.
	Env []string `json:"env,omitempty"`
	// Params contains parameters/inputs for the step.
	Params Params `json:"params,omitzero"`
	// Timeout specifies the maximum execution time for the step.
	// If set, this timeout takes precedence over the DAG-level timeout for this step.
	Timeout time.Duration `json:"timeout,omitempty"`
	// WaitFor names the service that the step waits for before each attempt.
	WaitFor *WaitFor `json:"waitFor,omitempty"`
	// Container specifies the container configuration for this step.
	// If set, the step runs in its own container instead of the DAG-level container.
	// This uses the same configuration format as the DAG-level container field.
	Container *Container `json:"container,omitempty"`
	// Sandbox is the sandbox that the step names itself (Spec 117), or nil.
	Sandbox *Sandbox `json:"sandbox,omitempty"`
	// InheritsSandbox is true when the step runs in DAG.Sandbox.
	InheritsSandbox bool `json:"inheritsSandbox,omitempty"`
	// SandboxRef is the name that the step was written with as its sandbox,
	// before the build gives Sandbox the description of that name.
	SandboxRef string `json:"-"`
	// SandboxOff indicates the step was written with sandbox: false.
	SandboxOff bool `json:"-"`
	// LLM contains the configuration for LLM-based executors.
	// Used with explicit type: chat.
	LLM *LLMConfig `json:"llm,omitempty"`
	// Messages contains the session messages for chat executor.
	// Only used when type is "chat".
	Messages []PromptMessage `json:"messages,omitempty"`
	// Router contains the routing configuration for router-type steps.
	// Only used when type is "router".
	Router *RouterConfig `json:"router,omitempty"`
	// Approval configures a human approval gate after step execution.
	// When set, the step pauses in Waiting state after execution completes.
	Approval *ApprovalConfig `json:"approval,omitempty"`
	// Chat makes the step a chat step (RFC 040): after each turn it waits for
	// a person's message, and it succeeds when a person ends the chat.
	Chat bool `json:"chat,omitempty"`
	// AskUser gives the agent of the step the tool ask_user (RFC 040): a
	// turn that asks waits for the person's answer, and a turn that does
	// not ends the step.
	AskUser bool `json:"askUser,omitempty"`
	// Conversation names the conversation of the root DAG-run that the step
	// continues (RFC 040), or is empty.
	Conversation string `json:"conversation,omitempty"`
	// HumanTask configures a processless step completed by a local operator.
	HumanTask *HumanTaskConfig `json:"humanTask,omitempty"`
	// AgentRun is the compiled form of a step that was written as action
	// agent.run. Such a step compiles to harness.run.
	AgentRun *AgentRun `json:"agentRun,omitempty"`
	// Secrets lists the names of the DAG secrets that the step gets (Spec 103).
	Secrets []string `json:"secrets,omitempty"`
	// Identities are the workload identities that the step names (Spec 116):
	// nil without the key, and empty with identity: false.
	Identities []Identity `json:"identities,omitzero"`
	// InheritsIdentity is true when the step has no key identity and gets
	// the identities of the DAG. DAG.IdentitiesOf applies it.
	InheritsIdentity bool `json:"inheritsIdentity,omitempty"`
}

const (
	StepOutputSourceStdout = "stdout"
	StepOutputSourceStderr = "stderr"
	StepOutputSourceFile   = "file"

	StepOutputDecodeText = "text"
	StepOutputDecodeJSON = "json"
	StepOutputDecodeYAML = "yaml"

	StepDeclaredOutputTypeString = "string"
	StepDeclaredOutputTypeJSON   = "json"

	// StepDeclaredOutputDisplayLink shows a string output that holds a complete
	// HTTP(S) URL as a link in the run inspector.
	StepDeclaredOutputDisplayLink = "link"

	// StepDeclaredOutputSourceCapture marks an output published from the step's
	// captured output. An empty source means the step writes the value to
	// DAGU_OUTPUT_FILE.
	StepDeclaredOutputSourceCapture = "capture"
)

// BrowserOutputDownloads is the output every browser step publishes: the
// absolute paths of the files it downloaded, in the order they finished.
// An extract schema may not list a property of that name.
const BrowserOutputDownloads = "downloads"

// BrowserShareScopeLane is the browser.share_scope under which every lane of
// a foreach step keeps a shared browser of its own.
const BrowserShareScopeLane = "lane"

// StepOutputEntry defines one structured object-form output entry.
type StepOutputEntry struct {
	// HasValue distinguishes literal/null values from source-based outputs.
	HasValue bool `json:"hasValue,omitempty"`
	// Value is the literal value to publish when HasValue is true.
	Value any `json:"value"`
	// From selects a runtime source to read from: stdout, stderr, or file.
	From string `json:"from,omitempty"`
	// Path is the file path used when From is file.
	Path string `json:"path,omitempty"`
	// Decode controls how the source content is decoded before selection.
	Decode string `json:"decode,omitempty"`
	// Select is an optional jq/gojq path applied after decode.
	Select string `json:"select,omitempty"`
}

// StepOutputsConfig defines how stdout is mapped into the DAG/action outputs object.
type StepOutputsConfig struct {
	// Field writes the decoded stdout value to a single outputs field.
	Field string `json:"field,omitempty"`
	// Decode controls how stdout is decoded before writing outputs.
	Decode string `json:"decode,omitempty"`
	// Select is an optional jq/gojq path applied after decode.
	Select string `json:"select,omitempty"`
	// Fields maps individual outputs fields from stdout or literal values.
	Fields map[string]StepOutputEntry `json:"fields,omitempty"`
}

// StepOutputDeclaration defines one named value or path-backed output.
type StepOutputDeclaration struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	Path string `json:"path,omitempty"`
	// Display is a presentation hint for a string value output. It does not
	// change the published value.
	Display string `json:"display,omitempty"`
	// Schema is an inline JSON Schema the value must match. A json output is
	// checked as its decoded value, a string output as the string.
	Schema map[string]any `json:"schema,omitempty"`
	// Source names the channel that publishes the value. An empty source means
	// the step writes the value to DAGU_OUTPUT_FILE.
	Source string `json:"source,omitempty"`
}

// StepInputDeclaration defines one named regular-file input.
type StepInputDeclaration struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// PathOutput returns the path-backed output and whether exactly one exists.
func (s Step) PathOutput() (StepOutputDeclaration, bool) {
	var found StepOutputDeclaration
	count := 0
	for _, output := range s.Outputs {
		if output.Path == "" {
			continue
		}
		found = output
		count++
	}
	return found, count == 1
}

// ValueOutputs returns declarations published through DAGU_OUTPUT_FILE.
func (s Step) ValueOutputs() []StepOutputDeclaration {
	outputs := make([]StepOutputDeclaration, 0, len(s.Outputs))
	for _, output := range s.Outputs {
		if output.Path == "" && output.Source == "" {
			outputs = append(outputs, output)
		}
	}
	return outputs
}

// DeclaresOutputs reports whether the step lists its outputs under the key
// outputs. A step that does not publishes every name that it writes to
// DAGU_OUTPUT_FILE.
func (s Step) DeclaresOutputs() bool {
	return slices.ContainsFunc(s.Outputs, func(output StepOutputDeclaration) bool {
		return output.Source == ""
	})
}

// InferredDependency records a producer step and, when known, the field
// that introduced the dependency.
type InferredDependency struct {
	Step  string `json:"step"`
	Field string `json:"field,omitempty"`
}

// AllDepends returns the explicit dependencies followed by the inferred ones,
// without duplicates.
func (s *Step) AllDepends() []string {
	if len(s.InferredDepends) == 0 {
		return s.Depends
	}
	seen := make(map[string]struct{}, len(s.Depends)+len(s.InferredDepends))
	all := make([]string, 0, len(s.Depends)+len(s.InferredDepends))
	for _, dep := range s.Depends {
		if _, ok := seen[dep]; ok {
			continue
		}
		seen[dep] = struct{}{}
		all = append(all, dep)
	}
	for _, dep := range s.InferredDepends {
		if _, ok := seen[dep.Step]; ok {
			continue
		}
		seen[dep.Step] = struct{}{}
		all = append(all, dep.Step)
	}
	return all
}

// String returns a formatted string representation of the step
func (s *Step) String() string {
	return strings.Join([]string{
		fmt.Sprintf("Name: %s", s.Name),
		fmt.Sprintf("Dir: %s", s.Dir),
		fmt.Sprintf("Command: %s", s.Command),
		fmt.Sprintf("Args: %v", s.Args),
		fmt.Sprintf("Depends: [%s]", strings.Join(s.Depends, ", ")),
	}, "\t")
}

// SubDAG contains information about a sub DAG to be executed.
type SubDAG struct {
	Name   string `json:"name,omitempty"`
	Params string `json:"params,omitempty"`
	// PassEnv selects parent environment values to hand to the child run.
	// Nil preserves the default of passing nothing beyond params.
	PassEnv *SubDAGPassEnv `json:"passEnv,omitempty"`
}

// SubDAGPassEnv describes which parent environment values a sub DAG run
// receives beyond its own definition.
type SubDAGPassEnv struct {
	// All passes the parent run's own environment values.
	All bool `json:"all,omitempty"`
	// Names lists the parent environment variables to pass.
	Names []string `json:"names,omitempty"`
}

// ReservedEnvPrefix marks environment variable names Dagu reserves for internal
// run transport. Names carrying it are never accepted from authored workflows
// and never cross a run boundary.
const ReservedEnvPrefix = "_DAGU_"

// CommandEntry represents a single command in a multi-command step.
// Each entry contains a parsed command with its arguments.
type CommandEntry struct {
	// Command is the executable name or path.
	Command string `json:"command"`
	// Args contains the arguments for the command.
	Args []string `json:"args,omitempty"`
	// CmdWithArgs is the original command string for display purposes.
	CmdWithArgs string `json:"cmdWithArgs,omitempty"`
}

// String returns a display string for the command entry.
func (c CommandEntry) String() string {
	if c.CmdWithArgs != "" {
		return c.CmdWithArgs
	}
	if c.Command == "" {
		return ""
	}
	if len(c.Args) == 0 {
		return c.Command
	}
	return c.Command + " " + strings.Join(c.Args, " ")
}

// HasMultipleCommands returns true if the step has multiple commands to execute.
func (s *Step) HasMultipleCommands() bool {
	return len(s.Commands) > 1
}

// MCPServers returns the entries of mcp_servers of the step when it is a
// chat.completion, an agent.run, or a harness.run step: nil without the key,
// and empty with an empty list.
func (s Step) MCPServers() []MCPServer {
	if s.AgentRun != nil {
		return s.AgentRun.MCPServers
	}
	if s.HarnessMCPServers != nil {
		return s.HarnessMCPServers
	}
	if s.ExecutorConfig.Type != ExecutorTypeChat || s.LLM == nil {
		return nil
	}
	return s.LLM.MCPServers
}

// HasStructuredOutput reports whether the step publishes object-form output.
func (s Step) HasStructuredOutput() bool {
	return len(s.StructuredOutput) > 0
}

// HasStdoutOutputs reports whether stdout should publish DAG/action outputs.
func (s Step) HasStdoutOutputs() bool {
	return s.StdoutOutputs != nil
}

// HasDeclaredOutputs reports whether the step declares named outputs.
func (s Step) HasDeclaredOutputs() bool {
	return len(s.Outputs) > 0
}

// TalksWithPerson reports whether the step can wait for a person between
// its turns: a chat step or a step with ask_user.
func (s Step) TalksWithPerson() bool {
	return s.Chat || s.AskUser
}

// HoldsConversation reports whether Dagu keeps the conversation of the step
// across its turns: a step that talks with a person, or one that names a
// conversation.
func (s Step) HoldsConversation() bool {
	return s.TalksWithPerson() || s.Conversation != ""
}

// HasOutputSchema reports whether the step validates stdout JSON with an output schema.
func (s Step) HasOutputSchema() bool {
	return s.OutputSchema != nil
}

// UsesStructuredOutputSource reports whether any structured output entry reads from source.
func (s Step) UsesStructuredOutputSource(source string) bool {
	for _, entry := range s.StructuredOutput {
		if entry.From == source {
			return true
		}
	}
	return false
}

// UnmarshalJSON implements json.Unmarshaler for backward compatibility.
// It handles old JSON format where command/args fields were used instead of commands.
func (s *Step) UnmarshalJSON(data []byte) error {
	type alias Step
	aux := &struct {
		*alias
	}{
		alias: (*alias)(s),
	}

	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}

	if len(s.Commands) > 0 || (s.Command == "" && len(s.Args) == 0 && s.CmdWithArgs == "") {
		return nil
	}

	s.Commands = []CommandEntry{s.legacyCommandEntry()}
	return nil
}

func (s *Step) legacyCommandEntry() CommandEntry {
	return CommandEntry{
		Command:     s.Command,
		Args:        slices.Clone(s.Args),
		CmdWithArgs: s.CmdWithArgs,
	}
}

// ExecutorConfig contains the configuration for the executor.
type ExecutorConfig struct {
	// Type represents one of the registered executors.
	// See `executor.Register` in `internal/executor/executor.go`.
	Type   string         `json:"type,omitempty"`
	Config map[string]any `json:"config,omitempty"` // Config contains executor-specific configuration.
	// Metadata contains additional metadata for the executor that is not passed to the executor itself.
	// This is used internally for optimization purposes.
	Metadata map[string]any `json:"metadata,omitempty"`
}

// IsCommand returns true if the executor is a command
func (e ExecutorConfig) IsCommand() bool {
	return e.Type == "" || e.Type == "command"
}

// IsVerbatimScript reports whether the executor receives the step script as
// written, without workflow value resolution. Such executors interpret the
// script text themselves and take workflow values through their config.
func (e ExecutorConfig) IsVerbatimScript() bool {
	return e.Type == "template" || e.Type == "js"
}

// RetryPolicy contains the retry policy for a step.
type RetryPolicy struct {
	// Limit is the number of retries allowed.
	Limit int `json:"limit,omitempty"`
	// Interval is the time to wait between retries.
	Interval time.Duration `json:"interval,omitempty"`
	// LimitStr is the string representation of the limit.
	LimitStr string `json:"limitStr,omitempty"`
	// IntervalSecStr is the string representation of the interval.
	IntervalSecStr string `json:"intervalSecStr,omitempty"`
	// ExitCodes is the list of exit codes that should trigger a retry.
	ExitCodes []int `json:"exitCode,omitempty"`
	// Backoff is the exponential backoff multiplier (e.g., 2.0 for doubling).
	Backoff float64 `json:"backoff,omitempty"`
	// MaxInterval is the maximum interval cap for exponential backoff.
	MaxInterval time.Duration `json:"maxInterval,omitempty"`
	// OnTimeout retries an attempt that the step's own timeout ended,
	// whatever ExitCodes lists.
	OnTimeout bool `json:"onTimeout,omitempty"`
}

// RepeatMode is the type for the repeat mode.
type RepeatMode string

const (
	// RepeatModeWhile repeats the step while the condition is met.
	RepeatModeWhile RepeatMode = "while"
	// RepeatModeUntil repeats the step until the condition is met.
	RepeatModeUntil RepeatMode = "until"
)

// RepeatOnLimit is the type for the repeat-limit outcome.
type RepeatOnLimit string

const (
	// RepeatOnLimitFail marks the step failed when an "until" loop exhausts
	// its limit with the condition still unmet.
	RepeatOnLimitFail RepeatOnLimit = "fail"
	// RepeatOnLimitSucceed keeps the step's last result at the limit.
	RepeatOnLimitSucceed RepeatOnLimit = "succeed"
)

// RepeatPolicy contains the repeat policy for a step.
type RepeatPolicy struct {
	// RepeatMode determines if and how the step should be repeated.
	// It can be 'while' or 'until'.
	RepeatMode RepeatMode `json:"repeatMode,omitempty"`
	// Interval is the time to wait between repeats.
	Interval time.Duration `json:"interval,omitempty"`
	// IntervalStr is the string representation of interval_sec for deferred evaluation.
	IntervalStr string `json:"intervalStr,omitempty"`
	// Limit is the maximum number of times to repeat the step.
	Limit int `json:"limit,omitempty"`
	// LimitStr is the string representation of the limit for deferred evaluation.
	LimitStr string `json:"limitStr,omitempty"`
	// Backoff is the exponential backoff multiplier (e.g., 2.0 for doubling).
	Backoff float64 `json:"backoff,omitempty"`
	// MaxInterval is the maximum interval cap for exponential backoff.
	MaxInterval time.Duration `json:"maxInterval,omitempty"`
	// MaxIntervalStr is the string representation of max_interval_sec for deferred evaluation.
	MaxIntervalStr string `json:"maxIntervalStr,omitempty"`
	// Condition is the condition object to be met for the repeat.
	Condition *Condition `json:"condition,omitempty"`
	// ExitCode is the list of exit codes that should trigger a repeat.
	ExitCode []int `json:"exitCode,omitempty"`
	// OnLimit controls what happens when the repeat limit is reached with an
	// "until" condition still unmet. Empty or "succeed" keeps the step's last
	// result; "fail" marks the step failed.
	OnLimit RepeatOnLimit `json:"onLimit,omitempty"`
}

// UnmarshalJSON implements the json.Unmarshaler interface for RepeatPolicy.
// It handles the legacy boolean repeat field and the new string repeat modes.
func (r *RepeatPolicy) UnmarshalJSON(data []byte) error {
	// Use a type alias to avoid infinite recursion
	type Alias RepeatPolicy

	// First, unmarshal into the alias to get the new format fields
	var aux Alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	// Copy the fields
	r.RepeatMode = aux.RepeatMode
	r.Interval = aux.Interval
	r.IntervalStr = aux.IntervalStr
	r.Limit = aux.Limit
	r.LimitStr = aux.LimitStr
	r.Condition = aux.Condition
	r.ExitCode = aux.ExitCode
	r.Backoff = aux.Backoff
	r.MaxInterval = aux.MaxInterval
	r.MaxIntervalStr = aux.MaxIntervalStr
	r.OnLimit = aux.OnLimit

	// If RepeatMode is already set, we're done (new format)
	if r.RepeatMode != "" {
		return nil
	}

	// Otherwise, check for legacy format
	var legacy struct {
		Repeat bool `json:"repeat"`
	}

	if err := json.Unmarshal(data, &legacy); err == nil && data != nil {
		// Successfully parsed legacy format
		if legacy.Repeat {
			// Legacy repeat: true -> while mode
			r.RepeatMode = RepeatModeWhile
		} else {
			// Legacy repeat: false -> infer based on conditions
			if r.Condition != nil && r.Condition.Expected != "" {
				// Condition with expected value -> "until" mode
				r.RepeatMode = RepeatModeUntil
			} else if r.Condition != nil || len(r.ExitCode) > 0 {
				// Just condition or exit code -> "while" mode
				r.RepeatMode = RepeatModeWhile
			}
			// Otherwise leave RepeatMode empty (no repeat)
		}
	}

	return nil
}

// ContinueOn contains the conditions to continue on failure or skipped.
// Failure is the flag to continue to the next step on failure.
// Skipped is the flag to continue to the next step on skipped.
// A step can be skipped when the preconditions are not met.
// Then if the ContinueOn.Skip is set, the step will continue to the next step.
type ContinueOn struct {
	Failure     bool     `json:"failure,omitempty"`     // Failure is the flag to continue to the next step on failure.
	Skipped     bool     `json:"skipped,omitempty"`     // Skipped is the flag to continue to the next step on skipped.
	ExitCode    []int    `json:"exitCode,omitempty"`    // ExitCode is the list of exit codes to continue to the next step.
	Output      []string `json:"output,omitempty"`      // Output is the list of output (stdout/stderr) to continue to the next step.
	MarkSuccess bool     `json:"markSuccess,omitempty"` // MarkSuccess is the flag to mark the step as success when the condition is met.
}

// FailOn contains the conditions that fail a step whose command succeeded.
// A step that matches fails as if its command had failed, so retry_policy,
// continue_on, and handler_on.failure apply to it.
type FailOn struct {
	ExitCode []int    `json:"exitCode,omitempty"` // ExitCode lists the exit codes that fail the step; only 0 applies.
	Output   []string `json:"output,omitempty"`   // Output is the list of output (stdout/stderr) patterns that fail the step.
}

// ApprovalConfig configures the approval gate for a step.
// When a step has an ApprovalConfig, it pauses in Waiting state after execution
// completes, allowing a human to approve, push back (re-run with feedback), or reject.
type ApprovalConfig struct {
	// Prompt is the message displayed to the approver.
	Prompt string `json:"prompt,omitempty"`
	// Input is the list of expected input field names from the approver.
	Input []string `json:"input,omitempty"`
	// Required is the subset of Input fields that must be provided.
	Required []string `json:"required,omitempty"`
	// RewindTo is the step name or ID to restart from on push-back.
	// When empty, push-back re-executes the approval step itself.
	RewindTo string `json:"rewindTo,omitempty"`
}

// HumanTaskConfig defines the prompt, input form, artifact references, and
// push-back for a human task step.
type HumanTaskConfig struct {
	Prompt    string          `json:"prompt,omitempty"`
	Form      json.RawMessage `json:"form,omitempty"`
	Artifacts []string        `json:"artifacts,omitempty"`
	// PushBack lets the operator send the task back to an upstream step.
	// Nil means the task can only be completed.
	PushBack *HumanTaskPushBackConfig `json:"pushBack,omitempty"`
}

// HumanTaskPushBackConfig defines where a human-task push-back rewinds and the
// feedback it accepts.
type HumanTaskPushBackConfig struct {
	// RewindTo is the name of the upstream step that runs again first.
	RewindTo string `json:"rewindTo"`
	// Form is the normalized feedback form. Empty means push-back accepts no
	// input.
	Form json.RawMessage `json:"form,omitempty"`
}

const (
	// ExecutorTypeDAG is the executor type for a sub DAG.
	ExecutorTypeDAG = "dag"

	// ExecutorTypeSubworkflow is the legacy executor type name for a sub DAG.
	ExecutorTypeSubworkflow = "subworkflow"

	// ExecutorTypeDAGEnqueue is the executor type for asynchronously queueing a sub DAG.
	ExecutorTypeDAGEnqueue = "dag_enqueue"

	// ExecutorTypeParallel is the executor type for parallel steps.
	ExecutorTypeParallel = "parallel"

	// ExecutorTypeNodes is the executor type that runs a step with nodes as
	// one bound child run per matched node (RFC 013).
	ExecutorTypeNodes = "nodes"

	// ExecutorTypeForeach is the executor type for foreach steps.
	ExecutorTypeForeach = "foreach"

	// ExecutorTypeRouter is the executor type for router steps.
	ExecutorTypeRouter = "router"

	// ExecutorTypeAgent is the executor type for the synthesized step that
	// drives an agent DAG.
	ExecutorTypeAgent = "agent"

	// ExecutorTypeAction is the executor type for external Dagu actions.
	ExecutorTypeAction = "action"

	// ExecutorTypeOutputs is the executor type for publishing named outputs.
	ExecutorTypeOutputs = "outputs"

	// ExecutorTypeBrowser is the executor type for browser automation steps.
	ExecutorTypeBrowser = "browser"

	// ExecutorTypeComputer is the executor type for desktop automation steps.
	ExecutorTypeComputer = "computer"

	// ExecutorTypeXlsx is the executor type for workbook steps.
	ExecutorTypeXlsx = "xlsx"
)

// RouterConfig contains routing configuration for router-type steps.
type RouterConfig struct {
	Value  string       `json:"value"`  // Value expression to evaluate (e.g., "${STATUS}")
	Routes []RouteEntry `json:"routes"` // Ordered list of pattern → targets
}

// RouteEntry represents a single routing rule.
type RouteEntry struct {
	Pattern string   `json:"pattern"` // Match pattern (exact or "re:regex")
	Targets []string `json:"targets"` // Step names to route to when pattern matches
}
