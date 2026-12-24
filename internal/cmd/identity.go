// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// identityCommandName names the command group. It stays hidden while workload
// identity is experimental.
const identityCommandName = "identity"

// unservedPathMessage is the answer of a server to a path that it does not
// serve, as http.NotFound writes it.
const unservedPathMessage = "404 page not found"

var (
	identityYesFlag = commandLineFlag{
		name:      "yes",
		shorthand: "y",
		usage:     "Make the change without asking",
		isBool:    true,
	}
	identityActivateFlag = commandLineFlag{
		name:   "activate",
		usage:  "Make the next key sign, once it was published for one hour",
		isBool: true,
	}
	identityNowFlag = commandLineFlag{
		name:   "now",
		usage:  "With --activate, replace every key with a new one at once, for a key that leaked",
		isBool: true,
	}
)

// Identity returns the command group for the server's workload identity
// (Spec 116).
func Identity() *cobra.Command {
	cmd := identityGroup(&cobra.Command{
		Use:    identityCommandName,
		Short:  "Show, set up, test, and rotate the server's workload identity",
		Hidden: true,
		Long: `Work with the server's workload identity: the keys that sign the tokens that
steps trade for cloud credentials, and the issuer that names the server in
every trust policy. Dagu Cloud publishes the public keys at the issuer, so the
server must be connected to it, for which a free license is enough.

No command prints a token or a private key.`,
	}, identityShowCommand(), identitySetupCommand(), identityTestCommand(), identityRotateCommand())
	hideHelp(cmd, identityOn, unknownIdentityCommand)
	return cmd
}

func identityOn(cfg *config.Config) bool { return cfg.WorkloadIdentityEnabled }

func unknownIdentityCommand(cmd *cobra.Command) error {
	return unknownCommand(cmd, identityCommandName)
}

// identityGroup returns a command that prints its help and holds subcommands.
func identityGroup(cmd *cobra.Command, subcommands ...*cobra.Command) *cobra.Command {
	cmd = newIdentityCommand(cmd, nil, cobra.NoArgs, func(ctx *Context, _ []string) error {
		return ctx.Command.Help()
	})
	cmd.AddCommand(subcommands...)
	return cmd
}

// newIdentityCommand returns a command that, while workload identity is off,
// answers as for a command that does not exist, whatever its arguments.
func newIdentityCommand(cmd *cobra.Command, flags []commandLineFlag, args cobra.PositionalArgs, run func(*Context, []string) error) *cobra.Command {
	cmd.Args = cobra.ArbitraryArgs
	return NewCommand(cmd, flags, func(ctx *Context, values []string) error {
		if !identityOn(ctx.Config) {
			return unknownIdentityCommand(ctx.Command)
		}
		if err := withUsageLine(ctx.Command, args(ctx.Command, values)); err != nil {
			return err
		}
		return run(ctx, values)
	})
}

func identityShowCommand() *cobra.Command {
	return newIdentityCommand(&cobra.Command{
		Use:   "show",
		Short: "Show the server's issuer, ID, and published keys",
		Long: `Show the issuer that the server's tokens name, the server ID that every
subject holds, each published key, and whether Dagu Cloud has the keys.

It asks the server, which must be running.`,
	}, nil, cobra.NoArgs, func(ctx *Context, _ []string) error {
		var status api.IdentityStatus
		if err := callIdentityAPI(ctx, http.MethodGet, "/identity", nil, &status, nil); err != nil {
			return err
		}
		return printIdentity(ctx, &status, time.Now())
	})
}

// callIdentityAPI calls an identity endpoint of the context's server and decodes
// the answer into out.
func callIdentityAPI(ctx *Context, method, path string, body, out any, query map[string]string) error {
	c, err := newConnectionCLI(ctx)
	if err != nil {
		return err
	}
	// The test of an identity waits for its provider.
	err = c.client.atLeast(completeTimeout).do(ctx, method, path, body, out, query)
	// A server that knows the path says in its own words what it did not find.
	if rerr, ok := errors.AsType[*remoteError](err); ok && rerr.NotFound() && rerr.Message == unservedPathMessage {
		return fmt.Errorf("the server at %s does not serve workload identity: experimental_workload_identity is off there, or the server predates it", c.client.baseURL)
	}
	return c.explain(err)
}

func printIdentity(ctx *Context, status *api.IdentityStatus, now time.Time) error {
	w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "Issuer:\t%s\nServer ID:\t%s\n", cmp.Or(valueOrEmpty(status.Issuer), "none"), status.ServerId)
	if status.CloudUpload != nil {
		_, _ = fmt.Fprintf(w, "Dagu Cloud:\t%s\n", cloudUploadText(status.CloudUpload))
	}
	if status.Error != nil {
		_, _ = fmt.Fprintf(w, "Error:\t%s\n", *status.Error)
	}
	switch {
	case len(status.Keys) > 0:
		_, _ = fmt.Fprint(w, "\nKEY\tSTATE\tAGE\n")
	case status.Error != nil:
		// The key set may exist and be unreadable, and must not be taken
		// for one that a token can create.
		_, _ = fmt.Fprint(w, "Keys:\tnone to show while the error lasts\n")
	default:
		_, _ = fmt.Fprint(w, "Keys:\tnone yet; the first token creates one\n")
	}
	for _, key := range status.Keys {
		state := string(key.State)
		if key.ActivatableAt != nil && key.ActivatableAt.After(now) {
			state += ", activatable from " + key.ActivatableAt.Local().Format(connectionTimeLayout)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", key.Kid, state, formatDurationHuman(now.Sub(key.CreatedAt)))
	}
	_, _ = fmt.Fprintf(w, "\n%s\n", status.TrustBoundary)
	return w.Flush()
}

// cloudUploadText says whether Dagu Cloud has the keys that the server
// publishes.
func cloudUploadText(upload *api.IdentityCloudUpload) string {
	switch {
	case upload.AcknowledgedAt != nil:
		return "has the keys since " + upload.AcknowledgedAt.Local().Format(connectionTimeLayout)
	case upload.Error != nil:
		return "does not have the keys: " + *upload.Error
	default:
		return "does not have the keys yet; the server is sending them"
	}
}

// confirmIdentityChange prints warning and asks whether to go on. It asks
// nothing with --yes, and fails without it when there is no terminal.
func confirmIdentityChange(ctx *Context, warning string) (bool, error) {
	yes, err := ctx.Command.Flags().GetBool(identityYesFlag.name)
	if err != nil {
		return false, err
	}
	out := ctx.Command.OutOrStdout()
	if _, err := fmt.Fprintln(out, warning); err != nil {
		return false, err
	}
	if yes {
		return true, nil
	}
	if !isTerminal(os.Stdin) {
		return false, errors.New("no terminal to confirm the change on; pass --yes to make it")
	}
	if !confirmAction("Continue?") {
		_, err := fmt.Fprintln(out, "Cancelled.")
		return false, err
	}
	return true, nil
}

func identityRotateCommand() *cobra.Command {
	return newIdentityCommand(&cobra.Command{
		Use:   "rotate [--activate [--now]]",
		Short: "Rotate the keys that sign the server's tokens",
		Long: `Rotate the server's keys in two steps. Without a flag, a next key is added. It
is sent to Dagu Cloud at once and does not sign yet. With --activate, that key
signs from now on, and the key it replaces stays published for 20 minutes.
--activate is refused until Dagu Cloud has had the next key for one hour, so that
verifiers that cache the keys know it.

For a key that leaked, --activate --now replaces every key with a new one at
once. Tokens already signed stop verifying, and a running step that uses one
fails until its token is replaced. The command says so and asks first. --yes
rotates without asking, and is needed without a terminal.

It asks the server, which must be running.`,
	}, []commandLineFlag{identityActivateFlag, identityNowFlag, identityYesFlag}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		activate, err := ctx.Command.Flags().GetBool(identityActivateFlag.name)
		if err != nil {
			return err
		}
		now, err := ctx.Command.Flags().GetBool(identityNowFlag.name)
		if err != nil {
			return err
		}
		if now && !activate {
			return withUsageLine(ctx.Command, errors.New("--now needs --activate"))
		}
		if now {
			confirmed, err := confirmIdentityChange(ctx,
				"This publishes only a new key. Tokens already signed stop verifying, so a running step that uses one fails until its token is replaced. "+
					"A verifier that holds uploaded or cached keys refuses every token until it has the new key.")
			if err != nil || !confirmed {
				return err
			}
		}
		var status api.IdentityStatus
		if err := callIdentityAPI(ctx, http.MethodPost, "/identity/rotate", api.RotateIdentityKeysJSONBody{Activate: &activate, Now: &now}, &status, nil); err != nil {
			return err
		}
		return printRotation(ctx, &status, activate, now)
	})
}

// printRotation says which key a rotation added or activated, and what the
// admin does next, which is nothing for a next key that verifiers know already.
func printRotation(ctx *Context, status *api.IdentityStatus, activate, now bool) error {
	keys := make(map[api.IdentityKeyState]api.IdentityKey, len(status.Keys))
	for _, key := range status.Keys {
		keys[key.State] = key
	}
	out := ctx.Command.OutOrStdout()
	if activate {
		_, _ = fmt.Fprintf(out, "The key %s signs from now on.\n", keys[api.IdentityKeyStateCurrent].Kid)
	} else {
		next := keys[api.IdentityKeyStateNext]
		from := "One hour after Dagu Cloud got it"
		if next.ActivatableAt != nil {
			from = "From " + next.ActivatableAt.Local().Format(connectionTimeLayout) + " on"
		}
		_, _ = fmt.Fprintf(out, "Added the key %s, which does not sign yet. %s, 'dagu identity rotate --activate' makes it sign.\n", next.Kid, from)
	}
	if activate && !now {
		return nil
	}
	_, err := fmt.Fprintln(out, "Google Cloud and Vault hold the keys themselves: run what "+
		"'dagu identity setup <dag> --format keys' prints for one DAG of each pool provider and auth mount there. The server sends the keys to Dagu Cloud itself; "+
		"'dagu identity show' says whether it has them.")
	return err
}
