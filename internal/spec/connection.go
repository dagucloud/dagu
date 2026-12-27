// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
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
	// ConnectionConsumerModel is a step that uses a model connection, whose
	// requests go through the model gateway (Spec 094 "Version Check"). An
	// attempt of a CLI on a model connection, which its adapter points at
	// the gateway, is also the consumer model.<cli>.
	ConnectionConsumerModel = "model"
	// ConnectionConsumerAgentRun is an agent.run step, which a worker runs
	// under the contract of Spec 091, "agent.run on a worker". A DAG uses it
	// with or without a connection. The step also uses the consumer of its
	// provider: agent.run.<cli> for a built-in CLI, and agent.run.harness
	// for an entry of harnesses.
	ConnectionConsumerAgentRun = "agent.run"
	// ConnectionConsumerChat is a chat step, whose turns a worker reads and
	// keeps through the coordinator (Spec 114, "Chat steps on workers"). A
	// DAG uses it with or without a connection.
	ConnectionConsumerChat = "chat"
	// ConnectionConsumerSandbox is a sandboxed step (Spec 117, "Workers"). A
	// worker runs it only while the check of its host found that it starts
	// sandboxes, so SupportedConnectionConsumers leaves it out. A DAG uses
	// it with or without a connection.
	ConnectionConsumerSandbox = "sandbox"
	// ConnectionConsumerHold is a held step (Spec 118), which a worker must not
	// start. No DAG uses it, only a run that continues with such a step.
	ConnectionConsumerHold = "hold"
	// ConnectionConsumerLiveRetry is a retry of a step in a child run while the root
	// run is running, for which a worker also runs the steps that the failure blocked.
	ConnectionConsumerLiveRetry = "live_retry"
)

// agentRunHarnessConsumer is the consumer of an agent.run step whose
// provider is an entry of harnesses.
const agentRunHarnessConsumer = ConnectionConsumerAgentRun + ".harness"

// connectionStepConsumers maps each executor whose with block takes a
// connection to its consumer.
var connectionStepConsumers = map[string]string{
	"mcp":        ConnectionConsumerMCP,
	httpStepType: ConnectionConsumerHTTP,
}

// SupportedConnectionConsumers returns every connection consumer this build
// runs. A worker of this build sends its model requests through the
// coordinator's gateway, so it runs ConnectionConsumerModel, runs the
// adapter of each CLI that has one, so it runs the consumer of each, runs
// agent.run steps of every provider, so it runs ConnectionConsumerAgentRun
// and the consumer of each provider, and serves the MCP gateway through the
// coordinator, to chat.completion steps and to each CLI that reaches it, so
// it runs ConnectionConsumerMCPServers and the consumer of each such CLI.
// It runs the turns of chat steps through the coordinator, so it runs
// ConnectionConsumerChat. It keeps held steps from starting, so it runs
// ConnectionConsumerHold, and takes ConnectionConsumerLiveRetry.
func SupportedConnectionConsumers() []string {
	consumers := []string{
		ConnectionConsumerAgentRun, agentRunHarnessConsumer, ConnectionConsumerHTTP, ConnectionConsumerMail, ConnectionConsumerMCP,
		ConnectionConsumerModel, ConnectionConsumerSecret, ConnectionConsumerMCPServers, ConnectionConsumerChat,
		ConnectionConsumerHold, ConnectionConsumerLiveRetry,
	}
	for _, cli := range agentcli.All() {
		consumers = append(consumers, agentRunConsumer(cli.Name, agentcli.Provider{Name: cli.Name, CLI: cli}.Type()))
		if cli.Model != nil {
			consumers = append(consumers, modelAdapterConsumer(cli.Name))
		}
		if cli.ReachesGateway() {
			consumers = append(consumers, mcpAdapterConsumer(cli.Name))
		}
	}
	return consumers
}

// agentRunConsumer returns the worker consumer of an agent.run step whose
// provider selects agent.
func agentRunConsumer(provider string, agent ir.AgentType) string {
	if agent == ir.AgentCustom || agent == ir.AgentACP {
		return agentRunHarnessConsumer
	}
	return ConnectionConsumerAgentRun + "." + provider
}

// IsAgentRunConsumer reports whether consumer is ConnectionConsumerAgentRun
// or the consumer of the provider of an agent.run step.
func IsAgentRunConsumer(consumer string) bool {
	return consumer == ConnectionConsumerAgentRun || strings.HasPrefix(consumer, ConnectionConsumerAgentRun+".")
}

// modelAdapterConsumer returns the worker consumer of an attempt of the CLI
// named cli on a model connection.
func modelAdapterConsumer(cli string) string {
	return ConnectionConsumerModel + "." + cli
}

// mcpAdapterConsumer returns the worker consumer of an attempt of the CLI
// named cli in a step with mcp_servers, which reaches the MCP gateway of the
// attempt through its loopback listener (Spec 095 "On a Worker").
func mcpAdapterConsumer(cli string) string {
	return ConnectionConsumerMCPServers + "." + cli
}

// RefConsumer returns the consumer that name, a consumer of a connection
// reference, is: chat.completion and a CLI with a model adapter are model
// consumers, and every other name is not.
func RefConsumer(name string) connection.Consumer {
	if name == connection.ChatCompletion.Name {
		return connection.ChatCompletion
	}
	if cli, ok := agentcli.Lookup(name); ok {
		return cli.Consumer()
	}
	return connection.Consumer{Name: name}
}

// RefConsumers returns the consumers of the names of a connection reference.
func RefConsumers(names []string) []connection.Consumer {
	consumers := make([]connection.Consumer, len(names))
	for i, name := range names {
		consumers[i] = RefConsumer(name)
	}
	return consumers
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

// ChatModelConnection is a model connection that a chat.completion step
// uses.
type ChatModelConnection struct {
	Name string
	// Key is the key of the step's llm block that names it: connection, or
	// model[i].connection for the model entry at index i.
	Key string
}

// ChatConnections returns the model connections that step uses when it is
// a chat.completion step, in the order it tries its models, once for each
// model. A connection of an llm block is used only without a model list,
// as a model list names its own (Spec 093 "Keys").
func ChatConnections(step ir.Step) []ChatModelConnection {
	if step.ExecutorConfig.Type != ir.ExecutorTypeChat || step.LLM == nil {
		return nil
	}
	if len(step.LLM.Models) == 0 {
		if step.LLM.Connection == "" {
			return nil
		}
		return []ChatModelConnection{{Name: step.LLM.Connection, Key: stepFieldConnection}}
	}
	var uses []ChatModelConnection
	for i, model := range step.LLM.Models {
		if model.Connection != "" {
			uses = append(uses, ChatModelConnection{Name: model.Connection, Key: fmt.Sprintf("model[%d].connection", i)})
		}
	}
	return uses
}

// ConnectionConsumers returns the connection consumers that dag and its
// local DAGs use, sorted and each once. A DAG that declares no connection
// uses none but the consumers of its agent.run, chat, and sandboxed steps,
// and that of the key identity, which stands for a worker that can read the
// key. The snapshot of a run uses the same consumers as the DAG that its
// YAML loads to.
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
			if len(ChatConnections(step)) > 0 {
				add(ConnectionConsumerModel)
			}
			if run := step.AgentRun; run != nil {
				add(ConnectionConsumerAgentRun)
				add(agentRunConsumer(run.Provider, run.Agent))
				for _, entry := range run.Fallback {
					add(agentRunConsumer(entry.Provider, entry.Agent))
				}
			}
			if step.MCPServers() != nil {
				add(ConnectionConsumerMCPServers)
				for _, provider := range mcpServerCLIs(step) {
					for _, cli := range agentcli.All() {
						// A provider that is a reference, which only
						// harness.run takes, names its CLI only when the
						// step starts, so it needs every CLI whose
						// harness.run attempts reach the gateway.
						_, err := agentcli.Provider{Name: cli.Name, CLI: cli}.HarnessMCP()
						if (cli.Name == provider && cli.ReachesGateway()) || (strings.Contains(provider, "${") && err == nil) {
							add(mcpAdapterConsumer(cli.Name))
						}
					}
				}
			}
			consumer, ok := connectionStepConsumers[step.ExecutorConfig.Type]
			if !ok {
				return
			}
			if _, named := step.ExecutorConfig.Config[stepFieldConnection].(string); named {
				add(consumer)
			}
		})
		if dag.HasChatSteps() {
			add(ConnectionConsumerChat)
		}
		if dag.HasSandboxedStep() {
			add(ConnectionConsumerSandbox)
		}
		if hasIdentityKey(dag) {
			add(connection.ConsumerIdentity)
		}
		if slices.ContainsFunc(dag.Secrets, func(sec secretref.Ref) bool { return sec.Provider == secretref.ProviderConnection }) {
			add(ConnectionConsumerSecret)
		}
		// A run's DAG snapshot has no harnesses, mail accounts, or smtp, so
		// the CLIs on a model connection and mail come from the references,
		// which the load made with them.
		for _, ref := range slices.Concat(dag.Connections, dag.InheritedConnections) {
			for _, name := range ref.Consumers {
				if name == ConnectionConsumerMail {
					add(ConnectionConsumerMail)
				} else if _, isCLI := agentcli.Lookup(name); isCLI {
					add(ConnectionConsumerModel)
					add(modelAdapterConsumer(name))
				}
			}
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

// hasIdentityKey reports whether dag, a step, a handler, or a secret has the
// key identity. An opt-out and an identity that nothing uses count, since a
// worker without workload identity cannot read the key.
func hasIdentityKey(dag *ir.DAG) bool {
	found := len(dag.Identities) > 0 ||
		slices.ContainsFunc(dag.Secrets, func(sec secretref.Ref) bool { return sec.Identity != "" })
	walkSteps(dag, func(step ir.Step, _ string) {
		found = found || step.Identities != nil
	})
	return found
}

// mcpServerCLIs returns the provider of each attempt of step, fallback
// entries included, when it is an agent.run or a harness.run step.
func mcpServerCLIs(step ir.Step) []string {
	if step.ExecutorConfig.Type != "harness" {
		return nil
	}
	var providers []string
	for _, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
		providers = append(providers, harnessProviderName(attempt))
	}
	return providers
}

// collectConnections records the connections that steps name in
// with.connection, including foreach bodies and handlers, that
// chat.completion steps and the attempts of harness.run steps use as model
// connections, each with its step's consumer, that steps and secrets use as
// identities, that secrets of the connection provider name in key, and that
// mail accounts and smtp name. The connections of mcp_servers join them as
// declareMCPConnections states. Each connection is listed once, with the
// consumers that name it, the servers that steps name beside it, and the
// origins of the literal http.request URLs that receive its token. The CLIs
// of the attempts that name no connection and can take llm.connection go to
// DAG.InheritedConnections apart.
// Names and servers must be literals, so that a run checks them before any
// value is evaluated and building a DAG reads no connection record. A
// value that is not a string is left to the executor's config schema,
// which rejects it.
func (s *dagBuildState) collectConnections() {
	var refs, inherited []ir.ConnectionRef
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
	// The parsers of the key identity and of the secrets have checked the names.
	addIdentities := func(identities []ir.Identity) {
		for _, identity := range identities {
			if identity.Connection != "" {
				indexOf(identity.Connection, connection.ConsumerIdentity)
			}
		}
	}
	addIdentities(s.result.SecretIdentities())
	walkSteps(s.result, func(step ir.Step, path string) {
		addIdentities(s.result.IdentitiesOf(step))
		// The llm parser has checked the names.
		for _, use := range ChatConnections(step) {
			indexOf(use.Name, connection.ChatCompletion.Name)
		}
		for _, use := range agentcli.ModelConnections(step, s.result.Harnesses, s.result.LLM, true) {
			if !use.Inherited {
				indexOf(use.Name, use.Provider)
				continue
			}
			// Every inherited use names llm.connection, so it has one entry.
			if len(inherited) == 0 {
				inherited = []ir.ConnectionRef{{Name: use.Name}}
			}
			if !slices.Contains(inherited[0].Consumers, use.Provider) {
				inherited[0].Consumers = append(inherited[0].Consumers, use.Provider)
			}
		}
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
	s.result.MCPConnections = declareMCPConnections(refs, mcpServerConnections(s.result))
	s.result.Connections = refs
	s.result.InheritedConnections = inherited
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

// chatConnection returns the model connection that a chat.completion step's
// own llm block uses (Spec 093 "Keys"): its connection, or, when the block
// has no model list, provider, or connection, the connection of dagLLM, the
// DAG-level llm block. A block on a connection has no provider, base_url,
// or api_key_name, since the connection decides the request.
//
// A chat step never holds a connection beside a model list, own or
// inherited: a connection names one model, and each entry of a list names
// its own connection or provider. An own model list replaces an inherited
// connection.
func chatConnection(cfg *llmConfig, dagLLM *ir.LLMConfig) (string, error) {
	name := cfg.Connection
	switch {
	case name != "":
		if err := validateLiteralName(name); err != nil {
			return "", ir.NewValidationError("llm.connection", name, err)
		}
		if cfg.Model.IsArray() {
			return "", ir.NewValidationError("llm.connection", name, connectionBesideList(name))
		}
	case cfg.Provider == "" && !cfg.Model.IsArray() && dagLLM != nil:
		name = dagLLM.Connection
	}
	if name == "" {
		return "", nil
	}
	for _, key := range []struct{ path, value string }{
		{"llm.provider", cfg.Provider},
		{"llm.base_url", cfg.BaseURL},
		{"llm.api_key_name", cfg.APIKeyName},
	} {
		if key.value != "" {
			return "", ir.NewValidationError(key.path, nil, connectionConflict(name))
		}
	}
	return name, nil
}

// inheritChatLLM returns the DAG-level llm block dagLLM as a chat.completion
// step that has no llm block of its own uses it (Spec 093 "Keys"). On a
// connection, the step's copy of the block has no provider, base_url, or
// api_key_name, so that no reader of the step, such as an older binary
// that does not know the connection, falls back to them. A connection
// beside a model list fails, as chatConnection states.
func inheritChatLLM(dagLLM *ir.LLMConfig) (*ir.LLMConfig, error) {
	if dagLLM.Connection == "" {
		return dagLLM, nil
	}
	if len(dagLLM.Models) > 0 {
		return nil, ir.NewValidationError("llm.model", nil, connectionBesideList(dagLLM.Connection))
	}
	llm := *dagLLM
	llm.Provider, llm.BaseURL, llm.APIKeyName = "", "", ""
	return &llm, nil
}

// separateInheritedLLM keeps a connection of one level from mixing with a
// model or provider of another (Spec 093 "Keys"). Before current, the
// DAG's own llm block, merges into the inherited block of effective: a
// block that sets a connection drops the inherited provider, its keys, and
// model, and one that sets a provider or a model list drops an inherited
// connection and its model. The inherited block is replaced, not changed,
// since effective shares it with the base DAG.
func separateInheritedLLM(effective *ir.DAG, current *ir.LLMConfig) {
	inherited := effective.LLM
	if inherited == nil || current == nil {
		return
	}
	llm := *inherited
	switch {
	case current.Connection != "":
		llm.Provider, llm.BaseURL, llm.APIKeyName, llm.ProviderOrder = "", "", "", nil
		llm.Model, llm.Models = "", nil
	case inherited.Connection != "" && (current.Provider != "" || len(current.Models) > 0):
		llm.Connection, llm.Model, llm.Models = "", "", nil
	default:
		return
	}
	effective.LLM = &llm
}

// checkModelEntryConnection checks the connection of the model entry at
// index: a literal name, with no provider, base_url, or api_key_name.
func checkModelEntryConnection(entry types.ModelEntry, index int) error {
	if entry.Connection == "" {
		return nil
	}
	path := fmt.Sprintf("llm.model[%d].connection", index)
	if err := validateLiteralName(entry.Connection); err != nil {
		return ir.NewValidationError(path, entry.Connection, err)
	}
	if entry.Provider != "" || entry.BaseURL != "" || entry.APIKeyName != "" {
		return ir.NewValidationError(path, nil, connectionConflict(entry.Connection))
	}
	return nil
}

// rejectLLMConnection refuses a connection or mcp_servers in the llm block
// of a step other than chat.completion, which is the only one that takes
// them.
func rejectLLMConnection(cfg *llmConfig) error {
	if cfg.MCPServers != nil {
		return ir.NewValidationError("llm.mcp_servers", nil, errMCPServersChatOnly)
	}
	if cfg.Connection != "" {
		return ir.NewValidationError("llm.connection", nil, errLLMConnectionChatOnly)
	}
	for i, entry := range cfg.Model.Entries() {
		if entry.Connection != "" {
			return ir.NewValidationError(fmt.Sprintf("llm.model[%d].connection", i), nil, errLLMConnectionChatOnly)
		}
	}
	return nil
}

var errLLMConnectionChatOnly = errors.New("connection works only on a chat.completion step")

func connectionConflict(name string) error {
	return fmt.Errorf("a model on connection %q takes no provider, base_url, or api_key_name; the connection decides the request", name)
}

func connectionBesideList(name string) error {
	return fmt.Errorf("connection %q cannot be combined with a model list; set one model, or name a connection in each model entry", name)
}

func missingConnectionModel(name string) error {
	return connection.MissingModel(name)
}

// checkHarnessConnections checks the model connections of a harness.run
// step (Spec 093 "Keys", "Errors"): a connection is a literal name on a
// provider with an adapter, never beside a provider that is a reference,
// and has a model; the effort is a level that the CLI accepts; and no option
// or container of the step changes what the connection decides. A custom
// harness passes connection to its CLI as a flag in an attempt without args.
func checkHarnessConnections(ctx stepBuildContext, step *ir.Step) ir.ErrorList {
	if step.ExecutorConfig.Type != "harness" || step.AgentRun != nil {
		return nil
	}
	var defs ir.HarnessDefinitions
	var dagLLM *ir.LLMConfig
	inContainer := step.Container != nil
	if ctx.dag != nil {
		defs, dagLLM = ctx.dag.Harnesses, ctx.dag.LLM
		inContainer = inContainer || ctx.dag.Container != nil
	}
	var errs ir.ErrorList
	add := func(field string, err error) {
		errs = append(errs, ir.NewValidationError(field, nil, err))
	}
	attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
	for i, attempt := range attempts {
		raw, ok := attempt[ir.HarnessConnectionKey]
		if !ok {
			continue
		}
		field := harnessAttemptField(i) + ir.HarnessConnectionKey
		provider := harnessProviderName(attempt)
		switch {
		case strings.Contains(provider, "${"):
			add(field, errReferenceProviderConnection)
		case agentcli.Resolve(provider, defs).Model() != nil:
			name, ok := raw.(string)
			if !ok {
				add(field, errors.New("connection must be a literal name"))
			} else if err := validateLiteralName(name); err != nil {
				add(field, err)
			}
		case agentcli.Resolve(provider, defs).CLI != nil:
			add(field, adapterMissing(provider))
		}
	}
	containerConflict := false
	// An attempt that takes llm.connection does so only under the policy of
	// the process that runs it, which MissingModelConnections checks.
	for _, use := range agentcli.ModelConnections(*step, defs, dagLLM, false) {
		attempt, prefix := attempts[use.Attempt], harnessAttemptField(use.Attempt)
		_, ownModel := attempt["model"]
		switch {
		case use.Model != "":
		case ownModel:
			add(prefix+"model", errors.New("model must be a non-empty string beside connection"))
		case dagLLM != nil && dagLLM.Connection == use.Name && len(dagLLM.Models) > 0:
			add("llm.model", connectionBesideList(use.Name))
		default:
			add(prefix+"model", missingConnectionModel(use.Name))
		}
		if raw, ok := attempt["effort"]; ok {
			if cli, _ := agentcli.Lookup(use.Provider); cli != nil {
				if err := cli.EffortError(raw, ""); err != nil {
					add(prefix+"effort", err)
				}
			}
		}
		for _, key := range use.ConflictingOptions(attempt) {
			add(prefix+key, use.OptionConflict(key))
		}
		// A malformed args fails the load elsewhere.
		args, _ := ir.HarnessArgs(attempt)
		for _, option := range use.ConflictingArgs(args) {
			add(prefix+ir.HarnessArgsKey, use.ArgConflict(option))
		}
		if inContainer && !containerConflict {
			containerConflict = true
			add("container", use.ContainerConflict())
		}
	}
	return errs
}

// harnessAttemptField returns the prefix of the keys of the attempt at
// index: with. for the step's own provider, and with.fallback[i]. for
// fallback entry i, which is attempt i+1.
func harnessAttemptField(index int) string {
	if index == 0 {
		return "with."
	}
	return fmt.Sprintf("with.fallback[%d].", index-1)
}

var errReferenceProviderConnection = errors.New("a step whose provider is a reference cannot have connection, since its meaning depends on the provider")

func adapterMissing(provider string) error {
	return fmt.Errorf("adapter_missing: the provider %q has no adapter, so it cannot use a model connection", provider)
}

// ModelConnectionStep reports whether dag has a step named stepName, among
// its steps, foreach bodies, and handlers, and, when each step of that name
// uses the model connection conn, the model consumers by which each of them
// uses it, one list per step (Spec 094 "Identity Checks"): chat.completion,
// and the CLI of each harness.run attempt on conn, own or of a fallback
// entry, or that names no connection and can take conn as llm.connection,
// as the run does under ai.require_connections. steps is nil when a step of
// that name does not use conn.
//
// The DAG of a run's snapshot holds no harness definitions, so an attempt
// of a CLI counts only when the DAG declares conn for that CLI, as its load
// did with the definitions: a custom harness named like a CLI with an
// adapter declares none.
func ModelConnectionStep(dag *ir.DAG, stepName, conn string) (found bool, steps [][]string) {
	uses := true
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.Name != stepName {
			return
		}
		found = true
		var consumers []string
		if slices.ContainsFunc(ChatConnections(step), func(c ChatModelConnection) bool { return c.Name == conn }) {
			consumers = append(consumers, connection.ChatCompletion.Name)
		}
		for _, use := range agentcli.ModelConnections(step, dag.Harnesses, dag.LLM, true) {
			if use.Name == conn && declaresUse(dag, use) && !slices.Contains(consumers, use.Provider) {
				consumers = append(consumers, use.Provider)
			}
		}
		uses = uses && len(consumers) > 0
		steps = append(steps, consumers)
	})
	if !uses {
		return found, nil
	}
	return found, steps
}
