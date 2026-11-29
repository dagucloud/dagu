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
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

const (
	// confirmationRequired is the error kind of a call whose server asked
	// to confirm the action where no person can answer, as mcp.call names
	// it.
	confirmationRequired = "confirmation_required"
	// emptyString is what a person types for an empty string, since an
	// empty answer leaves an optional field out.
	emptyString = `""`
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
			_, _ = c.client.answerConnectionToolCall(cctx, c.workspace, name, call,
				api.ConnectionToolCallAnswer{Action: api.ConnectionToolCallAnswerActionCancel})
			return nil, err
		}
	}
	return c.client.answerConnectionToolCall(ctx, c.workspace, name, call, answer)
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
	hint := kind
	switch {
	case kind == "array":
		hint = "comma-separated: " + strings.Join(choices(mapField(field, "items")), "|")
	case len(options) > 0:
		hint = strings.Join(options, "|")
	case kind == "string":
		hint = `string, "" for an empty one`
	}
	if desc := stringField(field, "description"); desc != "" {
		c.term.printf("  %s\n", printable(firstLine(desc)))
	}
	suffix := ""
	if !required {
		suffix = ", optional"
	}
	c.term.printf("%s (%s%s): ", label, printable(hint), suffix)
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
	return fieldValue(kind, answer, options, choices(mapField(field, "items")))
}

// fieldValue returns the value of answer for a field of kind. A string or
// an array item must be one of options or items, when the field names any.
func fieldValue(kind, answer string, options, items []string) (any, error) {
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
	case "array":
		var picked []any
		for item := range strings.SplitSeq(answer, ",") {
			item = strings.TrimSpace(item)
			if len(items) > 0 && !slices.Contains(items, item) {
				return nil, invalidAnswer("answer from " + strings.Join(items, ", "))
			}
			picked = append(picked, item)
		}
		return picked, nil
	}
	if answer == emptyString {
		answer = ""
	}
	if len(options) > 0 && !slices.Contains(options, answer) {
		return nil, invalidAnswer("answer one of " + strings.Join(options, ", "))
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

// withoutControls drops control characters from every string value in v,
// other than the tab and line breaks that JSON escapes. In an object key,
// such a character is written as its \u escape instead, so that two keys
// stay apart.
func withoutControls(v any) any {
	switch t := v.(type) {
	case string:
		return mapControls(t, func(rune) string { return "" })
	case []any:
		for i := range t {
			t[i] = withoutControls(t[i])
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			key := mapControls(k, func(r rune) string { return fmt.Sprintf(`\u%04x`, r) })
			out[key] = withoutControls(e)
		}
		return out
	}
	return v
}

// mapControls replaces each control character of s, other than the tab and
// line breaks, with what replace returns.
func mapControls(s string, replace func(rune) string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			b.WriteString(replace(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
