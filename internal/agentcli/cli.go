// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package agentcli defines each agent CLI that harness.run runs and agent.run
// drives. One file defines one CLI, and every other view of the CLIs, such
// as the checks of a step, the worker's consumers, and the schema, derives
// from those definitions.
package agentcli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// CLI is the definition of one built-in agent CLI. A capability that the CLI
// lacks is nil.
type CLI struct {
	// Name is the provider name of the CLI.
	Name string
	// Harness is how harness.run runs the CLI.
	Harness Invocation
	// SkillAgent is the agent of the CLI in the pinned skills installer, or
	// nil when the installer does not know the CLI, which then takes no
	// skill from GitHub (Spec 067 "Skills").
	SkillAgent *SkillAgent
	// Model runs the CLI on a model connection, or is nil when the CLI has
	// no adapter for one (Spec 093 "CLIs").
	Model *ModelAdapter
	// Telemetry reads the usage of the CLI on its own sign-in, or is nil
	// when Dagu reads none (Spec 093 "Runs").
	Telemetry *Telemetry
	// Live shows what the agent does while harness.run runs the CLI, or is
	// nil when Dagu reads no events of the CLI there.
	Live *Live
	// MCP gives the CLI loopback MCP servers, or is nil when it takes none.
	MCP *MCP
	// Agent drives the CLI as the agent of an agent.run step, or is nil
	// when agent.run runs it as a TextAgent.
	Agent *Driver
	// Conversation keeps a conversation of the CLI across turns, or is nil
	// when the CLI cannot hold one.
	Conversation *Conversation
	// Sandbox is how harness.run runs the CLI in a sandbox, or nil when the
	// CLI needs nothing there that differs from the host.
	Sandbox *Sandbox
}

// SkillAgent is the agent of a CLI in the pinned skills installer.
type SkillAgent struct {
	// ID names the agent to the installer.
	ID string
	// Root is the project folder where the installer puts the skills of the
	// agent, or "" for .agents, the folder that most agents read.
	Root string
	// DirOption is the option of the CLI that names another folder than the
	// working directory from whose Root it reads skills, or "" for none.
	DirOption string
}

// registry holds every defined CLI by name.
var registry = map[string]*CLI{}

// define registers c, the definition of one CLI file. It panics when c has
// no name or no binary, when a capability of c lacks a part that every CLI
// with it needs, or when another file defines the same name.
func define(c CLI) {
	if c.Name == "" || c.Harness.Binary == "" {
		panic(fmt.Sprintf("agentcli: CLI %q needs a name and a binary", c.Name))
	}
	if m := c.Model; m != nil && (len(m.Protocols) == 0 || m.Environ == nil) {
		panic(fmt.Sprintf("agentcli: the model adapter of CLI %q is incomplete", c.Name))
	}
	if t := c.Telemetry; t != nil && (t.Usage == nil || t.Environ == nil && t.Args == nil) {
		panic(fmt.Sprintf("agentcli: the telemetry of CLI %q is incomplete", c.Name))
	}
	if l := c.Live; l != nil && (len(l.Args) == 0 || len(l.Format) == 0 || l.Activities == nil || l.Text == nil) {
		panic(fmt.Sprintf("agentcli: the live progress of CLI %q is incomplete", c.Name))
	}
	if m := c.MCP; m != nil && (m.Prefix == nil || m.MaxToolName <= 0 ||
		m.Harness != nil && (m.Deliver == nil || m.Harness.Approve == nil)) {
		panic(fmt.Sprintf("agentcli: the MCP of CLI %q is incomplete", c.Name))
	}
	if a := c.Agent; a != nil && (a.Build == nil || a.Read == nil || a.ToolCalls == nil ||
		(c.MCP != nil) != (a.BridgeMissed != nil) || a.GatewayMissed != nil && c.MCP == nil ||
		!relayTurnsComplete(c)) {
		panic(fmt.Sprintf("agentcli: the agent driver of CLI %q is incomplete", c.Name))
	}
	if v := c.Conversation; v != nil && ((v.NewID == nil) == (v.FindID == nil) || v.Place == nil || v.Files == nil ||
		len(v.Refused) == 0 || v.Args == nil && c.Agent == nil) {
		panic(fmt.Sprintf("agentcli: the conversation adapter of CLI %q is incomplete", c.Name))
	}
	if s := c.Sandbox; s != nil && (len(s.Unattended) > 0) != (len(s.Permission) > 0) {
		panic(fmt.Sprintf("agentcli: the sandbox of CLI %q has unattended options without the options that they replace, or the reverse", c.Name))
	}
	if s := c.Sandbox; s != nil && (s.NotSignedIn == "") != (s.KeyEnv == "") {
		panic(fmt.Sprintf("agentcli: the sandbox of CLI %q tells when the CLI has no sign-in without the variable of its key, or the reverse", c.Name))
	}
	if s := c.Sandbox; s != nil && s.SignIn != nil && !signInComplete(s) {
		panic(fmt.Sprintf("agentcli: the sign-in of CLI %q is incomplete", c.Name))
	}
	if _, dup := registry[c.Name]; dup {
		panic(fmt.Sprintf("agentcli: duplicate CLI %q", c.Name))
	}
	registry[c.Name] = &c
}

// signInComplete reports whether the sign-in of s names the files of the
// credential, how a person signs in, and one way to the credential, and
// whether s tells when the CLI has none and has a build that Dagu adds to
// the image of a sign-in.
func signInComplete(s *Sandbox) bool {
	in := s.SignIn
	oneWay := in.Env != "" && in.Home == "" && in.HomeDir == "" || in.Env == "" && in.Home != "" && in.HomeDir != ""
	return s.NotSignedIn != "" && s.Release != nil && len(in.Files) > 0 && len(in.Args) > 0 && oneWay
}

// relayTurnsComplete reports whether the driver of c, when it counts turns
// at the relay, has a predicate and a model adapter, which gives the relay.
func relayTurnsComplete(c CLI) bool {
	turns, ok := c.Agent.Turns.(RelayTurns)
	return !ok || turns.IsTurn != nil && c.Model != nil
}

// Lookup returns the built-in CLI named name.
func Lookup(name string) (*CLI, bool) {
	c, ok := registry[name]
	return c, ok
}

// All returns every built-in CLI, sorted by name.
func All() []*CLI {
	clis := make([]*CLI, 0, len(registry))
	for _, name := range Names() {
		clis = append(clis, registry[name])
	}
	return clis
}

// Names returns the names of the built-in CLIs, sorted.
func Names() []string {
	return slices.Sorted(maps.Keys(registry))
}

// Provider is what the provider of a harness.run or agent.run attempt
// selects: an entry of harnesses, which takes its name before a built-in
// CLI does, or a built-in CLI. Both are nil for a name that selects neither.
type Provider struct {
	Name string
	// Definition is the entry of harnesses, or nil.
	Definition *ir.HarnessDefinition
	// CLI is the built-in CLI, or nil.
	CLI *CLI
}

// Resolve returns the provider that name selects under defs.
func Resolve(name string, defs ir.HarnessDefinitions) Provider {
	if def := defs[name]; def != nil {
		return Provider{Name: name, Definition: def}
	}
	return Provider{Name: name, CLI: registry[name]}
}

// Agent returns what agent.run runs for the provider: the driver of a
// built-in CLI that has one, a TextAgent for another built-in CLI or an
// entry of protocol cli, and nil for an ACP entry or a name that selects
// neither.
func (p Provider) Agent() Agent {
	switch {
	case p.CLI != nil && p.CLI.Agent != nil:
		return p.CLI.Agent
	case p.CLI != nil:
		return TextAgent{Invocation: p.CLI.Harness}
	case p.Definition != nil && p.Definition.Protocol != ir.HarnessProtocolACP:
		return TextAgent{Invocation: Custom(p.Definition)}
	}
	return nil
}

// Driver returns the driver of the provider, or nil when agent.run does not
// drive it.
func (p Provider) Driver() *Driver {
	if p.CLI == nil {
		return nil
	}
	return p.CLI.Agent
}

// Skills returns how the provider gets the skills of an agent.run step: as
// its driver states for a driven CLI, SkillWorkDir for another provider that
// runs on this host, and nil for a remote ACP entry or a name that selects
// neither.
func (p Provider) Skills() SkillDelivery {
	switch {
	case p.CLI != nil && p.CLI.Agent != nil:
		return p.CLI.Agent.Skills
	case p.CLI != nil, p.Definition != nil && !p.Definition.IsRemote():
		return SkillWorkDir{}
	}
	return nil
}

// Type returns the agent that the provider selects, or "" for a name that
// selects neither a built-in CLI nor an entry.
func (p Provider) Type() ir.AgentType {
	switch {
	case p.CLI != nil && p.CLI.Agent != nil:
		return ir.AgentDriven
	case p.CLI != nil:
		return ir.AgentText
	case p.Definition != nil && p.Definition.Protocol == ir.HarnessProtocolACP:
		return ir.AgentACP
	case p.Definition != nil:
		return ir.AgentCustom
	}
	return ""
}

// ArgsError returns the error of attempt, an attempt of the provider, when
// it holds args and the provider is a remote ACP agent, which takes no
// args, or a key that FlagHarnessKeys returns (Spec 067 "Arguments"). It is
// nil for an attempt without args and for a name that selects neither.
func (p Provider) ArgsError(attempt map[string]any) error {
	if _, ok := attempt[ir.HarnessArgsKey]; !ok {
		return nil
	}
	if p.Definition != nil && p.Definition.IsRemote() {
		return fmt.Errorf("harness: provider %q is a remote ACP agent, which takes no args", p.Name)
	}
	keys := p.FlagHarnessKeys(attempt)
	if len(keys) == 0 {
		return nil
	}
	switch key := keys[0]; key {
	case "session", "session_config":
		return fmt.Errorf("harness: %s is an option of an ACP agent, which provider %q is not; pass the CLI's own option in args", key, p.Name)
	case ir.HarnessConnectionKey:
		return fmt.Errorf("harness: provider %q is an entry of harnesses, which has no model adapter, so it cannot use a model connection; pass the CLI's own option in args", p.Name)
	default:
		return fmt.Errorf("harness: the harnesses entry %q maps no flag for %s; add %s to its option_flags, or pass the option in args", p.Name, key, key)
	}
}

// FlagHarnessKeys returns the keys of harness.run in attempt, an attempt of
// the provider, that the provider passes to its CLI as flags, in this
// order: session and session_config on a provider that is no ACP agent,
// connection on an entry of harnesses, which has no model adapter, and
// model and effort on an entry whose option_flags maps no flag for them.
// An attempt with args cannot hold them (Spec 067 "Arguments"). It is nil
// for a remote ACP agent, which takes no flag, and for a name that selects
// neither.
func (p Provider) FlagHarnessKeys(attempt map[string]any) []string {
	if p.Definition == nil && p.CLI == nil || p.Definition != nil && p.Definition.IsRemote() {
		return nil
	}
	var candidates []string
	if p.Type() != ir.AgentACP {
		candidates = append(candidates, "session", "session_config")
	}
	if p.Definition != nil {
		candidates = append(candidates, ir.HarnessConnectionKey)
		for _, key := range []string{"model", "effort"} {
			if strings.TrimSpace(p.Definition.OptionFlags[key]) == "" {
				candidates = append(candidates, key)
			}
		}
	}
	var keys []string
	for _, key := range candidates {
		if _, ok := attempt[key]; ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// ManagedKeys returns the keys that the managed server of the CLI of the
// provider takes, when attempt, an attempt of the provider, can run that
// server: its managed is not false. args has no form for these keys yet.
func (p Provider) ManagedKeys(attempt map[string]any) []string {
	if p.CLI == nil || p.CLI.Harness.Managed == nil || attempt[managedKey] == false {
		return nil
	}
	return p.CLI.Harness.ManagedKeys
}

// Invocation returns how harness.run runs the provider. It is the zero
// Invocation for a name that selects neither.
func (p Provider) Invocation() Invocation {
	switch {
	case p.Definition != nil:
		return Custom(p.Definition)
	case p.CLI != nil:
		return p.CLI.Harness
	}
	return Invocation{}
}
