// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
)

// SandboxOwner returns the command that owns a sandbox for the steps that
// use it. The process that starts it hands it its configuration on stdin
// and reads one line from stdout, so it loads no Dagu configuration.
func SandboxOwner() *cobra.Command {
	return &cobra.Command{
		Use:           ownerwire.Command,
		Short:         "Own a sandbox for the steps that use it",
		Hidden:        true,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(*cobra.Command, []string) error {
			return owner.Serve(os.Stdin, os.Stdout)
		},
	}
}
