// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The names of the loopback MCP servers of an attempt in the MCP config of
// its CLI.
const (
	// BridgeServer is the tool bridge of Spec 091 "Tool bridge".
	BridgeServer = "dagu"
	// GatewayServer is the MCP gateway of Spec 095.
	GatewayServer = "dagu_gateway"
)

// mcpConnectedStatus is the status that the stream of a CLI gives an MCP
// server that the CLI reached.
const mcpConnectedStatus = "connected"

// MCP gives the CLI the loopback MCP servers of an attempt: the tool bridge
// and the MCP gateway.
type MCP struct {
	// Prefix returns the start of the name that the CLI gives each tool of
	// the server named server.
	Prefix func(server string) string
	// MaxToolName is the longest tool name that the CLI accepts, Prefix
	// included.
	MaxToolName int
	// Deliver, when set, returns what makes servers the only MCP servers of
	// the CLI, with the files that it writes through files. It is nil for a
	// CLI that agent.run gives its servers in the command alone, from
	// Input.Servers, and set for a CLI with Harness.
	Deliver func(servers []Server, files Files) (Delivery, error)
	// Reserved are the names of tools of the CLI itself that it reports
	// under the name of a loopback MCP server, as a tool of that server, so
	// no tool of the server can take them.
	Reserved []string
	// AddedInputs are the inputs that the CLI adds to each tool for its own
	// use and passes in a call that sets them. The loopback MCP servers drop
	// them from each call.
	AddedInputs []string
	// Harness lets a harness.run attempt of the CLI reach the MCP gateway,
	// or is nil when harness.run refuses mcp_servers for the CLI.
	Harness *MCPHarness
}

// Server is a loopback MCP server of an attempt.
type Server struct {
	Name string
	URL  string
	// Secret is the bearer key of the attempt for the server.
	Secret string
	// Tools are the names of the tools that the server offers.
	Tools []string
	// CallTimeout is the timeout of the step, or 0 when it has none. A CLI
	// that limits the time of one call of a tool waits at least this long,
	// so the stop of the step, not the CLI, ends a call.
	CallTimeout time.Duration
}

// Delivery gives the CLI its MCP servers: arguments, and variables of its
// environment.
type Delivery struct {
	Args []string
	Env  []string
}

// MCPHarness is how a harness.run attempt of the CLI reaches the MCP gateway
// of mcp_servers (Spec 067 "MCP servers").
type MCPHarness struct {
	// Refused are the options of the CLI that set its MCP servers or tool
	// permissions, which mcp_servers decides, each in lower case with no
	// "-" or "_".
	Refused []string
	// Approve returns the arguments that let the CLI call each tool of
	// gateway without asking.
	Approve func(gateway Server) []string
}

// RefusedOptions returns the sorted keys of attempt, an attempt in a
// harness.run step with mcp_servers, that name a setting of the CLI's MCP
// servers or tool permissions, or no option at all, as a bare "--" that
// ends the options does. A key names the option of its flag without leading
// dashes, an "=" and what follows it, letter case, "-", and "_". An option
// set to false is refused too.
func (h *MCPHarness) RefusedOptions(attempt map[string]any) []string {
	var keys []string
	for key := range attempt {
		if h.refuses(key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// RefusedArgs returns the options in args, the arguments of args of an
// attempt in a harness.run step with mcp_servers, that RefusedOptions
// refuses as keys, and each short option when the CLI refuses any option,
// since Dagu cannot tell which setting a short option names.
func (h *MCPHarness) RefusedArgs(args []string) []string {
	var options []string
	for _, arg := range args {
		option, ok := argOption(arg)
		if !ok {
			continue
		}
		if isShortOption(option) && len(h.Refused) > 0 || !isShortOption(option) && h.refuses(option) {
			options = append(options, option)
		}
	}
	return options
}

// refuses reports whether key, a key of an attempt or a long option in its
// args, names a refused setting, or no option at all.
func (h *MCPHarness) refuses(key string) bool {
	name, _, _ := strings.Cut(strings.TrimLeft(strings.TrimSpace(key), "-"), "=")
	name = strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name))
	return name == "" || slices.Contains(h.Refused, name)
}

// MCPArgConflict is the option_conflict error of option, an option that
// RefusedArgs returns.
func MCPArgConflict(option string) error {
	if isShortOption(option) {
		return fmt.Errorf("option_conflict: Dagu cannot tell whether the short option %q changes the MCP servers or the tool permissions of the CLI, which mcp_servers decides; pass its long form in args", option)
	}
	return ir.HarnessMCPOptionConflict(option)
}

// HarnessMCP returns how a harness.run attempt of p reaches the MCP gateway
// of mcp_servers, or the error of such an attempt when it cannot.
func (p Provider) HarnessMCP() (*MCPHarness, error) {
	def := p.Definition
	switch {
	case def != nil && def.IsRemote():
		return nil, fmt.Errorf("harness provider %q cannot use mcp_servers: a remote ACP agent cannot reach the MCP gateway; remove mcp_servers, or use %s", p.Name, harnessMCPCLIs())
	case def != nil && def.Protocol == ir.HarnessProtocolACP:
		// A local ACP agent takes the gateway in session/new; it has no
		// option that Dagu must refuse.
		return &MCPHarness{}, nil
	case p.CLI != nil && p.CLI.MCP != nil && p.CLI.MCP.Harness == nil:
		return nil, fmt.Errorf("harness provider %q cannot use mcp_servers in this version of Dagu yet; remove mcp_servers, or use %s", p.Name, harnessMCPCLIs())
	case p.CLI == nil || p.CLI.MCP == nil:
		return nil, fmt.Errorf("harness provider %q cannot use mcp_servers: Dagu has no MCP adapter for %s; remove mcp_servers, or use %s", p.Name, p.Name, harnessMCPCLIs())
	}
	return p.CLI.MCP.Harness, nil
}

// harnessMCPCLIs returns the names of the CLIs whose harness.run attempts
// reach the MCP gateway, joined with "or".
func harnessMCPCLIs() string {
	var names []string
	for _, cli := range All() {
		if cli.MCP != nil && cli.MCP.Harness != nil {
			names = append(names, cli.Name)
		}
	}
	return strings.Join(names, " or ")
}

// ReachesGateway reports whether a step of the CLI takes mcp_servers: an
// attempt of the CLI reaches the MCP gateway of the step.
func (c *CLI) ReachesGateway() bool {
	return c.MCP != nil && c.MCP.Harness != nil || c.Agent != nil && c.Agent.GatewayMissed != nil
}

// mcpToolPrefix is the Prefix of a CLI that names a tool of a server
// mcp__<server>__<tool>.
func mcpToolPrefix(server string) string {
	return "mcp__" + server + "__"
}
