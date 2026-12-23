// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

// identityCommandName names the command group. It stays hidden while workload
// identity is experimental.
const identityCommandName = "identity"

const (
	// identityExportDirMode and identityExportFileMode are those of files to
	// publish: an export holds public keys only.
	identityExportDirMode  = 0o755
	identityExportFileMode = 0o644
	// identityPEMFile is the export's file for verifiers that take keys
	// instead of a URL.
	identityPEMFile = "keys.pem"
)

var (
	identityExportIssuerFlag = commandLineFlag{
		name:  "issuer",
		usage: "HTTPS URL that the files will be published at. It becomes the server's issuer when none is pinned",
	}
	identityExportOutFlag = commandLineFlag{
		name:  "out",
		usage: "Directory to write the files to (required)",
	}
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
		Short:  "Show, export, set up, test, and rotate the server's workload identity",
		Hidden: true,
		Long: `Work with the server's workload identity: the keys that sign the tokens that
steps trade for cloud credentials, and the issuer that names the server in
every trust policy.

No command prints a token or a private key.`,
	}, identityShowCommand(), identityExportCommand(), identitySetupCommand(), identityTestCommand(), identityRotateCommand(),
		identityGroup(&cobra.Command{Use: "issuer", Short: "Change the server's issuer"}, identityIssuerSetCommand()))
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
		Long: `Show the issuer that the server's tokens name and who publishes its keys
there, the server ID that every subject holds, and each published key.

It asks the server, which must be running.`,
	}, nil, cobra.NoArgs, func(ctx *Context, _ []string) error {
		status, err := callIdentityAPI(ctx, http.MethodGet, "/identity", nil)
		if err != nil {
			return err
		}
		return printIdentity(ctx, status, time.Now())
	})
}

// callIdentityAPI calls an identity endpoint of the context's server, which
// answers with the state of its identity.
func callIdentityAPI(ctx *Context, method, path string, body any) (*api.IdentityStatus, error) {
	c, err := newConnectionCLI(ctx)
	if err != nil {
		return nil, err
	}
	var status api.IdentityStatus
	err = c.client.do(ctx, method, path, body, &status, nil)
	if rerr, ok := errors.AsType[*remoteError](err); ok && rerr.NotFound() {
		return nil, fmt.Errorf("the server at %s does not serve workload identity: experimental_workload_identity is off there, or the server predates it", c.client.baseURL)
	}
	if err != nil {
		return nil, c.explain(err)
	}
	return &status, nil
}

func printIdentity(ctx *Context, status *api.IdentityStatus, now time.Time) error {
	issuer := "none"
	if status.Issuer != nil {
		pin := "not pinned until the first token"
		if status.IssuerPinned {
			pin = "pinned"
		}
		issuer = fmt.Sprintf("%s (%s, %s)", *status.Issuer, issuerSourceText(status.IssuerSource), pin)
	}
	w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "Issuer:\t%s\nServer ID:\t%s\n", issuer, status.ServerId)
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
		_, _ = fmt.Fprint(w, "Keys:\tnone yet; the first token or export creates one\n")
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

func issuerSourceText(source *api.IdentityIssuerSource) string {
	if source != nil {
		switch *source {
		case api.IdentityIssuerSourceCloud:
			return "published by Dagu Cloud"
		case api.IdentityIssuerSourceServer:
			return "published by this server"
		case api.IdentityIssuerSourceStatic:
		}
	}
	return "a copy that you publish"
}

func identityExportCommand() *cobra.Command {
	return newIdentityCommand(&cobra.Command{
		Use:   "export [--issuer <url>] --out <dir>",
		Short: "Write the public documents that verifiers read",
		Long: `Write the public documents of the server's identity to a directory:
.well-known/openid-configuration and jwks.json, to publish under the issuer's
URL, and keys.pem, for verifiers that take keys instead of a URL. They hold no
private key.

It reads the data directory, so the server need not run. It creates the first
key when there is none. --issuer pins the URL as the server's issuer when none
is pinned, which every later token then names.`,
	}, []commandLineFlag{identityExportIssuerFlag, identityExportOutFlag}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		value, err := ctx.StringParam(identityExportIssuerFlag.name)
		if err != nil {
			return err
		}
		dir, err := ctx.StringParam(identityExportOutFlag.name)
		if err != nil {
			return err
		}
		if dir == "" {
			return withUsageLine(ctx.Command, errors.New("--out is required"))
		}
		return exportIdentity(ctx, value, dir)
	})
}

// exportIdentity writes the public documents to dir. It pins the issuer that
// value names, unless value is empty.
func exportIdentity(ctx *Context, value, dir string) error {
	server, err := ctx.serverStores.IdentityServer()
	if err != nil {
		return err
	}
	keyStore := ctx.serverStores.IdentityKeyStore()
	pinned, err := keyStore.Issuer(ctx)
	if err != nil {
		return err
	}
	var issuer string
	if value == "" {
		issuer, err = server.ChooseIssuer(ctx, pinned)
	} else {
		issuer, err = server.IssuerToPin(ctx, value)
	}
	if err != nil {
		return err
	}
	if pinned != "" && pinned != issuer {
		return issuerPinnedError(pinned)
	}

	now := time.Now()
	keys, err := identity.EnsureKeys(ctx, keyStore, now)
	if err != nil {
		return err
	}
	if err := writeIdentityDocuments(dir, issuer, keys, now); err != nil {
		return err
	}
	if value != "" {
		// The pin comes last, so an export that fails moves nothing.
		if pinned, err = keyStore.PinIssuer(ctx, issuer); err != nil {
			return err
		}
		if pinned != issuer {
			return issuerPinnedError(pinned)
		}
	}

	out := ctx.Command.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Wrote the public documents of the issuer %s to %s.\n", issuer, dir)
	if pinned == "" {
		_, _ = fmt.Fprintln(out, "The issuer is not pinned yet: a license or public_url can still change it before the first token.")
	}
	if server.IssuerSource(issuer) == identity.IssuerStatic {
		_, _ = fmt.Fprintf(out, "Publish %s and %s under that URL, and again after each key rotation.\n",
			strings.TrimPrefix(identity.DiscoveryPath, "/"), strings.TrimPrefix(identity.JWKSPath, "/"))
	}
	return nil
}

func issuerPinnedError(pinned string) error {
	return fmt.Errorf("the server's issuer is pinned to %s; to change it, run 'dagu identity issuer set'", pinned)
}

func writeIdentityDocuments(dir, issuer string, keys identity.KeySet, now time.Time) error {
	jwks, err := json.MarshalIndent(keys.JWKS(now), "", "  ")
	if err != nil {
		return err
	}
	discovery, err := json.MarshalIndent(identity.NewDiscovery(issuer), "", "  ")
	if err != nil {
		return err
	}
	blocks, err := keys.PublicKeyPEMs(now)
	if err != nil {
		return err
	}
	for _, file := range []struct {
		name string
		data []byte
	}{
		{identity.JWKSPath, append(jwks, '\n')},
		{identityPEMFile, []byte(strings.Join(blocks, ""))},
		{identity.DiscoveryPath, append(discovery, '\n')},
	} {
		path := filepath.Join(dir, filepath.FromSlash(file.name))
		if err := fileutil.MkdirAll(filepath.Dir(path), identityExportDirMode); err != nil {
			return err
		}
		if err := fileutil.WriteFileAtomic(path, file.data, identityExportFileMode); err != nil {
			return err
		}
	}
	return nil
}

func identityIssuerSetCommand() *cobra.Command {
	return newIdentityCommand(&cobra.Command{
		Use:   "set <cloud|server|url>",
		Short: "Change the issuer that the server's tokens name",
		Long: `Change the issuer that the server is pinned to: cloud for Dagu Cloud, server
for the server's own public_url, or the HTTPS URL of a copy that
'dagu identity export' writes.

With cloud, the command also sends the server's public keys to Dagu Cloud.

Every trust policy names the issuer, so each one stops accepting the server's
tokens until it names the new one. The command says so and asks first. --yes
changes it without asking, and is needed without a terminal.`,
	}, []commandLineFlag{identityYesFlag}, cobra.ExactArgs(1), func(ctx *Context, args []string) error {
		server, err := ctx.serverStores.IdentityServer()
		if err != nil {
			return err
		}
		issuer, err := server.IssuerToPin(ctx, args[0])
		if err != nil {
			return err
		}
		keyStore := ctx.serverStores.IdentityKeyStore()
		// Without a pin, no trust names an issuer of the server yet.
		pinned, err := keyStore.PinIssuer(ctx, issuer)
		if err != nil {
			return err
		}
		if pinned != issuer {
			confirmed, err := confirmIdentityChange(ctx, fmt.Sprintf(
				"This changes the server's issuer from %s to %s. Every trust that names the old issuer stops accepting this server's tokens: "+
					"IAM OIDC providers and roles in AWS, workload identity providers in Google Cloud, federated credentials in Entra ID, "+
					"JWT auth roles in Vault, and any other verifier. Steps with an identity fail until each names the new issuer.", pinned, issuer))
			if err != nil || !confirmed {
				return err
			}
			if err := keyStore.ReplaceIssuer(ctx, issuer); err != nil {
				return err
			}
		}
		out := ctx.Command.OutOrStdout()
		_, _ = fmt.Fprintf(out, "The server's issuer is %s. New tokens name it from now on.\n", issuer)
		if server.IssuerSource(issuer) == identity.IssuerStatic {
			_, _ = fmt.Fprintln(out, "Write its documents with 'dagu identity export --out <dir>', and publish them under that URL.")
		}
		uploadIdentityKeys(ctx)
		return nil
	})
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
is published at once and does not sign yet. With --activate, that key signs from
now on, and the key it replaces stays published for 20 minutes. --activate is
refused until the next key was published for one hour, so that verifiers that
cache the keys know it. When Dagu Cloud is the issuer, the hour starts once it
has the key.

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
		status, err := callIdentityAPI(ctx, http.MethodPost, "/identity/rotate", api.RotateIdentityKeysJSONBody{Activate: &activate, Now: &now})
		if err != nil {
			return err
		}
		return printRotation(ctx, status, activate, now)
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
	todo := "Run 'dagu identity export --out <dir>', and give keys.pem or jwks.json to each verifier that holds uploaded keys."
	if status.CloudUpload != nil {
		todo += " The server sends the keys to Dagu Cloud itself; 'dagu identity show' says whether it has them."
	}
	if valueOrEmpty(status.IssuerSource) == api.IdentityIssuerSourceStatic {
		todo += " Publish the documents at " + valueOrEmpty(status.Issuer) + "."
	}
	_, err := fmt.Fprintln(out, todo)
	return err
}
