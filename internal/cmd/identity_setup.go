// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

// The forms of a setup, as --format names them.
const (
	identityFormCLI       = "cli"
	identityFormTerraform = "terraform"
	identityFormKeys      = "keys"
)

var (
	identityNameFlag = commandLineFlag{
		name:  "identity",
		usage: "Which identity, when the DAG has several: a connection, or a target such as the ARN of a role",
	}
	identityLibraryFlag = commandLineFlag{
		name:   "library",
		usage:  "The DAG is one of the library, not of the namespace",
		isBool: true,
	}
	identityFormatFlag = commandLineFlag{
		name:         "format",
		defaultValue: identityFormCLI,
		usage: "Form of the setup: " + identityFormCLI + ", a script for the provider's CLI, " + identityFormTerraform + ", or " +
			identityFormKeys + ", a script that only sends the server's keys to Google Cloud or Vault",
	}
	// identityRequestFlags are the flags that newIdentityCall reads.
	identityRequestFlags = []commandLineFlag{identityNameFlag, identityLibraryFlag, connectionWorkspaceFlag}
)

func identitySetupCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "setup <dag>",
		Args:  cobra.MaximumNArgs(1),
		Short: "Print what makes a provider trust a DAG",
		Long: `Print a script that makes AWS, Google Cloud, Azure, or Vault trust the tokens of a
DAG. The provider, the role, the scope, and the audience are those of the
identity in the DAG. Run the script signed in as an admin of the provider:

  dagu identity setup etl | sh
  dagu identity test etl

It has a part that is needed once per server and a part per DAG, and looks up what
exists, so it can run again, and for another DAG. A role that exists keeps its
permissions and the DAGs that it trusts. --format terraform prints a Terraform
configuration instead.

The setup goes to stdout, and what the tokens name goes to stderr.

Google Cloud and Vault hold the server's public keys. After 'dagu identity
rotate', --format keys prints the script that replaces them, for the pool
provider or the auth mount of the DAG. It changes no role and no grant.

Without a DAG, --identity names an identity connection whose scope is namespace
or server. The command asks the server, which must be running.`,
	}, append(identityRequestFlags, identityFormatFlag), func(ctx *Context, args []string) error {
		format, err := ctx.StringParam(identityFormatFlag.name)
		if err != nil {
			return err
		}
		if format != identityFormCLI && format != identityFormTerraform && format != identityFormKeys {
			return withUsageLine(ctx.Command, fmt.Errorf("--%s must be %s, %s, or %s", identityFormatFlag.name, identityFormCLI, identityFormTerraform, identityFormKeys))
		}
		call, err := newIdentityCall(ctx, args)
		if err != nil {
			return err
		}
		var setup api.IdentitySetup
		if err := callIdentityAPI(ctx, http.MethodPost, "/identity/setup", call.body, &setup, call.query); err != nil {
			return err
		}
		return call.printSetup(ctx, &setup, format)
	})
}

// identityCall is a request about the identity that a command names.
type identityCall struct {
	cli   *connectionCLI
	body  api.IdentityRequest
	query map[string]string
}

// newIdentityCall returns the request for the DAG in args and the flags of
// identityRequestFlags.
func newIdentityCall(ctx *Context, args []string) (*identityCall, error) {
	name, err := ctx.StringParam(identityNameFlag.name)
	if err != nil {
		return nil, err
	}
	library, err := ctx.Command.Flags().GetBool(identityLibraryFlag.name)
	if err != nil {
		return nil, err
	}
	cli, err := newConnectionCLI(ctx)
	if err != nil {
		return nil, err
	}
	call := &identityCall{cli: cli, query: cli.owner.query()}
	if name != "" {
		call.body.Identity = &name
	}
	if library {
		call.query["library"] = "true"
	}
	switch {
	case len(args) > 0:
		file := filepath.Base(args[0])
		call.body.Dag = &file
		if file != args[0] {
			return nil, fmt.Errorf("the server finds a DAG by its name, not by a path. Run '%s'", call.command(ctx.Command.Name()))
		}
	case name == "":
		return nil, withUsageLine(ctx.Command, errors.New("name a DAG"))
	}
	return call, nil
}

// command returns the dagu identity command that runs sub on what c names.
func (c *identityCall) command(sub string) string {
	args := []string{"dagu", identityCommandName, sub}
	if c.body.Dag != nil {
		args = append(args, *c.body.Dag)
	}
	if c.body.Identity != nil {
		args = append(args, "--"+identityNameFlag.name, *c.body.Identity)
	}
	if c.query["library"] != "" {
		args = append(args, "--"+identityLibraryFlag.name)
	}
	return cmdutil.ShellQuoteArgs(args) + c.cli.ownerFlags()
}

// printSetup prints the form of setup that format names, and to stderr what the
// tokens name and what to do next.
func (c *identityCall) printSetup(ctx *Context, setup *api.IdentitySetup, format string) error {
	stderr := ctx.Command.ErrOrStderr()
	printLabeled(stderr, "", append([]labeledValue{
		{"Issuer", derefString(setup.Issuer)},
		{"Subject", derefString(setup.Subject)},
		{"Provider", string(setup.Provider)},
	}, identityRows(setup.Provider, &setup.Identity)...))
	for _, note := range setup.Notes {
		_, _ = fmt.Fprintf(stderr, "\n%s\n", printable(note.Message))
	}
	if setup.Error != nil {
		return errors.New(*setup.Error)
	}

	document, next := setup.Cli, "Run the script signed in as an admin of the provider, as with '"+c.command("setup")+" | sh'."
	switch format {
	case identityFormTerraform:
		document, next = setup.Terraform, "Apply the configuration."
	case identityFormKeys:
		if setup.Keys == nil {
			return fmt.Errorf("the provider %s holds no keys of this server, so there are none to send", setup.Provider)
		}
		document, next = setup.Keys, "Run the script signed in as an admin of the provider."
	}
	if document == nil {
		next = "Configure the service that takes the tokens to accept only this issuer, subject, and audience."
	} else {
		_, _ = fmt.Fprintln(stderr)
		if _, err := io.WriteString(ctx.Command.OutOrStdout(), *document); err != nil {
			return fmt.Errorf("write the setup: %w", err)
		}
	}
	_, err := fmt.Fprintf(stderr, "\n%s Then run '%s'.\n", next, c.command("test"))
	return err
}

func identityTestCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "test <dag>",
		Args:  cobra.MaximumNArgs(1),
		Short: "Test that a provider trusts a DAG",
		Long: `Send the provider the token that a run of the DAG gets, and print what it answers.
The DAG does not run. The command fails when the provider refuses the token.

A pass shows whom the provider takes the DAG for, not what that identity may do.
Google Cloud without a service account, and an oidc service, do not show even
that. The command then says what it could not test.

The server sends the token from its own host, so it must be running. Neither the
token nor a credential is printed, and a Vault token is revoked at once. It needs
the right to write and to run the DAG.

Without a DAG, --identity names an identity connection whose scope is namespace
or server.`,
	}, identityRequestFlags, func(ctx *Context, args []string) error {
		call, err := newIdentityCall(ctx, args)
		if err != nil {
			return err
		}
		var tested api.IdentityTest
		if err := callIdentityAPI(ctx, http.MethodPost, "/identity/test", call.body, &tested, call.query); err != nil {
			return err
		}
		return call.printTest(ctx.Command.OutOrStdout(), &tested)
	})
}

// printTest prints the token's claims and the provider's answer, and what the
// trust must hold where the provider did not accept the token. It fails when the
// test failed.
func (c *identityCall) printTest(out io.Writer, tested *api.IdentityTest) error {
	failure, open := "", ""
	switch {
	case !tested.Ok:
		failure = cmp.Or(derefString(tested.Error), "the server gave no reason")
	case tested.Principal == nil:
		open = "whether a run gets access"
	}
	printLabeled(out, "", []labeledValue{
		{"Issuer", tested.Issuer},
		{"Subject", tested.Subject},
		{"Audience", tested.Audience},
		{"Accepted as", derefString(tested.Principal)},
		{"Not tested", open},
		{"Failed", failure},
	})
	texts := tested.Notes
	if tested.Principal == nil {
		texts = append([]string{tested.Trust}, texts...)
	}
	for _, text := range texts {
		_, _ = fmt.Fprintf(out, "\n%s\n", printable(text))
	}
	if !tested.Ok {
		return fmt.Errorf("the test failed. If the provider does not hold that trust, run '%s' and apply what it prints", c.command("setup"))
	}
	return nil
}
