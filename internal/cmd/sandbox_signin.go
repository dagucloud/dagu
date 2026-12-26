// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

func sandboxSignInCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "sign-in [<cli>]",
		Short: "Sign an agent CLI in for the steps of a namespace on this host",
		Long: `Sign the agent CLI in for the agent steps of the namespace that run it in a
sandbox on this host without a model connection or a credential of their own.
Without a CLI, list the CLIs that a person can sign in, and whether each is
signed in.

It opens a sandbox of its own from the default image, adds the CLI as for a step,
and runs the sign-in of the CLI that needs no browser on this host: the CLI shows
a link to open in a browser anywhere, and then takes the code that the page
shows, or waits until the code that it shows is entered there. Dagu deletes the
sandbox once the CLI ends, and only then replaces the earlier sign-in with the
credential that the CLI wrote. A sign-in that ends without one leaves the
earlier sign-in as it was.

Dagu keeps the credential alone in a folder of this host that only the user of
Dagu can open, and never reads it. The CLI keeps its settings and sessions in
the sandbox of each step, as with a key. A command of a step gets the credential
while it runs the CLI, and every agent that uses the sign-in can read it and use
it, as can other programs of its sandbox while the command runs. For a team, or
for steps that run on several workers, use a model connection instead.

  dagu sandbox sign-in claude
  dagu sandbox sign-in --namespace shop codex`,
		Args: cobra.MaximumNArgs(1),
	}, nil, runSandboxSignIn)
}

func runSandboxSignIn(ctx *Context, args []string) error {
	ns, err := signInNamespace(ctx)
	if err != nil {
		return err
	}
	host := sandboxstep.HostOf(ctx.Config)
	list, err := storage.SignIns(host, ns)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return writeSignIns(ctx, list)
	}
	cli := args[0]
	if err := knownSignIn(list, cli); err != nil {
		return err
	}
	scope := signInScope(ctx, ns)
	stderr := ctx.Command.ErrOrStderr()
	sb, err := sandboxstep.OpenSignIn(ctx, host, sandboxstep.SignInRequest{Namespace: ns, CLI: cli, Log: stderr})
	if err != nil {
		return fmt.Errorf("sign %s in%s: %w", cli, scope, err)
	}
	err = runShell(func(vars []string) (*guest.Cmd, error) {
		return sb.Command(ctx, vars)
	}, os.Stdin, os.Stdout, os.Stderr)
	// Close keeps the credential that the CLI wrote.
	if closeErr := sb.Close(); closeErr != nil {
		return fmt.Errorf("sign %s in%s: %w", cli, scope, errors.Join(err, closeErr))
	}
	switch {
	case err != nil:
		return exitStatusOf(ctx, err)
	case !sb.SignedIn():
		return fmt.Errorf("%s ended without a sign-in", cli)
	}
	_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Signed %s in%s.\n", cli, scope)
	return err
}

func sandboxSignOutCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "sign-out <cli>",
		Short: "Delete the sign-in of an agent CLI for a namespace on this host",
		Long: `Delete the credential that the agent CLI keeps for the steps of the namespace on
this host. A sign-in of the CLI that runs meanwhile keeps nothing, and a step
that runs the CLI meanwhile can fail.`,
		Args: cobra.ExactArgs(1),
	}, nil, func(ctx *Context, args []string) error {
		ns, err := signInNamespace(ctx)
		if err != nil {
			return err
		}
		host := sandboxstep.HostOf(ctx.Config)
		list, err := storage.SignIns(host, ns)
		if err != nil {
			return err
		}
		cli := args[0]
		if err := knownSignIn(list, cli); err != nil {
			return err
		}
		scope := signInScope(ctx, ns)
		err = storage.SignOut(ctx, host, ns, cli)
		switch {
		case errors.Is(err, storage.ErrNotFound):
			return fmt.Errorf("%s has no sign-in%s", cli, scope)
		case err != nil:
			return fmt.Errorf("sign %s out%s: %w", cli, scope, err)
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Signed %s out%s.\n", cli, scope)
		return err
	})
}

// signInNamespace returns the namespace of the sign-ins that a command
// addresses: one that exists, as sandboxNamespace finds it, or the ID of one
// that the registry of this host does not hold, as the error of a step on a
// worker names it.
func signInNamespace(ctx *Context) (storage.Namespace, error) {
	ns, _, err := sandboxNamespace(ctx, false)
	id := namedNamespace(ctx.Command)
	if err == nil || !isNamespaceID(id) {
		return ns, err
	}
	p, err := namespaceregistry.New(ctx.Config.Paths.DataDir).GetByID(ctx, id)
	switch {
	case err == nil:
		return storage.NamespaceOf(p), nil
	case !errors.Is(err, namespace.ErrNotFound):
		return storage.Namespace{}, err
	}
	return storage.Namespace{ID: id, Name: id, Remote: true}, nil
}

// isNamespaceID reports whether id is a UUID as the registry of namespaces
// writes one.
func isNamespaceID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

// knownSignIn returns an error that names the CLIs of list, and the shell
// in which a person signs another one in, when cli is none of them.
func knownSignIn(list []storage.SignIn, cli string) error {
	if slices.ContainsFunc(list, func(in storage.SignIn) bool { return in.CLI == cli }) {
		return nil
	}
	names := make([]string, len(list))
	for i, in := range list {
		names[i] = in.CLI
	}
	return fmt.Errorf("%q is no agent CLI that Dagu signs in; these are %s; sign another one in inside a named sandbox with \"dagu sandbox shell NAME -- CLI\"",
		cli, strings.Join(names, ", "))
}

// signInScope names ns, the namespace of a sign-in, at the end of a
// message, while namespaces are on.
func signInScope(ctx *Context, ns storage.Namespace) string {
	if ctx.Config.NamespacesEnabled {
		return " for namespace " + ns.Name
	}
	return ""
}

// writeSignIns writes list as a table.
func writeSignIns(ctx *Context, list []storage.SignIn) error {
	w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "CLI\tSIGNED IN"); err != nil {
		return err
	}
	for _, in := range list {
		signedIn := "no"
		if in.SignedIn {
			signedIn = "yes"
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\n", in.CLI, signedIn); err != nil {
			return err
		}
	}
	return w.Flush()
}
