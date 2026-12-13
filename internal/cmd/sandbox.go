// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/spf13/cobra"
)

// Sandbox creates the 'sandbox' command group for the sandbox of untrusted
// steps (Spec 103).
func Sandbox() *cobra.Command {
	cmd := newCommandGroup(&cobra.Command{
		Use:   "sandbox",
		Short: "Check the sandbox of untrusted steps",
	})
	cmd.AddCommand(sandboxCheckCommand())
	return cmd
}

func sandboxCheckCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check that this host can run untrusted steps with the configured sandbox",
		Long: `Run the sandbox checks that dagu start, retry, restart, exec and test run
at their entry, and print the range of restricted user IDs and the result.

With sandbox.mode: user, the range must hold no user ID or group ID of the
process, and the process must meet the prerequisites of isolation and
switch to the restricted user, which needs Linux. Run it as the user and
with the configuration of the Dagu process that runs steps.

The command reads only the configuration: it opens no state and changes no
run. On Linux it may create the lock file of the restricted user, in
/run/dagu or the folder untrusted of the data directory, which isolated
steps share.

The switch is tried only while no isolated step of a Dagu process holds the
restricted user. Otherwise the check is incomplete and exits with code 1.

dagu worker --check runs the check of a worker, whose range follows
worker.max_active_runs, beside its check of the coordinators.

Exits with code 1 when the check fails.`,
		Example: `  dagu sandbox check
  dagu sandbox check --config /etc/dagu/config.yaml`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxCheck,
	}
	initFlags(cmd)
	return cmd
}

// runSandboxCheck loads the configuration alone, without the state that
// NewContext opens or migrates, and checks its sandbox.
func runSandboxCheck(cmd *cobra.Command, _ []string) error {
	cfg, _, err := loadCommandConfig(cmd, nil)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	switch cfg.Sandbox.Mode {
	case config.SandboxModeUser:
		result, err := untrusted.CheckLocalSandbox(cfg)
		return printUserSandboxCheck(out, result, err)
	case config.SandboxModeOff:
		_, _ = fmt.Fprintln(out, "Sandbox: off, an untrusted step runs as the Dagu user")
	default:
		_, _ = fmt.Fprintln(out, "Sandbox: none, an untrusted step fails with sandbox_required")
	}
	return nil
}
