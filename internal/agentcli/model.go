// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ModelAdapter runs a CLI on a model connection (Spec 093 "Adapters"). An
// attempt on a connection talks to a loopback relay of Spec 094 with the
// relay secret as its key, and loads no login and no settings but those of
// an empty config directory of its own.
type ModelAdapter struct {
	// Protocols are the protocols that the CLI accepts, in the order it
	// prefers them (Spec 093 "Choosing the Protocol").
	Protocols []connection.Protocol
	// Aliases are the model aliases that the CLI documents. Dagu passes an
	// alias to the CLI unchanged, and the CLI resolves it.
	Aliases []string
	// Efforts are the effort levels that the CLI accepts, from the lowest,
	// or nil when it accepts every level of Spec 093 "Keys".
	Efforts []string
	// ProtocolEfforts are the effort levels, from the lowest, that the CLI
	// accepts on a protocol where it accepts fewer than Efforts.
	ProtocolEfforts map[connection.Protocol][]string
	// Conflicts are the options that change the provider, base URL,
	// credential, or server of the CLI, which the connection decides
	// (Spec 093 "Keys"), named as the CLI spells them.
	Conflicts []string
	// HostCheck, when set, fails an attempt on a connection before its CLI
	// starts on the host, while the host has a configuration that the CLI
	// reads beside the adapter's and that can change the route of the CLI.
	// Its error names the configuration. It says nothing about a CLI in a
	// sandbox, which reads the files of the sandbox.
	HostCheck func() error
	// Use, when set, sets the options of an attempt on route: those that
	// pass the model and the effort level of route, which the options of the
	// attempt do not hold, and those that point the CLI at the relay.
	Use func(a *Attempt, route Route)
	// Environ returns env with the relay of route as the CLI's only route
	// and secret as its only credential, and configDir as its config
	// directory.
	Environ func(env []string, route Route, secret, configDir string) []string
	// Config, when set, returns the variables that hold the CLI's config
	// for route. The CLI's environment gets them after Environ.
	Config func(route Route) []string
	// Files, when set, returns the files of the CLI's config for route, by
	// name. They go in the config directory of the attempt, where the CLI
	// can also write.
	Files func(route Route) map[string][]byte
}

// Route is the route of one attempt on a model connection.
type Route struct {
	// Protocol is the protocol that the attempt uses on its connection.
	Protocol connection.Protocol
	// BaseURL is the address of the relay of the attempt.
	BaseURL string
	// Model is the model ID of the attempt, and Effort its effort level, or
	// "" for none.
	Model  string
	Effort string
	// Sandboxed tells that the CLI runs in a sandbox: the files that its
	// variables name are those of the sandbox, not of this host.
	Sandboxed bool
}

// effortLevels are the values of the key effort of harness.run and
// agent.run, from the lowest (Spec 093 "Keys").
var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// EffortLevels returns the values of the key effort of harness.run and
// agent.run, from the lowest (Spec 093 "Keys").
func EffortLevels() []string {
	return slices.Clone(effortLevels)
}

// EffortsOn returns the effort levels, from the lowest, that the CLI
// accepts on a model connection of protocol, or on one of its protocols
// when protocol is "": the levels of ProtocolEfforts on a protocol where it
// accepts fewer, and else Efforts, or every level when Efforts is nil.
func (m *ModelAdapter) EffortsOn(protocol connection.Protocol) []string {
	if levels, ok := m.ProtocolEfforts[protocol]; ok {
		return slices.Clone(levels)
	}
	if m.Efforts == nil {
		return slices.Clone(effortLevels)
	}
	return slices.Clone(m.Efforts)
}

// EffortError returns the error of raw, the key effort of an attempt of c
// on a model connection of protocol, or of any of its protocols when
// protocol is "", or nil. raw must be a level of Spec 093 "Keys" that c
// accepts there, and a level that c does not accept is effort_unsupported.
func (c *CLI) EffortError(raw any, protocol connection.Protocol) error {
	effort, _ := raw.(string)
	if !slices.Contains(effortLevels, effort) {
		return fmt.Errorf("effort must be one of %s", strings.Join(effortLevels, ", "))
	}
	levels := c.Model.EffortsOn(protocol)
	if slices.Contains(levels, effort) {
		return nil
	}
	accepted := "no effort level"
	if len(levels) > 0 {
		accepted = "the effort levels " + strings.Join(levels, ", ")
	}
	if protocol != "" {
		accepted += " on " + string(protocol)
	}
	return fmt.Errorf("effort_unsupported: the provider %q accepts %s", c.Name, accepted)
}

// relayKeyEnv holds the relay secret for a CLI whose config names the
// variable of its key, so the secret never appears in the CLI's arguments
// or config. An agent step gets no variable that starts with DAGU_.
const relayKeyEnv = "MODEL_RELAY_API_KEY"

// Consumer returns c as a consumer of a model connection, which accepts the
// protocols of its adapter, and none without one.
func (c *CLI) Consumer() connection.Consumer {
	consumer := connection.Consumer{Name: c.Name}
	if c.Model != nil {
		consumer.Protocols = c.Model.Protocols
	}
	return consumer
}

// Model returns the model adapter of the provider, or nil when it has none.
func (p Provider) Model() *ModelAdapter {
	if p.CLI == nil {
		return nil
	}
	return p.CLI.Model
}

// ModelConnection is the model connection that one attempt of a harness.run
// step uses.
type ModelConnection struct {
	// Attempt is 0 for the step's own provider and i+1 for its fallback[i].
	Attempt int
	// Provider is the CLI of the attempt, which consumes the connection.
	Provider string
	// Name is the connection's name.
	Name string
	// Model is the attempt's model, or llm.model of the DAG when the attempt
	// has no model key and llm.connection names the same connection. It is
	// empty when neither applies or the attempt's model is not a string.
	Model string
	// Inherited reports that the attempt names no connection and takes
	// llm.connection of the DAG, step 2 of the CLI order, which applies
	// only under ai.require_connections and only when the CLI accepts a
	// protocol of the connection.
	Inherited bool
}

// ModelConnections returns the model connections that step uses when it is
// a harness.run step, an agent.run step included, one for each attempt that
// uses one (Spec 093 "Keys"). An attempt whose provider has an adapter uses
// its own connection, or else, when inherit is set, llm.connection of
// dagLLM, the DAG-level block. A custom harness, a built-in CLI with no
// adapter, and a provider that is a reference use none.
//
// inherit is set by a caller that runs the step under ai.require_connections,
// and by one that declares or authorizes every connection that the step can
// use, whatever the policy of the process that runs it.
func ModelConnections(step ir.Step, defs ir.HarnessDefinitions, dagLLM *ir.LLMConfig, inherit bool) []ModelConnection {
	if step.ExecutorConfig.Type != "harness" {
		return nil
	}
	inherit = inherit && dagLLM != nil && dagLLM.Connection != ""
	var uses []ModelConnection
	for i, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
		provider, _ := attempt["provider"].(string)
		provider = strings.TrimSpace(provider)
		if strings.Contains(provider, "${") || Resolve(provider, defs).Model() == nil {
			continue
		}
		raw, own := attempt[ir.HarnessConnectionKey]
		if !own && !inherit {
			continue
		}
		use := ModelConnection{Attempt: i, Provider: provider, Inherited: !own}
		switch {
		case !own:
			use.Name = dagLLM.Connection
		// A value of another type is a load error; it still counts here, so
		// that no attempt runs beside it.
		case raw != nil:
			use.Name = fmt.Sprint(raw)
		}
		rawModel, ownModel := attempt["model"]
		use.Model, _ = rawModel.(string)
		if !ownModel && dagLLM != nil && dagLLM.Connection == use.Name && len(dagLLM.Models) == 0 {
			use.Model = dagLLM.Model
		}
		uses = append(uses, use)
	}
	return uses
}

// AttemptError returns the error of the model or the effort of attempt, the
// attempt of use, or nil (Spec 093 "Keys"). The load checks them, and
// set-up checks them again before the CLI starts.
func (use ModelConnection) AttemptError(attempt map[string]any) error {
	if use.Model == "" {
		return connection.MissingModel(use.Name)
	}
	if raw, ok := attempt["effort"]; ok {
		return registry[use.Provider].EffortError(raw, "")
	}
	return nil
}

// ConflictingOptions returns the sorted keys of attempt, the attempt of use,
// that conflict with its connection: an option of the CLI that its adapter
// lists in Conflicts, and managed for a CLI with a managed server, which
// never runs on a connection. A key set to false changes nothing.
func (use ModelConnection) ConflictingOptions(attempt map[string]any) []string {
	cli := registry[use.Provider]
	var keys []string
	for key, value := range attempt {
		if value != false && conflictsWithConnection(cli, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// conflictsWithConnection reports whether key, a key of an attempt of cli,
// conflicts with a model connection. A key that Dagu reads itself is no
// option of the CLI, whatever the CLI names its options.
func conflictsWithConnection(cli *CLI, key string) bool {
	if IsReservedKey(key) {
		return key == managedKey && cli.Harness.Managed != nil
	}
	return slices.Contains(cli.Model.Conflicts, optionName(key))
}

// OptionConflict is the option_conflict error of the option key of the
// attempt of use.
func (use ModelConnection) OptionConflict(key string) error {
	return fmt.Errorf("option_conflict: option %q changes the provider, base URL, credential, or server of %s, which connection %q decides", key, use.Provider, use.Name)
}

// ConflictingArgs returns the options in args, the arguments of args of the
// attempt of use, that conflict with its connection: a long option that its
// adapter lists in Conflicts, and each short option when the adapter lists
// any, since Dagu cannot tell which option a short option names.
func (use ModelConnection) ConflictingArgs(args []string) []string {
	conflicts := registry[use.Provider].Model.Conflicts
	if len(conflicts) == 0 {
		return nil
	}
	var options []string
	for _, arg := range args {
		option, ok := argOption(arg)
		if !ok {
			continue
		}
		if isShortOption(option) || slices.Contains(conflicts, optionName(strings.TrimPrefix(option, "--"))) {
			options = append(options, option)
		}
	}
	return options
}

// ArgConflict is the option_conflict error of option, an option that
// ConflictingArgs returns.
func (use ModelConnection) ArgConflict(option string) error {
	if isShortOption(option) {
		return fmt.Errorf("option_conflict: Dagu cannot tell whether the short option %q changes the provider, base URL, credential, or server of %s, which connection %q decides; pass its long form in args", option, use.Provider, use.Name)
	}
	return use.OptionConflict(option)
}

// ContainerConflict is the option_conflict error of a step that runs in a
// container and uses use, which no adapter supports there yet.
func (use ModelConnection) ContainerConflict() error {
	return fmt.Errorf("option_conflict: a harness.run step that runs in a container cannot use model connection %q yet", use.Name)
}

// LoopbackNoProxy adds 127.0.0.1 and localhost to NO_PROXY and no_proxy, so
// that a proxy of the deployment never gets a request for a loopback server
// of the attempt. It keeps the hosts of NO_PROXY in any letter case, as
// Windows reads it.
func LoopbackNoProxy(env []string) []string {
	var noProxy []string
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "NO_PROXY") {
			out = append(out, entry)
			continue
		}
		for item := range strings.SplitSeq(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				noProxy = append(noProxy, item)
			}
		}
	}
	for _, local := range []string{"127.0.0.1", "localhost"} {
		if !slices.Contains(noProxy, local) {
			noProxy = append(noProxy, local)
		}
	}
	list := strings.Join(noProxy, ",")
	return append(out, "NO_PROXY="+list, "no_proxy="+list)
}
