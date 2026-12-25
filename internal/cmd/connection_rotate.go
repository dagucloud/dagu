// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

func connectionRotateCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "rotate <name>",
		Short: "Replace the API key of a model connection",
		Long: `Replace the API key of a model connection. The new key is read from the
first line of stdin with --key-stdin, or asked for without echo on a
terminal. No flag takes the key as a value.

The connection sends the new key from its next request, and one whose
key was rejected is connected again. Its base URLs and auth forms stay.`,
		Example: `  dagu connection rotate anthropic-main
  dagu connection rotate anthropic-main --key-stdin < key.txt`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{connectionKeyStdinFlag, connectionWorkspaceFlag}, func(ctx *Context, c *connectionCLI, args []string) error {
		keyStdin, err := ctx.Command.Flags().GetBool(connectionKeyStdinFlag.name)
		if err != nil {
			return err
		}
		return c.rotate(ctx, args[0], keyStdin)
	})
}

// rotate replaces the key of the model connection named name with the one
// it reads. The connection is read first, so that no key is asked for a
// connection that cannot take one.
func (c *connectionCLI) rotate(ctx context.Context, name string, fromStdin bool) error {
	conn, err := c.client.connection(ctx, c.owner, name)
	if err != nil {
		return err
	}
	if conn.Grant == api.ConnectionGrantWorkloadIdentity {
		return c.identityHasNoAccount(conn)
	}
	if conn.Provider != api.ConnectionProviderNameModel {
		return fmt.Errorf("connection %s is a %s connection, which holds no API key; sign its account in again with '%s'",
			conn.Name, conn.Provider, c.command("reconnect", conn.Name))
	}
	if conn.Grant == api.ConnectionGrantNone {
		return fmt.Errorf("connection %s holds no key, for a local model; remove it and add it again to give it one", conn.Name)
	}
	key, err := c.readSecretInput(ctx, modelKeyInput, fromStdin)
	if err != nil {
		return err
	}
	updated, err := c.client.updateConnection(ctx, c.owner, conn.Name, api.UpdateConnectionRequest{Key: &key})
	if err != nil {
		return err
	}
	c.term.printf("Replaced the key of connection %s.\n", updated.Name)
	printLabeled(c.term.out, "", []labeledValue{{"Status", string(updated.Status)}, {"Key", modelKeyState(updated)}})
	return nil
}
