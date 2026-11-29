// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// confirmationRequired is the error kind of a call whose server asked to
// confirm the action where no person can answer, as mcp.call names it.
const confirmationRequired = "confirmation_required"

var (
	connectionCallServerFlag = commandLineFlag{
		name:  "server",
		usage: "Service whose MCP server to call, such as gmail. Omitted for an mcp connection",
	}
	connectionCallToolFlag = commandLineFlag{
		name:     "tool",
		usage:    "Name of the tool to call",
		required: true,
	}
	connectionCallArgsFlag = commandLineFlag{
		name:  "args",
		usage: "The tool's arguments as a JSON object",
	}
	connectionCallYesFlag = commandLineFlag{
		name:      "yes",
		shorthand: "y",
		usage:     "Call a tool that is not marked read-only without asking. The server's own confirmation is still asked",
		isBool:    true,
	}
)

func connectionCallCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "call <name>",
		Short: "Call an MCP tool of a connection once",
		Long: `Call an MCP tool through a connection, as an mcp.call step with the
connection and server does, and print the step's output as JSON.

A tool that is not marked read-only is called only after a yes, or with
--yes. When the MCP server asks to confirm the action, its form is shown
on a terminal and the answer is sent. Without a terminal the call fails
with confirmation_required. --yes never answers the server's form.

Fails when the call or the tool reports an error.`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{connectionWorkspaceFlag, connectionCallServerFlag, connectionCallToolFlag, connectionCallArgsFlag, connectionCallYesFlag},
		func(ctx *Context, c *connectionCLI, args []string) error {
			server, err := ctx.StringParam(connectionCallServerFlag.name)
			if err != nil {
				return err
			}
			tool, err := ctx.StringParam(connectionCallToolFlag.name)
			if err != nil {
				return err
			}
			rawArgs, err := ctx.StringParam(connectionCallArgsFlag.name)
			if err != nil {
				return err
			}
			yes, err := ctx.Command.Flags().GetBool(connectionCallYesFlag.name)
			if err != nil {
				return err
			}
			return c.call(ctx, args[0], server, tool, rawArgs, yes)
		})
}

// call calls tool on server through the connection named name, asking
// first unless the tool is marked read-only or yes, and prints its output.
func (c *connectionCLI) call(ctx context.Context, name, server, tool, rawArgs string, yes bool) error {
	arguments, err := toolArguments(rawArgs)
	if err != nil {
		return err
	}
	if !yes && !c.readOnly(ctx, name, server, tool) {
		if !c.term.interactive {
			return fmt.Errorf("tool %s is not marked read-only; pass --yes to call it without a terminal", tool)
		}
		ok, err := c.term.confirm(ctx, fmt.Sprintf("Tool %s is not marked read-only and may change data. Call it?", printable(tool)), false)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("nothing called")
		}
	}
	body := api.ConnectionToolCallRequest{Arguments: &arguments}
	if server != "" {
		body.Server = &server
	}
	resp, err := c.client.callConnectionTool(ctx, c.workspace, name, tool, body)
	for err == nil && resp.Status == api.ConnectionToolCallResponseStatusConfirm {
		resp, err = c.confirmCall(ctx, name, resp)
	}
	if err != nil {
		return err
	}
	return printToolOutput(c.term.out, valueOrEmpty(resp.Output))
}

// readOnly reports whether the tool catalog marks tool read-only. A tool
// the catalog cannot tell about counts as not read-only.
func (c *connectionCLI) readOnly(ctx context.Context, name, server, tool string) bool {
	resp, _, err := c.client.connectionTools(ctx, c.workspace, name, server)
	if err != nil {
		return false
	}
	for _, s := range resp.Servers {
		for _, t := range s.Tools {
			if t.Name == tool {
				readOnly, _ := derefMap(t.Annotations)["readOnlyHint"].(bool)
				return readOnly
			}
		}
	}
	return false
}

// confirmCall shows the server's form and sends the person's answer. With
// no terminal, it declines, so that the server stops holding the call, and
// fails with confirmation_required.
func (c *connectionCLI) confirmCall(ctx context.Context, name string, resp *api.ConnectionToolCallResponse) (*api.ConnectionToolCallResponse, error) {
	confirmation := valueOrEmpty(resp.Confirmation)
	message := printable(confirmation.Message)
	call := derefString(resp.Call)
	if !c.term.interactive {
		_, _ = c.client.answerConnectionToolCall(ctx, c.workspace, name, call, api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionDecline})
		return nil, fmt.Errorf("%s: the server asked to confirm the action (%s), which needs a terminal to answer", confirmationRequired, message)
	}
	c.term.printf("The server asks: %s\n", message)
	ok, err := c.term.confirm(ctx, "Accept?", false)
	if err != nil {
		return nil, err
	}
	answer := api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionDecline}
	if ok {
		content, err := c.fillForm(ctx, derefMap(confirmation.RequestedSchema))
		if err != nil {
			return nil, err
		}
		answer = api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionAccept, Content: &content}
	}
	return c.client.answerConnectionToolCall(ctx, c.workspace, name, call, answer)
}

// fillForm asks for each field of a form's flat JSON Schema, in name
// order, and returns the values given. An empty answer leaves an optional
// field out.
func (c *connectionCLI) fillForm(ctx context.Context, schema map[string]any) (map[string]any, error) {
	properties, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	if names, ok := schema["required"].([]any); ok {
		for _, n := range names {
			if s, ok := n.(string); ok {
				required[s] = true
			}
		}
	}
	content := map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(properties)) {
		field, _ := properties[key].(map[string]any)
		for {
			value, err := c.askField(ctx, key, field, required[key])
			if invalid, ok := errors.AsType[invalidAnswer](err); ok {
				c.term.printf("%s\n", invalid)
				continue
			}
			if err != nil {
				return nil, err
			}
			if value != nil {
				content[key] = value
			}
			break
		}
	}
	return content, nil
}

// invalidAnswer is an answer that a form field cannot take, which the
// person may give again.
type invalidAnswer string

func (e invalidAnswer) Error() string { return string(e) }

// askField asks for one field's value, or nil for an empty answer to an
// optional field.
func (c *connectionCLI) askField(ctx context.Context, key string, field map[string]any, required bool) (any, error) {
	label := printable(cmp.Or(stringField(field, "title"), key))
	kind := stringField(field, "type")
	hint := kind
	enum, _ := field["enum"].([]any)
	if len(enum) > 0 {
		choices := make([]string, len(enum))
		for i, v := range enum {
			choices[i] = printable(fmt.Sprint(v))
		}
		hint = strings.Join(choices, "|")
	}
	if desc := stringField(field, "description"); desc != "" {
		c.term.printf("  %s\n", printable(firstLine(desc)))
	}
	suffix := ""
	if !required {
		suffix = ", optional"
	}
	c.term.printf("%s (%s%s): ", label, hint, suffix)
	answer, err := c.term.readAnswer(ctx)
	if err != nil {
		return nil, err
	}
	if answer == "" {
		if required {
			return nil, invalidAnswer(label + " is required")
		}
		return nil, nil
	}
	switch kind {
	case "boolean":
		switch strings.ToLower(answer) {
		case "y", "yes", "true":
			return true, nil
		case "n", "no", "false":
			return false, nil
		}
		return nil, invalidAnswer("answer y or n")
	case "integer":
		if _, err := strconv.ParseInt(answer, 10, 64); err != nil {
			return nil, invalidAnswer("answer a whole number")
		}
		return json.Number(answer), nil
	case "number":
		if _, err := strconv.ParseFloat(answer, 64); err != nil {
			return nil, invalidAnswer("answer a number")
		}
		return json.Number(answer), nil
	}
	if len(enum) > 0 && !slices.ContainsFunc(enum, func(v any) bool { return fmt.Sprint(v) == answer }) {
		return nil, invalidAnswer("answer one of " + hint)
	}
	return answer, nil
}

func stringField(field map[string]any, key string) string {
	s, _ := field[key].(string)
	return s
}

func valueOrEmpty[T any](v *T) T {
	if v == nil {
		var zero T
		return zero
	}
	return *v
}

// toolArguments decodes --args, which must hold one JSON object, keeping
// its numbers as written.
func toolArguments(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var args map[string]any
	if err := dec.Decode(&args); err != nil || args == nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return nil, errors.New("--args must be one JSON object")
	}
	return args, nil
}

// printToolOutput prints the output of an mcp.call step as JSON, without
// the control characters that an MCP server's text may carry, and fails
// when it holds an error.
func printToolOutput(out io.Writer, output map[string]any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(withoutControls(output)); err != nil {
		return err
	}
	if _, err := buf.WriteTo(out); err != nil {
		return err
	}
	if failure, ok := output["error"].(map[string]any); ok {
		return fmt.Errorf("%s: %s", printable(fmt.Sprint(failure["kind"])), printable(fmt.Sprint(failure["message"])))
	}
	if isError, _ := output["is_error"].(bool); isError {
		return errors.New("the tool reported an error")
	}
	return nil
}

// withoutControls drops control characters from every string in v, other
// than the tab and line breaks that JSON escapes.
func withoutControls(v any) any {
	switch t := v.(type) {
	case string:
		return strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
				return -1
			}
			return r
		}, t)
	case []any:
		for i := range t {
			t[i] = withoutControls(t[i])
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[withoutControls(k).(string)] = withoutControls(e)
		}
		return out
	}
	return v
}
