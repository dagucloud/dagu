// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// connectionAddIdentityCommand returns the command that adds an identity
// connection of provider. It stays hidden while workload identity is
// experimental.
func connectionAddIdentityCommand(provider ir.IdentityProvider) *cobra.Command {
	cmd := connectionCommand(&cobra.Command{
		Use:    string(provider) + " [name]",
		Short:  "Add an identity connection to " + identityProviderTitles[provider],
		Hidden: true,
		Long: `Add an identity connection: the settings of a target that accepts the tokens
of this server's workload identity. It holds no secret and signs in no account.

A DAG or a step names the connection to get credentials for the target. The
provider must trust the server first: 'dagu identity setup' prints what makes it
do so, and 'dagu identity test' tests it.`,
		Args: cobra.MaximumNArgs(1),
	}, append(identityTargetFlags(provider), connectionWorkspaceFlag), func(ctx *Context, c *connectionCLI, args []string) error {
		if !identityOn(ctx.Config) {
			return unknownIdentityProvider(ctx.Command)
		}
		target, err := identityTargetOf(ctx, provider)
		if err != nil {
			return err
		}
		var name string
		if len(args) > 0 {
			name = args[0]
		}
		return c.addIdentity(ctx, name, target)
	})
	hideHelp(cmd, identityOn, unknownIdentityProvider)
	return cmd
}

// unknownIdentityProvider prints and returns the error of a provider that does
// not exist, for use while workload identity is off.
func unknownIdentityProvider(cmd *cobra.Command) error {
	err := fmt.Errorf("unknown command %q for %q", cmd.Name(), cmd.Parent().CommandPath())
	cmd.SilenceErrors = true
	cmd.PrintErrln(cmd.ErrPrefix(), err.Error())
	return err
}

// addIdentity creates the identity connection name to target and prints what
// the server stored.
func (c *connectionCLI) addIdentity(ctx context.Context, name string, target *ir.IdentityTarget) error {
	if err := c.completeIdentity(ctx, &name, target); err != nil {
		return err
	}
	if err := validateIdentityTarget(target); err != nil {
		return err
	}
	conn, err := c.client.createConnection(ctx, c.owner, api.CreateConnectionRequest{
		Name:     name,
		Provider: new(api.CreateConnectionRequestProvider(target.Provider)),
		// The API refuses a null services list.
		Services: []api.ConnectionServiceRequest{},
		Identity: identityOf(target),
	})
	if err != nil {
		return err
	}
	c.term.printf("Added identity connection %s.\n", conn.Name)
	printLabeled(c.term.out, "", identityRows(conn.Provider, conn.Identity))
	c.term.printf("\nAdd 'identity: %s' to a DAG. Then run 'dagu identity setup <dag>%s' and apply what it prints.\n", conn.Name, c.ownerFlags())
	return nil
}

// completeIdentity asks on a terminal for the name and the required settings
// that are missing. Without a terminal, it fails naming what is missing.
func (c *connectionCLI) completeIdentity(ctx context.Context, name *string, target *ir.IdentityTarget) error {
	questions := []missingAnswer{{name, "Connection name"}}
	var missing []string
	if *name == "" {
		missing = append(missing, "a connection name")
	}
	for _, setting := range identitySettingsOf(target.Provider) {
		if !setting.required {
			continue
		}
		value := setting.target(target)
		questions = append(questions, missingAnswer{value, setting.label})
		if *value == "" {
			missing = append(missing, "--"+setting.flag().name)
		}
	}
	if c.term.interactive {
		return c.askMissing(ctx, questions)
	}
	if len(missing) > 0 {
		return fmt.Errorf("pass %s, or run the command on a terminal to be asked for them", strings.Join(missing, ", "))
	}
	return nil
}
