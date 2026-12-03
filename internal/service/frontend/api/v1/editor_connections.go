// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// connectionField is one field of a DAG that names a connection.
type connectionField struct {
	// ref is the connection as this field alone declares it.
	ref      ir.ConnectionRef
	consumer string
	// label names the field's owner in messages, such as step "fetch".
	label     string
	stepName  string
	stepPath  string
	fieldPath string
}

// connectionIssues returns one warning for each connection that dag
// declares and its workspace lacks, for each that fails the admission
// checks, and for each field that names a connection of a provider the
// field cannot use. It reads the record of each connection dag declares
// once, and no token state. It reports nothing while connections are off,
// when dag declares none, or when the caller has no role in the workspace.
func (a *API) connectionIssues(ctx context.Context, dag *ir.DAG) []api.ValidationIssue {
	if dag == nil || len(dag.Connections) == 0 || !a.ConnectionsEnabled() || a.connectionStore == nil {
		return nil
	}
	fields := connectionFields(dag)
	label, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	if state == workspace.WorkspaceLabelInvalid {
		issues := make([]api.ValidationIssue, 0, len(dag.Connections))
		for _, ref := range dag.Connections {
			issues = append(issues, connectionIssue(firstField(fields, ref.Name), fmt.Sprintf(
				"connection %q: the DAG's workspace labels name no single valid workspace", ref.Name)))
		}
		return issues
	}
	ws := secretpkg.NormalizeWorkspace(label)
	// The result reveals which connections the workspace has.
	if role, ok, err := a.effectiveRoleForWorkspace(ctx, ws); err != nil || !ok || !role.IsSet() {
		return nil
	}
	var issues []api.ValidationIssue
	byName := make(map[string]*connection.Connection, len(dag.Connections))
	for _, ref := range dag.Connections {
		conn, err := a.connectionStore.Get(ctx, connection.Key{Workspace: ws, Name: ref.Name})
		switch {
		case err == nil:
			byName[ref.Name] = conn
		case errors.Is(err, connection.ErrNotFound):
			issues = append(issues, connectionIssue(firstField(fields, ref.Name), missingConnectionMessage(ref, ws)))
		default:
			// A record that cannot be read is skipped; the others are still
			// checked.
			logger.Warn(ctx, "Failed to read a connection of a validated DAG", tag.Name(ref.Name), tag.Error(err))
		}
	}
	for _, field := range fields {
		conn := byName[field.ref.Name]
		if conn == nil {
			continue
		}
		if !connectionFits(field.consumer, conn.Provider) {
			issues = append(issues, connectionIssue(&field, fmt.Sprintf(
				"connection %q is an %s connection, whose token is only for its MCP server; use an %s connection",
				field.ref.Name, connection.ProviderMCP, connection.ProviderOAuth2)))
		}
		// Each step is checked with its own server and URL, so a failure
		// names the step that caused it. Mail accounts are checked at use.
		if field.consumer == spec.ConnectionConsumerMail {
			continue
		}
		if err := conn.Admit(ctx, a.connectionStore, field.ref.Servers, field.ref.Origins); err != nil {
			issues = append(issues, connectionIssue(&field, err.Error()))
		}
	}
	return issues
}

// oauthBlockDeprecation is what the editor says of each mail oauth block.
const oauthBlockDeprecation = "the oauth block is deprecated, and keeps working; name a connection with connection:, and move the block's refresh token into one with 'dagu connection import'"

// oauthBlockIssues returns one warning for each mail oauth block that the
// DAG's source holds: in a mail account, by address, then in smtp. Blocks
// of a base config are not in the source, so they get none. It reports
// nothing while connections are off.
func (a *API) oauthBlockIssues(source string) []api.ValidationIssue {
	if !a.ConnectionsEnabled() {
		return nil
	}
	doc := firstDocument([]byte(source))
	var fields []connectionField
	accounts, _ := doc["mail_accounts"].(map[string]any)
	for _, address := range slices.Sorted(maps.Keys(accounts)) {
		if account, ok := accounts[address].(map[string]any); ok && account["oauth"] != nil {
			fields = append(fields, connectionField{
				label:     fmt.Sprintf("mail account %q", address),
				fieldPath: "mail_accounts[" + jsonQuote(address) + "].oauth",
			})
		}
	}
	if smtp, ok := doc["smtp"].(map[string]any); ok && smtp["oauth"] != nil {
		fields = append(fields, connectionField{label: "smtp", fieldPath: "smtp.oauth"})
	}
	issues := make([]api.ValidationIssue, 0, len(fields))
	for i := range fields {
		issues = append(issues, connectionIssue(&fields[i], oauthBlockDeprecation))
	}
	return issues
}

// connectionFits reports whether consumer can use a connection of
// provider. An mcp connection's token is issued for its MCP server, so only
// mcp.call and a connection secret take it.
func connectionFits(consumer string, provider connection.Provider) bool {
	switch consumer {
	case spec.ConnectionConsumerHTTP, spec.ConnectionConsumerMail:
		return provider != connection.ProviderMCP
	default:
		return true
	}
}

// missingConnectionMessage says that ws lacks ref's connection and what
// fails because of it.
func missingConnectionMessage(ref ir.ConnectionRef, ws string) string {
	where := fmt.Sprintf("workspace %q", ws)
	if ws == secretpkg.GlobalWorkspace {
		where = "the connections of DAGs without a workspace label"
	}
	effect := "a run fails before its first step"
	if ref.CheckAtUse {
		effect = "mail sent through it fails"
	}
	return fmt.Sprintf("connection %q is not in %s; %s", ref.Name, where, effect)
}

// connectionIssue returns a warning with message, located at field when
// field is not nil.
func connectionIssue(field *connectionField, message string) api.ValidationIssue {
	issue := api.ValidationIssue{
		Severity: api.ValidationIssueSeverityWarning,
		Source:   api.ValidationIssueSourceConnection,
		Message:  message,
	}
	if field == nil {
		return issue
	}
	issue.Message = field.label + ": " + message
	issue.FieldPath = ptrOf(field.fieldPath)
	if field.stepPath != "" {
		issue.StepName = ptrOf(field.stepName)
		issue.StepPath = ptrOf(field.stepPath)
	}
	return issue
}

// firstField returns the first of fields that names the connection name, or
// nil.
func firstField(fields []connectionField, name string) *connectionField {
	i := slices.IndexFunc(fields, func(f connectionField) bool { return f.ref.Name == name })
	if i < 0 {
		return nil
	}
	return &fields[i]
}

// connectionFields returns the fields of dag that name a connection: those
// of its steps, foreach bodies, and handlers in editor order, then its
// secrets, then its mail accounts by address, then its smtp.
func connectionFields(dag *ir.DAG) []connectionField {
	var fields []connectionField
	var visit func(step *ir.Step, stepPath, path string)
	visit = func(step *ir.Step, stepPath, path string) {
		if consumer, ref, ok := spec.StepConnection(*step); ok {
			fields = append(fields, connectionField{
				ref: ref, consumer: consumer, label: fmt.Sprintf("step %q", step.Name),
				stepName: step.Name, stepPath: stepPath, fieldPath: path + ".with.connection",
			})
		}
		if step.Foreach != nil {
			for i := range step.Foreach.Steps {
				visit(&step.Foreach.Steps[i], stepPath, fmt.Sprintf("%s.foreach.steps[%d]", path, i))
			}
		}
	}
	for i := range dag.Steps {
		path := fmt.Sprintf("steps[%d]", i)
		visit(&dag.Steps[i], path, path)
	}
	for _, h := range handlerEvents {
		if step := h.step(&dag.HandlerOn); step != nil {
			visit(step, "handler_on."+h.event, "handler_on."+h.event)
		}
	}
	for i, sec := range dag.Secrets {
		if sec.Provider == secretref.ProviderConnection {
			fields = append(fields, connectionField{
				ref: ir.ConnectionRef{Name: sec.Key}, consumer: spec.ConnectionConsumerSecret,
				label: fmt.Sprintf("secret %q", sec.Name), fieldPath: fmt.Sprintf("secrets[%d].key", i),
			})
		}
	}
	for _, address := range slices.Sorted(maps.Keys(dag.MailAccounts)) {
		if account := dag.MailAccounts[address]; account != nil && account.Connection != "" {
			fields = append(fields, connectionField{
				ref: ir.ConnectionRef{Name: account.Connection}, consumer: spec.ConnectionConsumerMail,
				label:     fmt.Sprintf("mail account %q", address),
				fieldPath: "mail_accounts[" + jsonQuote(address) + "].connection",
			})
		}
	}
	if dag.SMTP != nil && dag.SMTP.Connection != "" {
		fields = append(fields, connectionField{
			ref: ir.ConnectionRef{Name: dag.SMTP.Connection}, consumer: spec.ConnectionConsumerMail,
			label: "smtp", fieldPath: "smtp.connection",
		})
	}
	return fields
}

// jsonQuote returns s as a JSON string, the form a field path gives a key
// that holds a dot.
func jsonQuote(s string) string {
	// Marshaling a string never fails.
	b, _ := json.Marshal(s)
	return string(b)
}
