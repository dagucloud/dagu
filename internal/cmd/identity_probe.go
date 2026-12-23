// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

var identityWorkspaceFlag = commandLineFlag{
	name:  connectionWorkspaceFlag.name,
	usage: "Workspace whose DAGs the token stands for while namespaces are off (default: none, the DAGs without a workspace label)",
}

// errIdentityWorkspaceInNamespaces refuses --workspace while namespaces are on.
var errIdentityWorkspaceInNamespaces = errors.New("--workspace is not used while namespaces are on: --namespace names the namespace whose DAGs the token stands for")

func identityTestCommand() *cobra.Command {
	var providers []*cobra.Command
	for _, provider := range ir.IdentityProviders() {
		providers = append(providers, identityTestProviderCommand(provider))
	}
	return identityGroup(&cobra.Command{
		Use:   "test",
		Short: "Test that a provider accepts the server's tokens",
		Long: `Mint a token for the target that the flags describe, trade it once with the
provider, and print the token's issuer, sub, and audience, what the trust at
the provider must hold, and the provider's answer. No DAG has to run.

With the scope dag, the token's sub names the test and no DAG, so a provider
that trusts one DAG refuses it. The trust is then shown for the sub of a DAG,
with <path> in place of the DAG's path.

It uses the key and the issuer in the data directory, so the server need not
run, and the trade starts from this host. As a run does, the first token creates
the key and pins the issuer. When Dagu Cloud is the issuer, it gets the key
first. 'dagu connection test' tests the settings of an identity connection from
the server's host.

The command prints neither the token nor a credential, and fails when the
provider refuses the token. A Vault token is revoked at once.`,
	}, providers...)
}

func identityTestProviderCommand(provider ir.IdentityProvider) *cobra.Command {
	return newIdentityCommand(&cobra.Command{
		Use:   string(provider),
		Short: "Test the server's tokens at " + identityProviderTitles[provider],
	}, append(identityTargetFlags(provider), identityWorkspaceFlag), cobra.NoArgs, func(ctx *Context, _ []string) error {
		target, err := identityTargetOf(ctx, provider)
		if err != nil {
			return err
		}
		if err := validateIdentityTarget(target); err != nil {
			return withUsageLine(ctx.Command, err)
		}
		namespace, err := identityNamespace(ctx)
		if err != nil {
			return err
		}
		prober, err := ctx.serverStores.IdentityProber()
		if err != nil {
			return err
		}
		uploader, err := newCommandIdentityUploader(ctx)
		if err != nil {
			return err
		}
		if uploader != nil {
			uploader.UploadForRun(ctx)
		}
		result, err := prober.Test(ctx, probe.Request{Target: *target, Name: string(provider), Namespace: namespace})
		if err != nil {
			return err
		}
		return printIdentityTest(ctx.Command.OutOrStdout(), string(provider), result)
	})
}

// identityNamespace returns the namespace of the tokens that the command mints:
// the one it addresses, or, while namespaces are off, the workspace that
// --workspace names, empty for none.
func identityNamespace(ctx *Context) (string, error) {
	name, err := ctx.StringParam(identityWorkspaceFlag.name)
	if err != nil {
		return "", err
	}
	name = strings.TrimSpace(name)
	switch {
	case ctx.Config.NamespacesEnabled && name != "":
		return "", errIdentityWorkspaceInNamespaces
	case ctx.Config.NamespacesEnabled:
		return ctx.namespace.Name, nil
	case name == "" || name == secretGlobalWorkspaceName:
		return "", nil
	}
	return name, workspace.ValidateRunWorkspace(name)
}

// identityTestResult returns what the server reported of a test of an identity
// connection.
func identityTestResult(resp *api.ConnectionTestResponse) *probe.Result {
	result := &probe.Result{
		Issuer:    resp.Identity.Issuer,
		Subject:   resp.Identity.Subject,
		Audience:  resp.Identity.Audience,
		Trust:     resp.Identity.Trust,
		Principal: derefString(resp.Identity.Principal),
		Notes:     resp.Identity.Notes,
	}
	for _, service := range resp.Services {
		if !service.Ok {
			result.Failure = cmp.Or(derefString(service.Error), "the server gave no reason")
		}
	}
	return result
}
