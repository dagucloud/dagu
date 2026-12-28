// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

func connectionUpdateCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "update <name>",
		Short: "Change the settings of an identity connection",
		Long: `Change the settings of an identity connection. It takes the flags of
'dagu connection add' for the connection's provider. A setting without its
flag keeps its value, and an empty value clears an optional one. The name
and the provider stay.

When the provider must trust something else after the change, the command
names the 'dagu identity setup' command to run. The trust for the old
settings stays at the provider until you remove it there.`,
		Example: `  dagu connection update warehouse --role-arn arn:aws:iam::111122223333:role/dagu-etl
  dagu connection update warehouse --region ""`,
		Args: cobra.ExactArgs(1),
	}, identityUpdateFlags(), func(ctx *Context, c *connectionCLI, args []string) error {
		given, err := givenIdentitySettings(ctx)
		if err != nil {
			return err
		}
		if len(given) == 0 {
			return withUsageLine(ctx.Command, errors.New("name a setting to change, such as --role-arn"))
		}
		return c.updateIdentity(ctx, args[0], given)
	})
}

// updateIdentity changes the given settings, by their names, of the identity
// connection name, and says when its provider needs a new setup.
func (c *connectionCLI) updateIdentity(ctx context.Context, name string, given map[string]string) error {
	conn, err := c.client.connection(ctx, c.owner, name)
	if err != nil {
		return err
	}
	if conn.Identity == nil {
		return c.notUpdatable(conn)
	}
	// The API replaces all settings at once, so the request holds the others too.
	target := identityTargetFrom(conn.Provider, conn.Identity)
	settings := target.Settings()
	var foreign []string
	for _, setting := range slices.Sorted(maps.Keys(given)) {
		i := slices.IndexFunc(settings, func(s ir.IdentitySetting) bool { return s.Name == setting })
		if i < 0 {
			foreign = append(foreign, "--"+identityFlagName(setting))
			continue
		}
		*settings[i].Value = given[setting]
	}
	if len(foreign) > 0 {
		return fmt.Errorf("connection %s is a connection to %s, which does not take %s", conn.Name, conn.Provider, strings.Join(foreign, ", "))
	}
	if err := validateIdentityTarget(target); err != nil {
		return err
	}
	updated, err := c.client.updateConnection(ctx, c.owner, conn.Name, api.UpdateConnectionRequest{Identity: identityOf(target)})
	if err != nil {
		return err
	}
	c.term.printf("Changed identity connection %s.\n", updated.Name)
	printLabeled(c.term.out, "", identityRows(updated.Provider, updated.Identity))
	if needsNewTrust(*identityTargetFrom(conn.Provider, conn.Identity), *target) {
		dag, each := "", ""
		if target.WithDefaults().Scope == ir.IdentityScopeDAG {
			dag, each = " <dag>", " for each DAG that uses it"
		}
		c.term.printf("\nThe provider must trust the new settings. Run 'dagu identity setup%s --identity %s%s'%s, and apply what it prints.\n",
			dag, updated.Name, c.ownerFlags(), each)
	}
	return nil
}

// notUpdatable refuses to change conn, which is no identity connection, and
// says what changes it instead, if anything does.
func (c *connectionCLI) notUpdatable(conn *api.Connection) error {
	instead := ""
	switch {
	case conn.Grant == api.ConnectionGrantApiKey && conn.SharedKey == nil:
		instead = fmt.Sprintf("; replace its key with '%s'", c.command("rotate", conn.Name))
	case conn.Grant == api.ConnectionGrantStatic:
		instead = "; replace its credentials on its page in the web UI"
	case conn.Provider == api.ConnectionProviderNameOauth2:
		instead = "; change its scopes and hosts on its page in the web UI"
	}
	return fmt.Errorf("connection %s is a %s connection, and only an identity connection has settings to update%s", conn.Name, conn.Provider, instead)
}
