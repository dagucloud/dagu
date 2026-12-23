// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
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
	// inherited is the attempt of a CLI that names no connection and takes
	// ref's as llm.connection, or nil.
	inherited *agentcli.ModelConnection
	// label names the field's owner in messages, such as step "fetch".
	label     string
	stepName  string
	stepPath  string
	fieldPath string
}

// connectionIssues returns one warning for each connection that dag
// declares and its owner lacks, for each that fails the admission checks,
// and for each field that names a connection of a provider the field
// cannot use, located in doc, the DAG's first YAML document. The owner is
// the API's namespace while namespaces are on, and otherwise the DAG's
// workspace. It reads the record of each connection dag declares once, and
// no token state. It reports nothing while connections are off, when dag
// declares none, or when the caller has no role in the owner.
func (a *API) connectionIssues(ctx context.Context, dag *ir.DAG, doc map[string]any) []api.ValidationIssue {
	if dag == nil || !a.ConnectionsEnabled() || a.connectionStore == nil {
		return nil
	}
	// An attempt that names no connection takes llm.connection only under
	// ai.require_connections, so only then is the connection it can take
	// checked.
	required := a.config != nil && a.config.AI.RequireConnections
	refs := dag.Connections
	for _, ref := range dag.InheritedConnections {
		if required && !slices.ContainsFunc(refs, func(r ir.ConnectionRef) bool { return r.Name == ref.Name }) {
			refs = append(slices.Clip(refs), ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	fields := connectionFields(dag, doc, required)
	ws, ok := a.dagConnectionOwner(dag)
	if !ok {
		issues := make([]api.ValidationIssue, 0, len(refs))
		for _, ref := range refs {
			issues = append(issues, connectionIssue(firstField(fields, ref.Name), fmt.Sprintf(
				"connection %q: the DAG's workspace labels name no single valid workspace", ref.Name)))
		}
		return issues
	}
	// The result reveals which connections the owner has.
	if role, ok, err := a.effectiveRoleForWorkspace(ctx, ws); err != nil || !ok || !role.IsSet() {
		return nil
	}
	var issues []api.ValidationIssue
	byName := make(map[string]*connection.Connection, len(refs))
	for _, ref := range refs {
		conn, err := a.connectionStore.Get(ctx, connection.Key{Workspace: ws, Name: ref.Name})
		switch {
		case err == nil:
			byName[ref.Name] = conn
		case errors.Is(err, connection.ErrNotFound):
			issues = append(issues, connectionIssue(firstField(fields, ref.Name), a.missingConnectionMessage(ref, ws)))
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
		if field.inherited != nil {
			if _, err := conn.ProtocolFor(spec.RefConsumer(field.consumer)); err != nil {
				issues = append(issues, connectionIssue(&field, spec.InheritedConnectionRequired(*field.inherited, err).Error()))
			}
			continue
		}
		if !connectionFits(field.consumer, conn.Provider) {
			issues = append(issues, connectionIssue(&field, fmt.Sprintf(
				"connection %q is an %s connection, whose token is only for its MCP server; use an %s connection",
				field.ref.Name, connection.ProviderMCP, connection.ProviderOAuth2)))
		}
		// Each step is checked with its own server and URL, so a failure
		// names the step that caused it. Mail accounts are checked at use,
		// where a connection without a token fails.
		if field.consumer == spec.ConnectionConsumerMail {
			if err := conn.Provider.NoToken(); err != nil {
				issues = append(issues, connectionIssue(&field, fmt.Sprintf("connection %q: %v", field.ref.Name, err)))
			}
			continue
		}
		if err := conn.Admit(ctx, a.connectionStore, []connection.Consumer{spec.RefConsumer(field.consumer)}, field.ref.Servers, field.ref.Origins); err != nil {
			issues = append(issues, connectionIssue(&field, err.Error()))
		}
	}
	return append(issues, protocolEffortIssues(dag, required, byName)...)
}

// protocolEffortIssues returns a warning for each attempt of dag on a model
// connection of byName whose CLI does not accept its effort level on the
// protocol of the connection, which admission refuses. Each names its step
// and key. With inherit, an attempt that takes llm.connection counts too.
func protocolEffortIssues(dag *ir.DAG, inherit bool, byName map[string]*connection.Connection) []api.ValidationIssue {
	var issues []api.ValidationIssue
	for _, err := range spec.ProtocolEffortErrors(dag, inherit, func(use agentcli.ModelConnection) (connection.Protocol, error) {
		conn := byName[use.Name]
		if conn == nil {
			// The check of the missing or unread record reports it.
			return "", connection.ErrNotFound
		}
		return conn.ProtocolFor(spec.RefConsumer(use.Provider))
	}) {
		issues = append(issues, connectionIssue(nil, err.Error()))
	}
	return issues
}

// requiredConnectionIssues returns a warning for each error of
// missingModelConnections.
func (a *API) requiredConnectionIssues(dag *ir.DAG) []api.ValidationIssue {
	var issues []api.ValidationIssue
	for _, err := range a.missingModelConnections(dag) {
		issues = append(issues, connectionIssue(nil, err.Error()))
	}
	return issues
}

// missingModelConnections returns an error for each model step of dag that
// ai.require_connections refuses at admission (Spec 093 "Policy"). Each
// names its step and key.
func (a *API) missingModelConnections(dag *ir.DAG) []error {
	if dag == nil || a.config == nil || !a.config.AI.RequireConnections {
		return nil
	}
	return spec.MissingModelConnections(dag)
}

// dagConnectionOwner returns the owner of the connections that a run of dag
// uses: the API's namespace while namespaces are on, and otherwise the DAG's
// workspace, secretpkg.GlobalWorkspace for a DAG without the label. It
// reports false when the DAG's workspace labels name no single valid
// workspace.
func (a *API) dagConnectionOwner(dag *ir.DAG) (string, bool) {
	if namespace := a.connectionNamespace(); namespace != "" {
		return namespace, true
	}
	label, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	return secretpkg.NormalizeWorkspace(label), state != workspace.WorkspaceLabelInvalid
}

// oauthBlockDeprecations are what the editor says of a mail oauth block,
// keyed by the block's provider. A provider that no connection replaces
// yet, such as google_service_account, has none.
var oauthBlockDeprecations = map[string]string{
	oauthconfig.ProviderGoogleRefresh:    oauthRefreshDeprecation,
	oauthconfig.ProviderMicrosoftRefresh: oauthRefreshDeprecation,
	oauthconfig.ProviderMicrosoft: "the oauth block is deprecated, and keeps working; " +
		"name an oauth2 connection with the client_credentials grant with connection: instead",
}

const oauthRefreshDeprecation = "the oauth block is deprecated, and keeps working; " +
	"move its refresh token into a connection with 'dagu connection import', and name the connection with connection: instead"

// gmailAPIDeprecation replaces oauthRefreshDeprecation for a google mail
// account, which reads mail through the Gmail API with its oauth block but
// over IMAP with a connection. Its token may lack the scope IMAP needs, and
// an import asks for no new consent.
const gmailAPIDeprecation = "the oauth block is deprecated, and keeps working; " +
	"a connection reads this account over IMAP and SMTP, which need the https://mail.google.com/ scope: " +
	"move the refresh token into a connection with 'dagu connection import' only when it was granted that scope, " +
	"otherwise add a connection that asks for it, and name the connection with connection: instead"

// oauthBlockIssues returns one warning for each mail oauth block of doc, the
// DAG's first YAML document, whose provider a connection replaces: in a mail
// account, by address, then in smtp. Blocks of a base config or a later
// document get none. It reports nothing while connections are off.
func (a *API) oauthBlockIssues(doc map[string]any) []api.ValidationIssue {
	if !a.ConnectionsEnabled() {
		return nil
	}
	var issues []api.ValidationIssue
	accounts, _ := doc["mail_accounts"].(map[string]any)
	for _, address := range slices.Sorted(maps.Keys(accounts)) {
		account, _ := accounts[address].(map[string]any)
		message, ok := oauthBlockDeprecations[stringField(account["oauth"], "provider")]
		if !ok {
			continue
		}
		if message == oauthRefreshDeprecation && stringField(account, "provider") == ir.MailProviderGoogle {
			message = gmailAPIDeprecation
		}
		issues = append(issues, connectionIssue(&connectionField{
			label:     fmt.Sprintf("mail account %q", address),
			fieldPath: "mail_accounts[" + jsonQuote(address) + "].oauth",
		}, message))
	}
	smtp, _ := doc["smtp"].(map[string]any)
	provider := stringField(smtp["oauth"], "provider")
	if message, ok := oauthBlockDeprecations[provider]; ok {
		// An oauth block implies its provider's host, which smtp with a
		// connection must name.
		if dest, err := oauthconfig.SMTPDestination(provider); err == nil && stringField(smtp, "host") == "" {
			message += fmt.Sprintf(", and set host: %s, which the oauth block implied", dest.Host)
		}
		issues = append(issues, connectionIssue(&connectionField{label: "smtp", fieldPath: "smtp.oauth"}, message))
	}
	return issues
}

// stringField returns the trimmed string at key of node, a YAML mapping, or
// "".
func stringField(node any, key string) string {
	m, _ := node.(map[string]any)
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

// mailAccountKeys maps each mail account address of doc, normalized as the
// spec normalizes it, to its key as written, which a field path names.
func mailAccountKeys(doc map[string]any) map[string]string {
	accounts, _ := doc["mail_accounts"].(map[string]any)
	keys := make(map[string]string, len(accounts))
	for key := range accounts {
		keys[strings.ToLower(strings.TrimSpace(key))] = key
	}
	return keys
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

// missingConnectionMessage says that ws, a workspace or the API's namespace,
// lacks ref's connection and what fails because of it.
func (a *API) missingConnectionMessage(ref ir.ConnectionRef, ws string) string {
	where := fmt.Sprintf("workspace %q", ws)
	switch {
	case ws == a.connectionNamespace():
		where = fmt.Sprintf("namespace %q", ws)
	case ws == secretpkg.GlobalWorkspace:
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

// connectionFields returns the fields of dag that name a connection: its
// identity, then those of its steps, foreach bodies, and handlers in editor
// order, then its secrets, then its mail accounts by address, then its smtp.
// A mail account is named by its key in doc, the DAG's first YAML document,
// when doc has it, since the spec lowercases the address. With inherit, an
// attempt of a CLI that names no connection names llm.connection.
func connectionFields(dag *ir.DAG, doc map[string]any, inherit bool) []connectionField {
	keys := mailAccountKeys(doc)
	var fields []connectionField
	addIdentities := func(identities []ir.Identity, node map[string]any, owner connectionField) {
		for _, identity := range identities {
			if identity.Connection == "" {
				continue
			}
			field := owner
			field.ref = ir.ConnectionRef{Name: identity.Connection}
			field.consumer = connection.ConsumerIdentity
			// A list names the connection in one of its entries.
			entries, _ := node["identity"].([]any)
			if i := slices.Index(entries, any(identity.Connection)); i >= 0 {
				field.fieldPath += fmt.Sprintf("[%d]", i)
			}
			fields = append(fields, field)
		}
	}
	addIdentities(dag.Identities, doc, connectionField{label: "identity", fieldPath: "identity"})
	var visit func(step *ir.Step, stepPath, path string)
	visit = func(step *ir.Step, stepPath, path string) {
		addIdentities(step.Identities, docStep(doc, path), connectionField{
			label: fmt.Sprintf("step %q", step.Name), stepName: step.Name, stepPath: stepPath, fieldPath: path + ".identity",
		})
		if consumer, ref, ok := spec.StepConnection(*step); ok {
			fields = append(fields, connectionField{
				ref: ref, consumer: consumer, label: fmt.Sprintf("step %q", step.Name),
				stepName: step.Name, stepPath: stepPath, fieldPath: path + ".with.connection",
			})
		}
		for _, use := range spec.ChatConnections(*step) {
			fields = append(fields, connectionField{
				ref: ir.ConnectionRef{Name: use.Name}, consumer: connection.ChatCompletion.Name,
				label: fmt.Sprintf("step %q", step.Name), stepName: step.Name, stepPath: stepPath,
				fieldPath: chatConnectionPath(doc, path, use),
			})
		}
		for _, use := range agentcli.ModelConnections(*step, dag.Harnesses, dag.LLM, inherit) {
			field := connectionField{
				ref: ir.ConnectionRef{Name: use.Name}, consumer: use.Provider,
				label: fmt.Sprintf("step %q", step.Name), stepName: step.Name, stepPath: stepPath,
				fieldPath: harnessConnectionPath(doc, path, use),
			}
			if use.Inherited {
				field.inherited = &use
			}
			fields = append(fields, field)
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
		if sec.Identity != "" && sec.Identity != secretref.IdentityNone {
			fields = append(fields, connectionField{
				ref: ir.ConnectionRef{Name: sec.Identity}, consumer: connection.ConsumerIdentity,
				label: fmt.Sprintf("secret %q", sec.Name), fieldPath: fmt.Sprintf("secrets[%d].options.identity", i),
			})
		}
	}
	for _, address := range slices.Sorted(maps.Keys(dag.MailAccounts)) {
		if account := dag.MailAccounts[address]; account != nil && account.Connection != "" {
			key := cmp.Or(keys[address], address)
			fields = append(fields, connectionField{
				ref: ir.ConnectionRef{Name: account.Connection}, consumer: spec.ConnectionConsumerMail,
				label:     fmt.Sprintf("mail account %q", key),
				fieldPath: "mail_accounts[" + jsonQuote(key) + "].connection",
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

// chatConnectionPath returns the field that names use for the chat step at
// path: a key of the step in doc, the DAG's first YAML document, when the
// step's own block names it, and otherwise a key of the DAG-level llm
// block, which the step inherits.
func chatConnectionPath(doc map[string]any, path string, use spec.ChatModelConnection) string {
	step := docStep(doc, path)
	// An action step writes its keys under with, a type: chat step under llm.
	for _, key := range []string{"with", "llm"} {
		block, _ := step[key].(map[string]any)
		if _, own := block[use.Key]; own {
			return path + "." + key + "." + use.Key
		}
		// The entries of a model list name their own connections.
		if _, list := block["model"].([]any); list && strings.HasPrefix(use.Key, "model[") {
			return path + "." + key + "." + use.Key
		}
	}
	return "llm." + use.Key
}

// harnessConnectionPath returns the field that names use for the harness
// step at path: the key of the step's with, or of config for a type:
// harness step, in doc, the DAG's first YAML document, when the attempt sets
// it there, llm.connection when the attempt names none, and otherwise the
// key of the DAG-level harness block that the step inherits it from.
func harnessConnectionPath(doc map[string]any, path string, use agentcli.ModelConnection) string {
	if use.Inherited {
		return "llm." + ir.HarnessConnectionKey
	}
	key := ir.HarnessConnectionKey
	if use.Attempt > 0 {
		key = fmt.Sprintf("fallback[%d].%s", use.Attempt-1, ir.HarnessConnectionKey)
	}
	step := docStep(doc, path)
	for _, block := range []string{"with", "config"} {
		attempt, _ := step[block].(map[string]any)
		if use.Attempt > 0 {
			fallback, _ := attempt["fallback"].([]any)
			attempt = nil
			if use.Attempt <= len(fallback) {
				attempt, _ = fallback[use.Attempt-1].(map[string]any)
			}
		}
		if _, own := attempt[ir.HarnessConnectionKey]; own {
			return path + "." + block + "." + key
		}
	}
	return "harness." + key
}

// docStep returns the mapping of doc at path, such as steps[0],
// steps[0].foreach.steps[1], or handler_on.failure, or nil.
func docStep(doc map[string]any, path string) map[string]any {
	var node any = doc
	for segment := range strings.SplitSeq(path, ".") {
		name, index, indexed := strings.Cut(strings.TrimSuffix(segment, "]"), "[")
		m, _ := node.(map[string]any)
		node = m[name]
		if indexed {
			i, err := strconv.Atoi(index)
			list, _ := node.([]any)
			if err != nil || i < 0 || i >= len(list) {
				return nil
			}
			node = list[i]
		}
	}
	m, _ := node.(map[string]any)
	return m
}

// jsonQuote returns s as a JSON string, the form a field path gives a key
// that holds a dot.
func jsonQuote(s string) string {
	// Marshaling a string never fails.
	b, _ := json.Marshal(s)
	return string(b)
}
