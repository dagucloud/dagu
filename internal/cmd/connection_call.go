// Copyright The Dagu Authors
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
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v3/api/v1"
)

const (
	// confirmationRequired is the error kind of a call whose server asked
	// to confirm the action where no person can answer, as mcp.call names
	// it.
	confirmationRequired = "confirmation_required"
)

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
on a terminal and the answer is sent. Without a terminal the form is
declined and the call fails with confirmation_required. --yes never
answers the server's form.

Fails when the call or the tool reports an error.`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{connectionCallServerFlag, connectionCallToolFlag, connectionCallArgsFlag, connectionCallYesFlag},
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
// An interrupt ends the call rather than the process, and cancels a form
// the server holds (Spec 107). A second interrupt ends the process.
func (c *connectionCLI) call(ctx context.Context, name, server, tool, rawArgs string, yes bool) error {
	sigCtx, stop := notifyShutdownContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	err := c.callTool(sigCtx, name, server, tool, rawArgs, yes)
	if err != nil && sigCtx.Err() != nil && ctx.Err() == nil {
		return errors.New("call interrupted")
	}
	return err
}

// callTool is call, ending when ctx does.
func (c *connectionCLI) callTool(ctx context.Context, name, server, tool, rawArgs string, yes bool) error {
	arguments, err := toolArguments(rawArgs)
	if err != nil {
		return err
	}
	// readOnly hides why it cannot read the catalog, so a namespace that the
	// server does not serve fails here.
	if err := c.client.checkNamespace(ctx); err != nil {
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
	resp, err := c.client.callConnectionTool(ctx, name, tool, body)
	asked := ""
	for err == nil && resp.Status == api.ConnectionToolCallResponseStatusConfirm {
		asked = printable(valueOrEmpty(resp.Confirmation).Message)
		resp, err = c.confirmCall(ctx, name, resp)
	}
	if err != nil {
		return err
	}
	if asked != "" && !c.term.interactive {
		return fmt.Errorf("%s: the server asked to confirm the action (%s), which needs a terminal to answer", confirmationRequired, asked)
	}
	return printToolOutput(c.term.out, valueOrEmpty(resp.Output))
}

// readOnly reports whether the tool catalog marks tool read-only. A tool
// the catalog cannot tell about counts as not read-only.
func (c *connectionCLI) readOnly(ctx context.Context, name, server, tool string) bool {
	resp, _, err := c.client.connectionTools(ctx, name, server)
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

// confirmCall shows the server's form and sends the person's answer, which
// returns the output or the next form. With no terminal, it declines, so
// that the server stops holding the call. When the person cannot answer,
// as on an interrupt or the end of the input, it cancels the form.
func (c *connectionCLI) confirmCall(ctx context.Context, name string, resp *api.ConnectionToolCallResponse) (*api.ConnectionToolCallResponse, error) {
	confirmation := valueOrEmpty(resp.Confirmation)
	call := derefString(resp.Call)
	answer := api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionDecline}
	if c.term.interactive {
		var err error
		if answer, err = c.askConfirmation(ctx, confirmation); err != nil {
			// The cancel outlives an interrupt, so the server stops
			// holding the form.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
			defer cancel()
			_, _ = c.client.answerConnectionToolCall(cctx, name, call,
				api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionCancel})
			return nil, err
		}
	}
	return c.client.answerConnectionToolCall(ctx, name, call, answer)
}

// askConfirmation shows the form and returns the person's answer.
func (c *connectionCLI) askConfirmation(ctx context.Context, confirmation api.ConnectionToolConfirmation) (api.ConnectionToolCallAnswer, error) {
	c.term.printf("The server asks: %s\n", printable(confirmation.Message))
	ok, err := c.term.confirm(ctx, "Accept?", false)
	if err != nil || !ok {
		return api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionDecline}, err
	}
	content, err := c.fillForm(ctx, derefMap(confirmation.RequestedSchema))
	if err != nil {
		return api.ConnectionToolCallAnswer{}, err
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return api.ConnectionToolCallAnswer{}, err
	}
	values := json.RawMessage(raw)
	return api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionAccept, Content: &values}, nil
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
	options := choices(field)
	if kind == "array" {
		options = choices(mapField(field, "items"))
	}
	hint := kind
	switch {
	case kind == "array":
		hint = "numbers of the choices, comma-separated"
	case len(options) > 0:
		hint = "number of the choice"
	case kind == "string":
		hint = `text, or a JSON string such as ""`
	}
	if desc := stringField(field, "description"); desc != "" {
		c.term.printf("  %s\n", printable(firstLine(desc)))
	}
	for i, option := range options {
		c.term.printf("  %d) %s\n", i+1, printable(option))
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
	return fieldValue(kind, answer, options)
}

// fieldValue returns the value of answer for a field of kind. A field with
// options, or an array field, takes the numbers of its choices, so that any
// choice's text can be picked. A string field takes its text as typed, or
// as a JSON string when it starts with a quote.
func fieldValue(kind, answer string, options []string) (any, error) {
	if kind == "array" || len(options) > 0 {
		var picked []any
		for part := range strings.SplitSeq(answer, ",") {
			i, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || i < 1 || i > len(options) {
				return nil, invalidAnswer(fmt.Sprintf("answer a number from 1 to %d", len(options)))
			}
			picked = append(picked, options[i-1])
		}
		if kind == "array" {
			return picked, nil
		}
		if len(picked) != 1 {
			return nil, invalidAnswer("answer one number")
		}
		return picked[0], nil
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
	case "integer", "number":
		n, ok := jsonNumber(answer)
		if !ok || (kind == "integer" && strings.ContainsAny(answer, ".eE")) {
			return nil, invalidAnswer("answer a " + map[string]string{"integer": "whole number", "number": "number"}[kind])
		}
		return n, nil
	}
	if strings.HasPrefix(answer, `"`) {
		var text string
		if err := json.Unmarshal([]byte(answer), &text); err != nil {
			return nil, invalidAnswer(`a value that starts with " must be a JSON string`)
		}
		return text, nil
	}
	return answer, nil
}

// choices returns the values a field allows: its enum, or the consts of
// its oneOf or anyOf, as MCP's single- and multi-select fields name them.
func choices(field map[string]any) []string {
	var out []string
	if enum, ok := field["enum"].([]any); ok {
		for _, v := range enum {
			out = append(out, fmt.Sprint(v))
		}
		return out
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		options, _ := field[key].([]any)
		for _, o := range options {
			if v, ok := mapOf(o)["const"]; ok {
				out = append(out, fmt.Sprint(v))
			}
		}
	}
	return out
}

// jsonNumber returns s as a JSON number when it is exactly one, which
// leaves out text such as +2 or NaN that Go would parse.
func jsonNumber(s string) (json.Number, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return "", false
	}
	n, ok := v.(json.Number)
	return n, ok
}

func stringField(field map[string]any, key string) string {
	s, _ := field[key].(string)
	return s
}

func mapField(field map[string]any, key string) map[string]any {
	return mapOf(field[key])
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func valueOrEmpty[T any](v *T) T {
	if v == nil {
		var zero T
		return zero
	}
	return *v
}

// toolArguments checks that --args holds one JSON object, which is sent as
// written, so its numbers keep their literal.
func toolArguments(raw string) (json.RawMessage, error) {
	if strings.TrimSpace(raw) == "" {
		return json.RawMessage(`{}`), nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	var args map[string]json.RawMessage
	if err := dec.Decode(&args); err != nil || args == nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return nil, errors.New("--args must be one JSON object")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(raw)); err != nil {
		return nil, errors.New("--args must be one JSON object")
	}
	return compact.Bytes(), nil
}

// printToolOutput prints the output of an mcp.call step as JSON, with
// every control character escaped, so that an MCP server's text cannot
// move the cursor or recolor the terminal and no value is lost. It fails
// when the output holds an error.
func printToolOutput(out io.Writer, output json.RawMessage) error {
	if len(output) == 0 {
		output = json.RawMessage(`{}`)
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, output, "", "  "); err != nil {
		return fmt.Errorf("the server sent an output that is no JSON: %w", err)
	}
	buf.WriteByte('\n')
	if _, err := io.WriteString(out, escapeControls(buf.String())); err != nil {
		return err
	}
	var result struct {
		Error *struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"error"`
		IsError bool `json:"is_error"`
	}
	_ = json.Unmarshal(output, &result)
	if result.Error != nil {
		return fmt.Errorf("%s: %s", printable(result.Error.Kind), printable(result.Error.Message))
	}
	if result.IsError {
		return errors.New("the tool reported an error")
	}
	return nil
}

// escapeControls writes each control character that the JSON encoder
// leaves as is, DEL and the C1 range, as its \u escape. In encoded JSON
// such a character occurs only inside a string, where the escape stands
// for it exactly.
func escapeControls(encoded string) string {
	var b strings.Builder
	for _, r := range encoded {
		if unicode.IsControl(r) && r >= unicode.MaxASCII {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
