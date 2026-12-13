// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

// The dialect of the agent provider codex (Spec 091, "The provider codex"):
// `codex exec --json` reads the prompt from stdin and writes one JSON event
// per line. A step of codex has no tool bridge and no skills in this
// version, which the loader refuses.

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
}

// codexHostConfigsUnix are the files of a Unix host from which codex loads
// a configuration of the system, a managed configuration that ranks above
// its arguments, or requirements that can name a provider, a model catalog
// or a config server.
var codexHostConfigsUnix = []string{"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml"}

// codexHostConfigPatterns returns the patterns of the configuration files
// of the host that codex loads on this OS, whatever its CODEX_HOME.
func codexHostConfigPatterns() []string {
	switch goruntime.GOOS {
	case "windows":
		programData := os.Getenv("ProgramData")
		if programData == "" {
			programData = `C:\ProgramData`
		}
		dir := filepath.Join(programData, "OpenAI", "Codex")
		return []string{filepath.Join(dir, "config.toml"), filepath.Join(dir, "requirements.toml")}
	case "darwin":
		// A configuration profile delivers the managed preferences of the
		// domain com.openai.codex as these files.
		return append(slices.Clone(codexHostConfigsUnix),
			"/Library/Managed Preferences/com.openai.codex.plist",
			"/Library/Managed Preferences/*/com.openai.codex.plist")
	default:
		return codexHostConfigsUnix
	}
}

// checkCodexHost fails a step of codex before its CLI starts while the host
// has a configuration file that codex loads beside its arguments. Such a
// file can add an MCP server, change the model route or rank above the
// settings of the attempt, and no argument removes it.
func checkCodexHost() error {
	path, err := firstCodexHostConfig(codexHostConfigPatterns())
	if err != nil {
		return fmt.Errorf("agent.run: check the configuration of codex on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("agent.run: codex loads the configuration file %s of the host, which can change the model route or the tools of the CLI; a codex step does not run while it exists", path)
	}
	return nil
}

// firstCodexHostConfig returns the first file that matches one of
// patterns, or "". A file whose presence cannot be read counts as present.
func firstCodexHostConfig(patterns []string) (string, error) {
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return "", err
		}
		if len(matches) > 0 {
			return matches[0], nil
		}
		// Glob passes over an error of the file system, which may hide a
		// file that exists.
		if _, err := os.Lstat(pattern); err != nil && !errors.Is(err, fs.ErrNotExist) && !strings.ContainsAny(pattern, "*?[") {
			return pattern, nil
		}
	}
	return "", nil
}

// codexLaunch returns the arguments of an attempt of codex for in, and the
// prompt as its stdin. The CLI reads the prompt from stdin, so a prompt that
// starts with "-" is never an option, and it waits for the end of stdin, so
// the reader ends.
func codexLaunch(in agentInvocation) (args, env []string, stdin io.Reader) {
	args = []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--strict-config"}
	if in.model != "" {
		args = append(args, "--model", in.model)
	}
	// The adapter's settings point the CLI at the relay and map effort.
	adapter, _ := in.attempt.flags[codexConfigFlag].([]string)
	settings := append(slices.Clone(adapter), codexAgentSettings...)
	if in.system != "" {
		settings = append(settings, "developer_instructions="+tomlString(in.system))
	}
	for _, setting := range settings {
		args = append(args, "--"+codexConfigFlag, setting)
	}
	return append(args, "--", "-"), nil, strings.NewReader(in.prompt)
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

// codexNoBridge is the bridgeConfig of codex, which takes no tool bridge in
// this version.
func codexNoBridge(*untrusted.Step, string, *agenttools.Bridge) (string, func() error, error) {
	return "", nil, nil
}

// codexNoSkills is the mountSkills of codex, which mounts no skill in this
// version.
func codexNoSkills(context.Context, *untrusted.Step, string, []ir.SkillEntry) (string, func() error, error) {
	return "", func() error { return nil }, nil
}

// codexEvent is the part of an event of `codex exec --json` that Dagu reads.
type codexEvent struct {
	Type string `json:"type"`
	Item struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		// Text is the text of an item agent_message, which must be a string.
		Text json.RawMessage `json:"text"`
		// Tool is the tool of an item mcp_tool_call.
		Tool string `json:"tool"`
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
	// toolCalls are the tools of the items mcp_tool_call, in the order in
	// which they start, and calls the IDs of those items.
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
	if err := json.Unmarshal(line, &event); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
		s.unread = true
		return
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
		s.text, s.answered, s.unread = "", false, true
		if err := json.Unmarshal(item.Text, &s.text); err == nil && len(item.Text) > 0 && item.Text[0] == '"' {
			s.answered, s.unread = true, false
		}
	case "mcp_tool_call":
		if item.ID == "" || !s.calls[item.ID] {
			s.calls[item.ID] = true
			s.toolCalls = append(s.toolCalls, item.Tool)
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
// message.
func (s *codexStream) transcript(exitCode int) agentTranscript {
	transcript := agentTranscript{toolCalls: s.toolCalls, text: s.text, outcome: s.outcome(exitCode)}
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
