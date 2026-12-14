// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// The dialect of the agent provider codex (Spec 091, "The provider codex"):
// `codex exec --json` reads the prompt from stdin and writes one JSON event
// per line. The CLI takes the tool bridge of the attempt as an MCP server of
// its arguments. The tool bridge also serves the skills of the step, which
// the system text lists.

// codexAgentSettings are the settings of every attempt of codex beyond those
// of its adapter. They leave the model no tool with an effect and keep the
// CLI from loading instructions, skills or plugins of the host, and from
// sending analytics. Each one is a --config argument, which ranks above
// every config file of the CLI.
var codexAgentSettings = []string{
	`approval_policy="never"`,
	`sandbox_mode="read-only"`,
	`web_search="disabled"`,
	`project_doc_max_bytes=0`,
	`check_for_update_on_startup=false`,
	`features.shell_tool=false`,
	`features.view_image=false`,
	`features.goals=false`,
	`features.sleep_tool=false`,
	`features.plugins=false`,
	`features.statsig_gates=false`,
	`agents.enabled=false`,
	`tools.experimental_request_user_input.enabled=false`,
	`skills.include_instructions=false`,
	`skills.bundled.enabled=false`,
	`analytics.enabled=false`,
	`feedback.enabled=false`,
	`otel.metrics_exporter="none"`,
	`history.persistence="none"`,
	// No folder above the working directory counts as a project, so the CLI
	// loads no skill or configuration of a repository around it.
	`project_root_markers=[]`,
	// The permission profile of every tool denies each read, so a tool that
	// reads a file, such as the verification of a patch, answers alike for
	// every path, whether the file exists or not.
	`default_permissions="` + codexPermissionProfile + `"`,
	`permissions.` + codexPermissionProfile + `.filesystem={"/"="deny"}`,
}

// codexPermissionProfile names the permission profile of an attempt.
const codexPermissionProfile = "dagu"

// codexHomeVar names the home directory of the user for codex on Unix, below
// which it looks for skills.
const codexHomeVar = "HOME"

const (
	// codexBridgeAuthVar names the variable from which the CLI reads the
	// secret of the tool bridge. A name that starts with DAGU_ would not
	// reach the process of an agent step.
	codexBridgeAuthVar = "TOOL_BRIDGE_AUTH"
	// maxCodexToolNameLen is the longest name of a tool of an MCP server,
	// mcp__dagu__<name> for one of the bridge, that the CLI does not cut.
	maxCodexToolNameLen = 128
	// codexBridgeCallCeilingSec is the time limit of the CLI for one call of
	// the bridge in a step with no timeout: one year.
	codexBridgeCallCeilingSec = 365 * 24 * 60 * 60
)

// errCodexOnWindows refuses a step of codex in a process on Windows, where
// this version has not shown that the settings of the attempt hold.
var errCodexOnWindows = errors.New(`agent.run: this version of Dagu does not run the provider "codex" on Windows`)

// codexHostConfigs are the files of the host from which codex loads a
// configuration of the system, a managed configuration that ranks above its
// arguments, or requirements that can name a provider, a model catalog or a
// config server, and the folder of the skills of the system.
var codexHostConfigs = []string{
	"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml", "/etc/codex/skills",
}

// codexHostConfigPatterns returns the patterns of the configuration files
// and the skill folders of the host that codex reads on this OS, whatever
// its CODEX_HOME. The skills of the user are below HOME, which the attempt
// sets.
func codexHostConfigPatterns() []string {
	if goruntime.GOOS != "darwin" {
		return codexHostConfigs
	}
	// A configuration profile delivers the managed preferences of the domain
	// com.openai.codex as these files.
	return append(slices.Clone(codexHostConfigs),
		"/Library/Managed Preferences/com.openai.codex.plist",
		"/Library/Managed Preferences/*/com.openai.codex.plist")
}

// checkCodexHost fails a step of codex before its CLI starts on Windows, and
// while the host has a configuration file or a skill folder that codex reads
// beside its arguments. Such a file can add an MCP server, change the model
// route, rank above the settings of the attempt or give the model a skill,
// and no argument removes it.
func checkCodexHost() error {
	if goruntime.GOOS == "windows" {
		return errCodexOnWindows
	}
	path, err := firstCodexHostConfig(codexHostConfigPatterns())
	if err != nil {
		return fmt.Errorf("agent.run: check the configuration of codex on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("agent.run: codex reads %s of the host, which can change the model route, the tools or the skills of the CLI; a codex step does not run while it exists", path)
	}
	return nil
}

// firstCodexHostConfig returns the first file of paths that exists, or "".
// A path with "*" is a pattern of filepath.Glob; any other path is literal.
// A file whose presence cannot be read counts as present.
func firstCodexHostConfig(paths []string) (string, error) {
	for _, path := range paths {
		if strings.Contains(path, "*") {
			matches, err := filepath.Glob(path)
			if err != nil {
				return "", err
			}
			if len(matches) > 0 {
				return matches[0], nil
			}
			continue
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
	}
	return "", nil
}

// codexLaunch returns the command of an attempt of codex for in, with the
// prompt as its stdin. The CLI reads the prompt from stdin, so a prompt that
// starts with "-" is never an option, and it waits for the end of stdin, so
// the reader ends. The CLI runs in the empty config directory of the attempt,
// which is also its home directory, so it finds no skill of the user or of a
// repository. With isolation, it runs in the empty working directory that
// the isolation made, and the isolation gives it a private HOME. An attempt
// with a tool bridge gives the CLI its server, with the secret in a variable.
func codexLaunch(in agentInvocation) agentCommand {
	args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--strict-config"}
	if in.model != "" {
		args = append(args, "--model", in.model)
	}
	// The adapter's settings point the CLI at the relay and map effort.
	adapter, _ := in.attempt.flags[codexConfigFlag].([]string)
	settings := append(slices.Clone(adapter), codexAgentSettings...)
	env := []string{codexHomeVar + "=" + in.configDir}
	if in.bridge != nil {
		settings = append(settings, codexBridgeSetting(in.bridge, in.timeout))
		env = append(env, codexBridgeAuthVar+"="+in.bridge.Secret())
	}
	if in.system != "" {
		settings = append(settings, "developer_instructions="+tomlString(in.system))
	}
	for _, setting := range settings {
		args = append(args, "--"+codexConfigFlag, setting)
	}
	if in.schemaFile != "" {
		args = append(args, "--output-schema", in.schemaFile)
	}
	return agentCommand{
		args:  append(args, "--", "-"),
		env:   env,
		stdin: strings.NewReader(in.prompt),
		dir:   cmp.Or(in.workDir, in.configDir),
	}
}

// codexBridgeSetting returns the setting of the MCP server of bridge in a
// step with timeout, or 0 for none. The CLI reads the secret from
// codexBridgeAuthVar, fails to start when it cannot reach the server, and
// runs each call of its tools without asking anyone. Its time limit for a
// call is the timeout of the step, which a call starts after, so the stop of
// the step, not the CLI, ends a call.
func codexBridgeSetting(bridge *agenttools.Bridge, timeout time.Duration) string {
	limit := int64(codexBridgeCallCeilingSec)
	if timeout > 0 {
		limit = int64(math.Ceil(timeout.Seconds()))
	}
	return fmt.Sprintf(`mcp_servers.%s={url=%s,bearer_token_env_var=%s,required=true,default_tools_approval_mode="approve",tool_timeout_sec=%d}`,
		agenttools.BridgeServerName, tomlString(bridge.URL()), tomlString(codexBridgeAuthVar), limit)
}

// tomlString returns text as a TOML basic string, the value form of a
// --config argument. A byte that is not valid UTF-8 becomes U+FFFD.
func tomlString(text string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range strings.ToValidUTF8(text, "�") {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// codexBridgeConfig is the bridgeConfig of codex, which writes nothing:
// codexLaunch gives the CLI the bridge in its arguments and environment.
func codexBridgeConfig(*sandbox.Step, string, *agenttools.Bridge, *agenttools.MCPListener) (string, func() error, error) {
	return "", nil, nil
}

// codexBridgeMissed is the bridgeMissed of codex. Its stream tells nothing
// of the bridge, and a failed start writes no event, so the bridge decides:
// a failed attempt missed it when the bridge got no request with the secret.
// A successful attempt needs no call of a tool, so it stays a success.
func codexBridgeMissed(transcript agentTranscript, bridge *agenttools.Bridge) string {
	if transcript.outcome.kind == executor.AgentKindOK || bridge.Reached() {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// codexToolCalls is the toolCalls of codex. The record of bridge is the
// source of the calls of its tools, since the CLI can drop an event.
func codexToolCalls(transcript agentTranscript, bridge *agenttools.Bridge) []string {
	var calls []string
	if bridge != nil {
		calls = bridge.Calls()
	}
	return mergeCodexCalls(transcript.toolCalls, calls)
}

// mergeCodexCalls merges items, the MCP tool calls of the stream as
// <server>/<tool> in the order in which they start, with calls, the tool
// names of the calls that the bridge admitted in their order. An item of the
// server of the bridge stands for the next call of its name that the bridge
// admitted, which comes after each earlier call of the bridge that no item
// named. Every other item, such as a tool of the CLI itself, whose names no
// tool of the bridge takes, or a call that never reached the bridge, stays
// <server>/<tool>, which no tool of the bridge is named.
func mergeCodexCalls(items, calls []string) []string {
	merged := make([]string, 0, len(items)+len(calls))
	next := 0
	for _, item := range items {
		if server, name, _ := strings.Cut(item, "/"); server == agenttools.BridgeServerName {
			if at := slices.Index(calls[next:], name); at >= 0 {
				merged = append(merged, calls[next:next+at+1]...)
				next += at + 1
				continue
			}
		}
		merged = append(merged, item)
	}
	return append(merged, calls[next:]...)
}

// codexNoSkills is the mountSkills of codex, which mounts no skill: the tool
// bridge serves them.
func codexNoSkills(context.Context, *sandbox.Step, string, []ir.SkillEntry) (string, []*skill.Skill, func() error, error) {
	return "", nil, func() error { return nil }, nil
}

// codexEvent is the part of an event of `codex exec --json` that Dagu reads.
type codexEvent struct {
	Type string `json:"type"`
	Item struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		// Text is the text of an item agent_message, which must be a string.
		Text json.RawMessage `json:"text"`
		// Server and Tool name the server and the tool of an item
		// mcp_tool_call.
		Server string `json:"server"`
		Tool   string `json:"tool"`
	} `json:"item"`
	// Usage is the usage of the event turn.completed.
	Usage *codexUsage `json:"usage"`
}

// codexUsage is the token usage of a turn of codex.
type codexUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

// codexStream is what Dagu takes from the events of an attempt of codex.
type codexStream struct {
	// text is the text of the last agent message, and answered reports
	// that the CLI wrote one. unread reports that a line came after it that
	// Dagu could not read, which may have held the final answer.
	text             string
	answered, unread bool
	// invalidText is the raw JSON string of the last agent message when it
	// is not valid UTF-8, which the decode of text replaced.
	invalidText json.RawMessage
	// toolCalls are the items mcp_tool_call as <server>/<tool>, in the order
	// in which they start, and calls the IDs of those items.
	toolCalls []string
	calls     map[string]bool
	// completed and failed report the events turn.completed and
	// turn.failed.
	completed, failed bool
	// usage sums the usage of each turn.completed, and turns counts them.
	usage codexUsage
	turns int64
}

// parseCodexStream reads stdout, the whole stream of an attempt of codex.
// It ignores a line that is not a JSON object. A line over maxStreamLine
// or an object that does not decode counts as unread.
func parseCodexStream(stdout io.Reader) (agentStream, error) {
	stream := &codexStream{calls: map[string]bool{}}
	return stream, eachLine(stdout, stream.readLine, func() { stream.unread = true })
}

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

func (s *codexStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event codexEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A completed item that does not decode may be the final answer. A
		// field of an unexpected type in another event is passed over.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "item.completed" {
			s.unread = true
			return
		}
	}
	switch event.Type {
	case "item.started", "item.completed":
		s.readItem(&event)
	case "turn.completed":
		s.completed = true
		if event.Usage != nil {
			s.turns++
			s.usage.add(*event.Usage)
		}
	case "turn.failed":
		s.failed = true
	}
}

// readItem reads an item of the stream: the text of a completed agent
// message, and each MCP tool call once, when it starts or, with no start,
// when it completes.
func (s *codexStream) readItem(event *codexEvent) {
	item := &event.Item
	switch item.Type {
	case "agent_message":
		if event.Type != "item.completed" {
			return
		}
		// A text that is not a string loses the answer, so no earlier
		// message stands in for it.
		s.text, s.answered, s.unread, s.invalidText = "", false, true, nil
		if err := json.Unmarshal(item.Text, &s.text); err == nil && len(item.Text) > 0 && item.Text[0] == '"' {
			s.answered, s.unread = true, false
			if !utf8.Valid(item.Text) {
				s.invalidText = item.Text
			}
		}
	case "mcp_tool_call":
		if item.ID == "" || !s.calls[item.ID] {
			s.calls[item.ID] = true
			s.toolCalls = append(s.toolCalls, item.Server+"/"+item.Tool)
		}
	}
}

func (u *codexUsage) add(other codexUsage) {
	u.InputTokens += other.InputTokens
	u.CachedInputTokens += other.CachedInputTokens
	u.CacheWriteInputTokens += other.CacheWriteInputTokens
	u.OutputTokens += other.OutputTokens
	u.ReasoningOutputTokens += other.ReasoningOutputTokens
}

// transcript implements agentStream. The text result is the last agent
// message, and so is the typed result: the CLI asks the model for that
// message in the output schema of the attempt.
func (s *codexStream) transcript(exitCode int) agentTranscript {
	transcript := agentTranscript{toolCalls: s.toolCalls, text: s.text, outcome: s.outcome(exitCode)}
	if s.answered {
		// The check of the typed result reads the message as claude's raw
		// value: JSON whitespace around null is no result, and a text that
		// is not valid UTF-8 reaches the check with its bytes.
		transcript.structuredOutput = json.RawMessage(strings.Trim(s.text, " \t\r\n"))
		if s.invalidText != nil {
			transcript.structuredOutput = s.invalidText
		}
	}
	if s.turns > 0 {
		transcript.usage = &ir.ModelUsage{
			Calls:             s.turns,
			InputTokens:       s.usage.InputTokens,
			CachedInputTokens: s.usage.CachedInputTokens,
			CacheWriteTokens:  s.usage.CacheWriteInputTokens,
			OutputTokens:      s.usage.OutputTokens,
			ReasoningTokens:   s.usage.ReasoningOutputTokens,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with codex"). The CLI tells no failure kind, so a failure is
// of the kind error until the relay of the attempt gives one. The CLI exits
// with 0 also when it wrote no agent message.
func (s *codexStream) outcome(exitCode int) agentOutcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.failed:
		return agentOutcome{kind: executor.AgentKindError, reason: "turn_failed",
			detail: "the CLI reported turn.failed and exited with the code " + code}
	case exitCode != 0:
		return agentOutcome{kind: executor.AgentKindError, reason: "exit",
			detail: "the CLI exited with the code " + code}
	case !s.completed:
		return agentOutcome{kind: executor.AgentKindError, reason: "no_result", detail: "the CLI completed no turn"}
	case s.unread:
		return agentOutcome{kind: executor.AgentKindError, reason: "no_result",
			detail: "the CLI wrote a line after its last agent message that Dagu could not read"}
	case !s.answered:
		return agentOutcome{kind: executor.AgentKindError, reason: "no_result", detail: "the CLI wrote no agent message"}
	default:
		return agentOutcome{kind: executor.AgentKindOK}
	}
}
