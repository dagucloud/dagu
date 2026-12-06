// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

const (
	stepFieldConnection = "connection"
	stepFieldServer     = "server"
	stepFieldURL        = "url"
)

// httpStepType is the executor of http.request, whose literal URL a run
// checks against the connection's bound hosts.
const httpStepType = "http"

// Connection consumers name the ways a DAG uses a connection. A worker
// reports the ones it runs, and a DAG is dispatched only to a worker that
// runs each one the DAG uses.
const (
	ConnectionConsumerMCP    = "mcp.call"
	ConnectionConsumerHTTP   = "http.request"
	ConnectionConsumerSecret = "secret"
	ConnectionConsumerMail   = "mail"
)

// connectionStepConsumers maps each executor whose with block takes a
// connection to its consumer.
var connectionStepConsumers = map[string]string{
	"mcp":        ConnectionConsumerMCP,
	httpStepType: ConnectionConsumerHTTP,
}

// SupportedConnectionConsumers returns every connection consumer this build
// runs.
func SupportedConnectionConsumers() []string {
	return []string{ConnectionConsumerHTTP, ConnectionConsumerMail, ConnectionConsumerMCP, ConnectionConsumerSecret}
}

// StepConnection returns the consumer of the connection that step names in
// with.connection, and the connection as step alone declares it: with the
// step's literal server and the origin of its literal http.request URL. ok
// is false when step names no connection.
func StepConnection(step ir.Step) (consumer string, ref ir.ConnectionRef, ok bool) {
	consumer, ok = connectionStepConsumers[step.ExecutorConfig.Type]
	if !ok {
		return "", ir.ConnectionRef{}, false
	}
	cfg := step.ExecutorConfig.Config
	name, ok := cfg[stepFieldConnection].(string)
	if !ok || name == "" {
		return "", ir.ConnectionRef{}, false
	}
	ref = ir.ConnectionRef{Name: name}
	if u, ok := cfg[stepFieldURL].(string); ok && step.ExecutorConfig.Type == httpStepType && !value.HasAnyReference(u) {
		ref.Origins = []string{urlOrigin(u)}
	}
	if server, ok := cfg[stepFieldServer].(string); ok && validateLiteralName(server) == nil {
		ref.Servers = []string{server}
	}
	return consumer, ref, true
}

// ConnectionConsumers returns the connection consumers that dag and its
// local DAGs use, sorted and each once. A DAG that declares no connection
// uses none.
func ConnectionConsumers(dag *ir.DAG) []string {
	var consumers []string
	add := func(consumer string) {
		if !slices.Contains(consumers, consumer) {
			consumers = append(consumers, consumer)
		}
	}
	var visit func(*ir.DAG)
	visit = func(dag *ir.DAG) {
		walkSteps(dag, func(step ir.Step, _ string) {
			consumer, ok := connectionStepConsumers[step.ExecutorConfig.Type]
			if !ok {
				return
			}
			if _, named := step.ExecutorConfig.Config[stepFieldConnection].(string); named {
				add(consumer)
			}
		})
		if slices.ContainsFunc(dag.Secrets, func(sec secretref.Ref) bool { return sec.Provider == secretref.ProviderConnection }) {
			add(ConnectionConsumerSecret)
		}
		// A run's DAG snapshot has neither mail accounts nor smtp, so the
		// fields count only when the YAML is loaded; the snapshot keeps
		// the connections that only they name, marked CheckAtUse.
		usesMail := slices.ContainsFunc(dag.Connections, func(ref ir.ConnectionRef) bool { return ref.CheckAtUse }) ||
			(dag.SMTP != nil && dag.SMTP.Connection != "")
		for _, account := range dag.MailAccounts {
			usesMail = usesMail || (account != nil && account.Connection != "")
		}
		if usesMail {
			add(ConnectionConsumerMail)
		}
		for _, child := range dag.LocalDAGs {
			if child != nil {
				visit(child)
			}
		}
	}
	visit(dag)
	slices.Sort(consumers)
	return consumers
}

// collectConnections records the connections that steps name in
// with.connection, including foreach bodies and handlers, that secrets of
// the connection provider name in key, and that mail accounts and smtp
// name. Each connection is listed once, with the consumers that name it,
// the servers that steps name beside it, and the origins of the literal
// http.request URLs that receive its token.
// Names and servers must be literals, so that a run checks them before any
// value is evaluated and building a DAG reads no connection record. A
// value that is not a string is left to the executor's config schema,
// which rejects it.
func (s *dagBuildState) collectConnections() {
	var refs []ir.ConnectionRef
	// indexOf returns the index of name's entry, adding the entry when it is
	// new, and records consumer on it.
	indexOf := func(name, consumer string) int {
		i := slices.IndexFunc(refs, func(ref ir.ConnectionRef) bool { return ref.Name == name })
		if i < 0 {
			i = len(refs)
			refs = append(refs, ir.ConnectionRef{Name: name})
		}
		if !slices.Contains(refs[i].Consumers, consumer) {
			refs[i].Consumers = append(refs[i].Consumers, consumer)
		}
		return i
	}
	walkSteps(s.result, func(step ir.Step, path string) {
		consumer, ok := connectionStepConsumers[step.ExecutorConfig.Type]
		if !ok {
			return
		}
		cfg := step.ExecutorConfig.Config
		name, ok := cfg[stepFieldConnection].(string)
		if !ok {
			return
		}
		path += ".with."
		if err := validateLiteralName(name); err != nil {
			s.errs = append(s.errs, ir.NewValidationError(path+stepFieldConnection, name, err))
			return
		}
		i := indexOf(name, consumer)
		// A URL that holds a reference is checked when the step sends it.
		if u, ok := cfg[stepFieldURL].(string); ok && step.ExecutorConfig.Type == httpStepType && !value.HasAnyReference(u) {
			if o := urlOrigin(u); !slices.Contains(refs[i].Origins, o) {
				refs[i].Origins = append(refs[i].Origins, o)
			}
		}
		server, ok := cfg[stepFieldServer].(string)
		if !ok {
			return
		}
		if err := validateLiteralName(server); err != nil {
			s.errs = append(s.errs, ir.NewValidationError(path+stepFieldServer, server, err))
			return
		}
		if !slices.Contains(refs[i].Servers, server) {
			refs[i].Servers = append(refs[i].Servers, server)
		}
	})
	for i, sec := range s.result.Secrets {
		if sec.Provider != secretref.ProviderConnection {
			continue
		}
		if err := validateLiteralName(sec.Key); err != nil {
			s.errs = append(s.errs, ir.NewValidationError(fmt.Sprintf("secrets[%d].key", i), sec.Key, err))
			continue
		}
		indexOf(sec.Key, ConnectionConsumerSecret)
	}
	// The connection of a mail account or of smtp is checked when mail is
	// sent through it, so a DAG that never does runs without it. The
	// account and smtp parsers have checked the name.
	addAtUse := func(name string) {
		if name == "" {
			return
		}
		if !slices.ContainsFunc(refs, func(ref ir.ConnectionRef) bool { return ref.Name == name }) {
			refs = append(refs, ir.ConnectionRef{Name: name, CheckAtUse: true})
		}
		indexOf(name, ConnectionConsumerMail)
	}
	for _, address := range slices.Sorted(maps.Keys(s.result.MailAccounts)) {
		if account := s.result.MailAccounts[address]; account != nil {
			addAtUse(account.Connection)
		}
	}
	if s.result.SMTP != nil {
		addAtUse(s.result.SMTP.Connection)
	}
	s.result.Connections = refs
}

// urlOrigin returns the lowercased scheme and host of the URL raw, which
// is all that admission checks, or raw itself when it does not parse, so
// that admission reports it.
func urlOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return raw
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// validateLiteralName reports whether name is a literal connection or
// service name.
func validateLiteralName(name string) error {
	if value.HasAnyReference(name) {
		return fmt.Errorf("%q must be a literal name, not a reference", name)
	}
	if connection.ValidateName(name) != nil {
		return fmt.Errorf("%q must be up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit", name)
	}
	return nil
}
