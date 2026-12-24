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

var identityYesFlag = commandLineFlag{
	name:      "yes",
	shorthand: "y",
	usage:     "Make the change without asking",
	isBool:    true,
}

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
		Use:   "rotate <add|activate|replace>",
		Short: "Rotate the keys that sign the server's tokens",
		Long: `Make one step of a key rotation:

  add       Add a next key. It is sent to Dagu Cloud at once and does not sign
            yet.
  activate  Make the next key sign. The key it replaces stays published for 20
            minutes. Refused until Dagu Cloud has had the next key for one hour,
            so that verifiers that cache the keys know it.
  replace   Replace every key with a new one at once, for a key that leaked.
            Google Cloud and Vault trust the old keys, also the leaked one,
            until you send them the new key. AWS, Azure, and the services of
            oidc identities trust them until their copy of Dagu Cloud's keys
            expires. The output says what to do. A running step can fail until
            its token is replaced. The command asks first. --yes replaces
            without asking, and is needed without a terminal.

It asks the server, which must be running.`,
		ValidArgs: []string{
			string(api.IdentityRotationStepAdd), string(api.IdentityRotationStepActivate), string(api.IdentityRotationStepReplace),
		},
	}, []commandLineFlag{identityYesFlag}, cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs), func(ctx *Context, args []string) error {
		step := api.IdentityRotationStep(args[0])
		if step == api.IdentityRotationStepReplace {
			confirmed, err := confirmIdentityChange(ctx,
				"This replaces every key with a new one. Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key. "+
					"AWS, Azure, and the services of oidc identities trust them until their copy of Dagu Cloud's keys expires. "+
					"Each refuses new tokens until it has the new key, and a running step can fail until its token is replaced.")
			if err != nil || !confirmed {
				return err
			}
		}
		var status api.IdentityStatus
		if err := callIdentityAPI(ctx, http.MethodPost, "/identity/rotate", api.RotateIdentityKeysJSONBody{Step: step}, &status, nil); err != nil {
			return err
		}
		return printRotation(ctx, &status, step)
	})
}

// printRotation says which key step added or made sign, and how the providers
// get that key. They know one that was activated.
func printRotation(ctx *Context, status *api.IdentityStatus, step api.IdentityRotationStep) error {
	keys := make(map[api.IdentityKeyState]api.IdentityKey, len(status.Keys))
	for _, key := range status.Keys {
		keys[key.State] = key
	}
	out := ctx.Command.OutOrStdout()
	switch step {
	case api.IdentityRotationStepAdd:
		next := keys[api.IdentityKeyStateNext]
		from := "One hour after Dagu Cloud got it"
		if next.ActivatableAt != nil {
			from = "From " + next.ActivatableAt.Local().Format(connectionTimeLayout) + " on"
		}
		_, _ = fmt.Fprintf(out, "Added the key %s, which does not sign yet. %s, 'dagu identity rotate activate' makes it sign. Every provider needs it before that:\n", next.Kid, from)
	case api.IdentityRotationStepActivate, api.IdentityRotationStepReplace:
		_, _ = fmt.Fprintf(out, "The key %s signs from now on.\n", keys[api.IdentityKeyStateCurrent].Kid)
	}
	switch step {
	case api.IdentityRotationStepActivate:
		return nil
	case api.IdentityRotationStepReplace:
		_, _ = fmt.Fprintln(out, "A provider trusts the old keys, also a leaked one, until it has the new key alone:")
	case api.IdentityRotationStepAdd:
	}

	cloud := "Dagu Cloud does not have the keys."
	if status.CloudUpload != nil {
		cloud = "Dagu Cloud " + cloudUploadText(status.CloudUpload) + "."
	}
	if status.CloudUpload == nil || status.CloudUpload.AcknowledgedAt == nil {
		cloud += " Until it does, it serves the ones before.\n   'dagu identity show' says when it has them, or what keeps it from them."
	}
	_, err := fmt.Fprintf(out, `
1. %s

2. Google Cloud and Vault get the keys from you. For each pool provider and auth
   mount, print a script with one DAG that has an identity there:

     dagu identity setup <dag> --format keys

   It replaces the keys and changes nothing else. Run it where you are signed in
   as the provider's admin. If Terraform made the provider or the mount, apply its
   configuration, printed anew.

3. AWS, Azure, and the services of oidc identities fetch the keys from Dagu Cloud
   once their copy expires. AWS and Azure document no time for that.
`, cloud)
	return err
}
