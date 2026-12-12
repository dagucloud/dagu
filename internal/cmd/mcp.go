// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/mcpbridge"
	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/spf13/cobra"
)

// mcpAPIKeyEnv names the variable that holds the API key of dagu mcp, which
// stays out of the command line that other users can list.
const mcpAPIKeyEnv = "DAGU_MCP_API_KEY" //nolint:gosec // This is an environment variable name, not a credential.

// errNoRuntimeFolder reports a runtime folder that no server has created.
var errNoRuntimeFolder = errors.New("no server has created the runtime folder")

// MCP returns dagu mcp, which relays an MCP client on standard input and
// output to the server of the profile on the local socket.
func MCP() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Relay MCP between standard input and output and Dagu on this computer",
		Long: `Relay MCP between standard input and output and the server that serves the
local socket of the profile, such as Dagu Desktop, for an MCP client that runs
local commands.

The command reads the API key from DAGU_MCP_API_KEY and sends it only over the
local socket, never over TCP. A request that cannot reach Dagu gets a JSON-RPC
error, and the command keeps running until standard input closes.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runMCP,
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	return cmd
}

func runMCP(cmd *cobra.Command, _ []string) error {
	key := os.Getenv(mcpAPIKeyEnv)
	if key == "" {
		return errMCPKeyNotSet{}
	}
	cfg, _, err := loadCommandConfig(cmd, nil)
	if err != nil {
		return err
	}
	id, err := profileID(cfg)
	if err != nil {
		return err
	}
	// A runtime folder that breaks its rules stops the bridge before it
	// connects.
	if _, err := desktop.OpenExistingRuntimeFolder(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcpbridge.Run(ctx, mcpbridge.Options{
		APIKey:      key,
		Locator:     runtimeSocket{profile: id},
		In:          cmd.InOrStdin(),
		Out:         cmd.OutOrStdout(),
		Diagnostics: cmd.ErrOrStderr(),
	})
}

// runtimeSocket locates the server of the local socket of a profile. It
// opens the runtime folder only once a server has created it, so dagu mcp
// creates no Desktop folder and still finds a server that starts later.
type runtimeSocket struct {
	profile desktop.ProfileID
}

// Locate implements mcpbridge.Locator.
func (s runtimeSocket) Locate(ctx context.Context) (*mcpbridge.Server, error) {
	folder, err := desktop.OpenExistingRuntimeFolder()
	if err != nil {
		return nil, err
	}
	if folder == nil {
		return nil, errNoRuntimeFolder
	}
	return mcpbridge.Socket{
		Path:    folder.SocketPath(s.profile),
		Records: discovery.Private(folder.Path()),
		Profile: s.profile,
	}.Locate(ctx)
}

// errMCPKeyNotSet reports dagu mcp without an API key.
type errMCPKeyNotSet struct{}

func (errMCPKeyNotSet) Error() string {
	return mcpAPIKeyEnv + " is not set"
}
