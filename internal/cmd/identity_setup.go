// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// The forms of a setup, as --format names them.
const (
	identityFormTerraform      = "terraform"
	identityFormCLI            = "cli"
	identityFormCloudFormation = "cloudformation"
)

var (
	identityConnectionFlag = commandLineFlag{
		name:  "connection",
		usage: "Name of the identity connection to set up, in the workspace of the DAG",
	}
	identityDAGFlag = commandLineFlag{
		name:  "dag",
		usage: "DAG that the provider must trust, by name or by the path of its file (required for the scope dag, the default of all but azure)",
	}
	identityFormatFlag = commandLineFlag{
		name:  "format",
		usage: "Print one form alone: terraform, cli, or, for aws, cloudformation (default: every form)",
	}

	// The flags below tell what the admin's cloud holds before the setup.
	identityProviderExistsFlag = commandLineFlag{
		name:   "provider-exists",
		usage:  "The IAM OIDC provider, the pool provider, or the Vault mount exists, from an earlier setup of this server",
		isBool: true,
	}
	identityPoolExistsFlag = commandLineFlag{
		name:   "pool-exists",
		usage:  "The Google Cloud workload identity pool exists",
		isBool: true,
	}
	identityManagedIdentityFlag = commandLineFlag{
		name:  "managed-identity",
		usage: "Name of the Azure managed identity that the client ID belongs to (default: the client ID is an application's)",
	}
	identityResourceGroupFlag = commandLineFlag{
		name:  "resource-group",
		usage: "Azure resource group of --managed-identity",
	}
)

// identityExistingFlags are the flags by which an admin tells what the
// provider holds before the setup.
var identityExistingFlags = map[ir.IdentityProvider][]commandLineFlag{
	ir.IdentityProviderAWS:   {identityProviderExistsFlag},
	ir.IdentityProviderGCP:   {identityPoolExistsFlag, identityProviderExistsFlag},
	ir.IdentityProviderAzure: {identityManagedIdentityFlag, identityResourceGroupFlag},
	ir.IdentityProviderVault: {identityProviderExistsFlag},
}

func identitySetupCommand() *cobra.Command {
	cmd := newIdentityCommand(&cobra.Command{
		Use:   "setup --connection <name>",
		Short: "Print what makes a provider trust the server's tokens",
		Long: `Print the documents that make AWS, Google Cloud, Azure, or Vault trust the
tokens of one DAG, one namespace, or the whole server: a Terraform
configuration, a script for the provider's own CLI, and, for AWS, a script that
creates a CloudFormation stack. They are alternatives; apply one. They grant no
permission beyond the trust.

The target is an identity connection, or a provider with the settings that the
DAG gives it. --dag names the DAG to trust, as 'dagu start' does. The scope dag
needs it, and is the default of every provider but azure. To trust more than one
DAG, pass --scope namespace, for the namespace, or, while namespaces are off,
the DAGs of --workspace, or --scope server.

With --dag, the scope and the audience come from the DAG's identity for the
target where their flags are omitted, and for Vault the mount and the Vault
namespace too. When the DAG has several, the flags choose one.
--vault-namespace= is the root namespace.

Run it where the Dagu server runs, as its user and with its DAGU_HOME. It reads
the server's identity in the data directory, and creates one where there is
none. The server need not run. The command pins no issuer.

The documents for Google Cloud and Vault hold the server's public keys, and the
first one creates the key. After a key rotation, apply a new one: the script
with --provider-exists, which for Google Cloud implies --pool-exists, or the
Terraform configuration with the flags that it had when it made the provider.
Without --provider-exists, a script stops where the provider exists. With it, a
Terraform configuration holds no keys.

The documents go to stdout. What the tokens name, and what to know before
applying a document, goes to stderr.`,
	}, []commandLineFlag{
		identityConnectionFlag, identityDAGFlag, identityWorkspaceFlag, identityFormatFlag,
		identityProviderExistsFlag, identityPoolExistsFlag, identityManagedIdentityFlag, identityResourceGroupFlag,
	}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		name, err := ctx.StringParam(identityConnectionFlag.name)
		if err != nil {
			return err
		}
		if name == "" {
			return withUsageLine(ctx.Command, errors.New("name a provider, as in 'dagu identity setup aws', or an identity connection with --connection"))
		}
		return setUpIdentity(ctx, ir.Identity{Connection: name})
	})
	for _, provider := range ir.IdentityProviders() {
		if provider != ir.IdentityProviderOIDC {
			cmd.AddCommand(identitySetupProviderCommand(provider))
		}
	}
	return cmd
}

func identitySetupProviderCommand(provider ir.IdentityProvider) *cobra.Command {
	flags := slices.Concat(identityTargetFlags(provider),
		[]commandLineFlag{identityDAGFlag, identityWorkspaceFlag, identityFormatFlag}, identityExistingFlags[provider])
	for i := range flags {
		if flags[i].name == "audience" {
			flags[i].usage = strings.Replace(flags[i].usage, "(required)", "(required unless the DAG gives it)", 1)
		}
	}
	short := "Print what makes " + identityProviderTitles[provider] + " trust the server's tokens"
	settings := "the scope and the audience"
	if provider == ir.IdentityProviderVault {
		settings = "the scope, the audience, the mount, and the Vault namespace"
	}
	return newIdentityCommand(&cobra.Command{
		Use:   string(provider),
		Short: short,
		Long: short + ".\n\nWith --dag, omitted settings come from the DAG's identity for the target:\n" +
			settings + ". The defaults below\nare for a DAG without such an identity.",
	}, flags, cobra.NoArgs, func(ctx *Context, _ []string) error {
		target, err := identityTargetOf(ctx, provider)
		if err != nil {
			return err
		}
		return setUpIdentity(ctx, ir.Identity{Target: target})
	})
}

// setUpIdentity prints the setup of the provider of named for the DAG or the
// namespace that the command's flags name. The target of named may lack
// settings.
func setUpIdentity(ctx *Context, named ir.Identity) error {
	defer warnOfNewIdentity(ctx, identityPartsOf(ctx))
	signer := ctx.namespaceStores.IdentitySigner()
	owner, err := identityOwnerOf(ctx, signer)
	if err != nil {
		return err
	}
	var notes []string
	if named.Target != nil {
		note, err := owner.completeTarget(named.Target, ctx.Command.Flags())
		if err != nil {
			return withUsageLine(ctx.Command, err)
		}
		if note != "" {
			notes = append(notes, note)
		}
		if err := validateIdentityTarget(named.Target); err != nil {
			// The note helps where only the audience is missing: of what is
			// required, that alone can come from the DAG.
			given := *named.Target
			given.Audience = cmp.Or(given.Audience, "any")
			if owner.file != "" && given.Validate() == nil {
				err = fmt.Errorf("%w\n%s", err, note)
			}
			return withUsageLine(ctx.Command, err)
		}
	}
	target, err := resolveIdentity(ctx, signer, owner.namespace, named)
	if err != nil {
		return fmt.Errorf("connection %q: %w", named.Connection, err)
	}
	if target.Scope == ir.IdentityScopeDAG && owner.file == "" {
		return withUsageLine(ctx.Command, errNoIdentityDAG(named))
	}
	format, err := identityFormat(ctx, target.Provider)
	if err != nil {
		return withUsageLine(ctx.Command, err)
	}
	existing, err := identityExisting(ctx, target.Provider)
	if err != nil {
		return withUsageLine(ctx.Command, err)
	}
	claims, err := identityClaimsOf(ctx, owner, target)
	if err != nil {
		return err
	}
	jwks, err := identitySetupKeys(ctx, target.Provider)
	if err != nil {
		return err
	}
	documents, err := setup.For(target, claims.issuer, claims.subject, jwks, existing)
	if err != nil && !errors.Is(err, setup.ErrNoSetup) {
		return err
	}

	stderr := ctx.Command.ErrOrStderr()
	dataDir := ctx.Config.Paths.DataDir
	printIdentityClaims(stderr, claims, target, dataDir)
	if err != nil {
		// The relying party pins what was just printed.
		return err
	}
	if _, err := io.WriteString(ctx.Command.OutOrStdout(), identitySetupText(documents, format, identityHostComment(claims.serverID, dataDir))); err != nil {
		return fmt.Errorf("write the setup: %w", err)
	}
	notes = slices.Concat(notes, claims.notes(target.Provider), owner.notes(target.Scope), identityExistingNotes(target.Provider, existing))
	if stack := documents.CloudFormation; stack != nil && stack.QuickCreateLink != "" {
		notes = append(notes, fmt.Sprintf("This link creates the CloudFormation stack in the account that the browser is signed in to, which must be the role's. "+
			"An IAM OIDC provider that exists must already list the audience %s.\n%s", target.Audience, stack.QuickCreateLink))
	}
	for _, note := range notes {
		_, _ = fmt.Fprintf(stderr, "\n%s\n", note)
	}
	return nil
}

// identityParts tells which parts of the server's identity the data directory
// holds.
type identityParts struct{ serverID, key bool }

func identityPartsOf(ctx *Context) identityParts {
	_, err := ctx.serverStores.IdentityKeyStore().Keys(ctx)
	return identityParts{serverID: license.HasServerID(persisfile.LicenseDir(ctx.Config)), key: !errors.Is(err, identity.ErrNoKeySet)}
}

// warnOfNewIdentity warns when the command created a part that before lacks. No
// server has used that part, and the command may run on another host than the
// server.
func warnOfNewIdentity(ctx *Context, before identityParts) {
	created := ""
	switch now := identityPartsOf(ctx); {
	case now.serverID && !before.serverID:
		created = "server ID"
	case now.key && !before.key:
		created = "server's first signing key"
	default:
		return
	}
	_, _ = fmt.Fprintf(ctx.Command.ErrOrStderr(), "\nWARNING: This command just created the %s in %s, so no Dagu server has used this identity yet. "+
		"If the server keeps its data in another directory or on another host, no token of its runs matches the setup. "+
		"Run this command where the Dagu server runs, as its user and with its DAGU_HOME.\n", created, ctx.Config.Paths.DataDir)
}

// identityOwner is whose tokens a setup is for.
type identityOwner struct {
	// namespace is what the sub names, or empty for the default one.
	namespace string
	// file is the DAG's file, or empty for an owner that is no DAG.
	file string
	// dag names the DAG in a run that is given its file, and served in a run
	// that the server or the scheduler starts, which follow the links of the
	// file. typed names it in a run that is given arg, the value of --dag.
	dag, served, typed identity.DAGRef
	arg                string
	// targets are the targets of the identities that the DAGs in the file
	// name.
	targets []ir.IdentityTarget
}

// identityOwnerOf returns the DAG that --dag names, or else the namespace or
// the workspace that the command addresses.
func identityOwnerOf(ctx *Context, signer *identity.Signer) (identityOwner, error) {
	namespaceName, err := identityNamespace(ctx)
	if err != nil {
		return identityOwner{}, err
	}
	arg, err := ctx.StringParam(identityDAGFlag.name)
	if err != nil {
		return identityOwner{}, err
	}
	if arg == "" {
		return identityOwner{namespace: namespaceName}, nil
	}
	dag, typed, err := identityDAG(ctx, signer, arg)
	if err != nil {
		return identityOwner{}, err
	}
	owner := identityOwner{file: dag.SourceFile, typed: typed, arg: arg}
	if owner.namespace, owner.dag, err = signer.DAGClaims(dag); err != nil {
		return identityOwner{}, fmt.Errorf("the DAG %s: %w", arg, err)
	}
	if ctx.Command.Flags().Changed(identityWorkspaceFlag.name) && owner.namespace != namespaceName {
		return identityOwner{}, fmt.Errorf("the DAG %s is of the workspace %s, not of the one that --%s names",
			arg, cmp.Or(owner.namespace, secretGlobalWorkspaceName), identityWorkspaceFlag.name)
	}
	followed := *dag
	if followed.SourceFile, err = filepath.EvalSymlinks(dag.SourceFile); err != nil {
		return identityOwner{}, err
	}
	if _, owner.served, err = signer.DAGClaims(&followed); err != nil {
		return identityOwner{}, err
	}
	owner.targets = identityTargetsIn(ctx, signer, owner.namespace, dag)
	return owner, nil
}

// identityTargetsIn returns the targets of the identities that dag and the DAGs
// in its file name.
func identityTargetsIn(ctx *Context, signer *identity.Signer, namespaceName string, dag *ir.DAG) []ir.IdentityTarget {
	var targets []ir.IdentityTarget
	for _, defined := range append(slices.Collect(maps.Values(dag.LocalDAGs)), dag) {
		named := defined.SecretIdentities()
		for _, step := range defined.IdentitySteps() {
			named = append(named, defined.IdentitiesOf(step)...)
		}
		for _, one := range named {
			// No run gets a token for a connection that cannot be read.
			if target, err := resolveIdentity(ctx, signer, namespaceName, one); err == nil {
				targets = append(targets, target)
			}
		}
	}
	return targets
}

// resolveIdentity returns the settings of named, with every default filled in:
// those of the connection of namespaceName when named names one.
func resolveIdentity(ctx *Context, signer *identity.Signer, namespaceName string, named ir.Identity) (ir.IdentityTarget, error) {
	target := named.Target
	if target == nil {
		conn, err := signer.Connection(ctx, connection.Key{Workspace: secret.NormalizeWorkspace(namespaceName), Name: named.Connection})
		if err != nil {
			return ir.IdentityTarget{}, err
		}
		if target = conn.Identity; target == nil {
			return ir.IdentityTarget{}, connection.ErrNotIdentityConnection
		}
	}
	return target.WithDefaults(), nil
}

// identityDAG returns the DAG that arg names, as 'dagu start' finds it, and
// what names it in a run that is given arg. It refuses a DAG that the addressed
// namespace cannot run.
func identityDAG(ctx *Context, signer *identity.Signer, arg string) (*ir.DAG, identity.DAGRef, error) {
	if spec.IsTestFile(arg) {
		return nil, identity.DAGRef{}, fmt.Errorf("%s: %w", arg, spec.ErrTestFile)
	}
	options := []spec.LoadOption{spec.WithoutEval(), spec.SkipSchemaValidation(), spec.SkipSkillRead()}
	dag, err := ctx.loadDAGArg(arg, options...)
	if err != nil {
		return nil, identity.DAGRef{}, err
	}
	_, typed, err := signer.DAGClaims(dag)
	if err != nil {
		return nil, identity.DAGRef{}, fmt.Errorf("the DAG %s: %w", arg, err)
	}
	// The checks below compare names, and the sub holds the path or the name.
	paths := ctx.Config.Paths
	for _, dir := range []string{signer.DAGsDir, signer.LibraryDir, paths.NamespacesDir, paths.DAGsDir} {
		path, err := listedPath(dir, dag.SourceFile)
		if err != nil {
			return nil, identity.DAGRef{}, err
		}
		if path == "" {
			continue
		}
		if path != dag.SourceFile {
			if dag, err = ctx.loadDAGArg(path, options...); err != nil {
				return nil, identity.DAGRef{}, err
			}
		}
		break
	}
	if err := ctx.checkDAGOwner(arg, dag.SourceFile); err != nil {
		return nil, identity.DAGRef{}, err
	}
	if err := ctx.namespaceStores.CheckStart(ctx, dag.SourceFile); err != nil {
		return nil, identity.DAGRef{}, err
	}
	return dag, typed, nil
}

// listedPath returns path as one below dir, with each name as its directory
// lists it, or "" when no directory of path is dir. A file system that ignores
// case also finds a file by other spellings, and a link leads to dir by another
// path. A run that starts by schedule has none of those in its sub.
func listedPath(dir, path string) (string, error) {
	root, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var names []string // From the file up.
	for found := false; !found; {
		parent := filepath.Dir(path)
		if parent == path {
			return "", nil
		}
		names, path = append(names, filepath.Base(path)), parent
		info, err := os.Stat(path)
		found = err == nil && os.SameFile(root, info)
	}
	for _, name := range slices.Backward(names) {
		if name, err = listedName(dir, name); err != nil {
			return "", err
		}
		dir = filepath.Join(dir, name)
	}
	return dir, nil
}

// listedName returns the entry of dir that name finds, as dir lists it.
func listedName(dir, name string) (string, error) {
	if !fileutil.IsCaseInsensitiveFS(filepath.Join(dir, name)) {
		return name, nil
	}
	entries, err := fileutil.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("list the directory of the DAG: %w", err)
	}
	listed := name
	for _, entry := range entries {
		if entry.Name() == name {
			return name, nil
		}
		if strings.EqualFold(entry.Name(), name) {
			listed = entry.Name()
		}
	}
	return listed, nil
}

// subject returns the sub of the owner's tokens of scope.
func (o identityOwner) subject(server identity.Server, scope ir.IdentityScope) (string, error) {
	if o.file != "" {
		// A DAG whose path a sub cannot hold gets no token of any scope.
		if _, err := server.Subject(ir.IdentityScopeDAG, o.namespace, o.dag); err != nil {
			return "", err
		}
	}
	if scope == ir.IdentityScopeDAG && o.dag != o.served {
		return "", fmt.Errorf("%s is behind a symbolic link, so its sub depends on how a run starts: it is %s for 'dagu start', and %s for a run that the server starts, if it finds the file. "+
			"Put the file itself in the DAG directory, or give the identity the scope namespace", o.file, o.dag, o.served)
	}
	return server.Subject(scope, o.namespace, o.dag)
}

// errNoIdentityDAG reports that the scope of named is dag and that --dag names
// none. It says what to type.
func errNoIdentityDAG(named ir.Identity) error {
	const problem = "the scope of the identity is dag, so the setup is for one DAG: add --dag <name>"
	if named.Target == nil {
		return errors.New(problem)
	}
	return errors.New(problem + ", or --scope namespace for every DAG of the namespace")
}

// identityChoices returns the settings by which a setup for provider chooses
// among the DAG's identities for one role, pool provider, or client ID.
func identityChoices(provider ir.IdentityProvider) []identitySetting {
	keys := []string{identityAccountSetting, "mount", identityVaultNamespaceSetting, "audience"}
	choices := slices.DeleteFunc(identitySettingsOf(provider), func(s identitySetting) bool { return !slices.Contains(keys, s.key) })
	return append(choices, identitySetting{
		key:    identityScopeSetting,
		target: func(t *ir.IdentityTarget) *string { return (*string)(&t.Scope) },
	})
}

// completeTarget gives target the settings of identityChoices that no flag
// gives, from the DAG's identity that matches every flag given. It refuses to
// choose among several, and leaves target as it is when none matches. The note
// says which identities of the DAG the setup does not hold for.
func (o identityOwner) completeTarget(target *ir.IdentityTarget, flags *pflag.FlagSet) (string, error) {
	*target = trimVaultNamespace(*target)
	if o.file == "" {
		return identitySettingsNote(target.WithDefaults()), nil
	}
	choices := identityChoices(target.Provider)
	valuesOf := func(target ir.IdentityTarget) []string {
		var values []string
		for _, choice := range choices {
			values = append(values, *choice.target(&target))
		}
		return values
	}
	var own [][]string
	for _, one := range o.targets {
		if slices.Equal(identityTrustOf(one), identityTrustOf(*target)) {
			own = append(own, valuesOf(trimVaultNamespace(one)))
		}
	}
	slices.SortFunc(own, slices.Compare)
	own = slices.CompactFunc(own, slices.Equal)

	given := map[int]string{} // By the index in choices.
	for i, value := range valuesOf(*target) {
		switch key := choices[i].key; {
		case value != "",
			// No flag means no account: the DAG does not say who gets access.
			key == identityAccountSetting,
			// An empty flag means the root namespace.
			key == identityVaultNamespaceSetting && flags.Changed(identityFlagName(key)):
			given[i] = value
		}
	}
	matching := slices.DeleteFunc(slices.Clone(own), func(values []string) bool {
		for i, value := range given {
			if values[i] != value {
				return true
			}
		}
		return false
	})

	remedy := "Each needs a setup of its own."
	switch target.Provider {
	case ir.IdentityProviderAWS:
		remedy = "The role trusts one sub and one audience, so these identities need the same scope and audience, or a role each."
	case ir.IdentityProviderVault:
		remedy = "Each role needs a setup of its own. Identities of one mount and Vault namespace share a role, which trusts one sub and one audience, so they need the same scope and audience, or a role each."
	case ir.IdentityProviderAzure:
		// Issuer and subject are unique among the credentials of a client.
		remedy = "Each scope needs a setup of its own. A client ID takes one audience for each sub, so identities of one scope need the same audience, or a client ID each."
	case ir.IdentityProviderGCP, ir.IdentityProviderOIDC:
	}
	switch len(matching) {
	case 0:
		const none = "WARNING: No identity of the DAG matches this setup."
		filled := target.WithDefaults()
		if len(own) == 0 {
			return strings.TrimSpace(none + " " + identitySettingsNote(filled)), nil
		}
		return none + " Those for this target have these flags:" + identityFlagLines(choices, own, append(own, valuesOf(filled))), nil
	case 1:
		for i, choice := range choices {
			*choice.target(target) = matching[0][i]
		}
		others := slices.DeleteFunc(slices.Clone(own), func(values []string) bool { return slices.Equal(values, matching[0]) })
		if len(others) == 0 {
			return "", nil
		}
		return fmt.Sprintf("WARNING: The DAG has other identities for this target, which this setup gives no access:%s\n%s",
			identityFlagLines(choices, others, own), remedy), nil
	}
	return "", fmt.Errorf("the DAG has several identities for this target: choose one by its flags%s\n%s",
		identityFlagLines(choices, matching, own), remedy)
}

// identityFlagLines returns a line for each of identities, the values of
// choices, with the flags whose values are not the same in all.
func identityFlagLines(choices []identitySetting, identities, all [][]string) string {
	var lines strings.Builder
	for _, values := range identities {
		lines.WriteString("\n ")
		for i, choice := range choices {
			if slices.ContainsFunc(all, func(other []string) bool { return other[i] != all[0][i] }) {
				lines.WriteString(" --" + identityFlagName(choice.key) + "=" + cmdutil.ShellQuote(values[i]))
			}
		}
	}
	return lines.String()
}

// trimVaultNamespace returns target with its Vault namespace in one spelling:
// Vault prints it with a trailing slash, and takes it with and without.
func trimVaultNamespace(target ir.IdentityTarget) ir.IdentityTarget {
	if target.Vault != nil {
		vault := *target.Vault
		vault.Namespace = strings.Trim(vault.Namespace, "/")
		target.Vault = &vault
	}
	return target
}

// identityTrustOf returns the settings of target that say what at the provider
// holds the trust, such as the IAM role, without those of identityChoices.
func identityTrustOf(target ir.IdentityTarget) []string {
	trust := []string{string(target.Provider)}
	switch target.Provider {
	case ir.IdentityProviderAWS:
		return append(trust, target.AWS.RoleARN)
	case ir.IdentityProviderGCP:
		return append(trust, target.GCP.PoolProvider)
	case ir.IdentityProviderAzure:
		return append(trust, strings.ToLower(target.Azure.TenantID), strings.ToLower(target.Azure.ClientID))
	case ir.IdentityProviderVault:
		return append(trust, strings.TrimRight(target.Vault.Address, "/"), target.Vault.Role)
	case ir.IdentityProviderOIDC:
	}
	return trust
}

// notes returns what an admin must know of the DAGs that share the owner's sub
// of scope.
func (o identityOwner) notes(scope ir.IdentityScope) []string {
	switch {
	case o.file == "":
		return nil
	case scope != ir.IdentityScopeDAG:
		return []string{fmt.Sprintf("The scope of the identity is %s, so the provider trusts every DAG of the %s, not only %s.", scope, scope, o.dag.Path)}
	case o.dag.Source == identity.DAGSourceInline:
		return []string{fmt.Sprintf("%s is outside the DAG directory, so its sub is that of an inline DAG. Any inline DAG of the namespace that is named %s has the same sub.", o.file, o.dag.Path)}
	case o.typed != o.dag:
		return []string{fmt.Sprintf("The DAG is %s. A run that is started as %s has the sub of %s, and the provider refuses it.", o.dag, o.arg, o.typed)}
	}
	return nil
}

// identityClaims is what the tokens of an identity name.
type identityClaims struct {
	serverID string
	issuer   string
	subject  string
	// source says who publishes the keys at the issuer, as Server.IssuerSource
	// does.
	source string
	pinned bool
	// cloudHasKeys reports whether Dagu Cloud acknowledged the keys that the
	// server publishes now, and cloudError why the last upload failed.
	cloudHasKeys bool
	cloudError   string
}

// identityClaimsOf returns what the tokens for target name in the runs of
// owner. It pins no issuer.
func identityClaimsOf(ctx *Context, owner identityOwner, target ir.IdentityTarget) (identityClaims, error) {
	server, err := ctx.serverStores.IdentityServer()
	if err != nil {
		return identityClaims{}, err
	}
	subject, err := owner.subject(server, target.Scope)
	if err != nil {
		return identityClaims{}, err
	}
	pinned, err := ctx.serverStores.IdentityKeyStore().Issuer(ctx)
	if err != nil {
		return identityClaims{}, err
	}
	issuer, err := server.ChooseIssuer(ctx, pinned)
	if err != nil {
		return identityClaims{}, err
	}
	claims := identityClaims{serverID: server.ID, issuer: issuer, subject: subject, source: server.IssuerSource(issuer), pinned: pinned != ""}
	if claims.source == identity.IssuerCloud {
		// Status uploads nothing, so it has no audit entry to record.
		uploader, err := ctx.serverStores.IdentityUploader(ctx, nil)
		if err != nil {
			return identityClaims{}, err
		}
		status := uploader.Status(ctx)
		claims.cloudHasKeys, claims.cloudError = !status.AcknowledgedAt.IsZero(), status.Error
	}
	return claims, nil
}

// notes returns what can keep provider from accepting tokens with the claims.
func (c identityClaims) notes(provider ir.IdentityProvider) []string {
	var notes []string
	if !c.pinned {
		pin := c.source
		if pin == identity.IssuerStatic {
			pin = c.issuer
		}
		notes = append(notes, fmt.Sprintf("The issuer is not pinned yet: a license or public_url can still change it before the first token, and the setup would then trust the wrong one. "+
			"To pin it, run 'dagu identity issuer set %s'.", pin))
	}
	if c.source == identity.IssuerCloud && !c.cloudHasKeys {
		note := "Dagu Cloud has not acknowledged the server's keys yet"
		if c.cloudError != "" {
			note += ": " + c.cloudError
		}
		if identitySetupHoldsKeys(provider) {
			note += fmt.Sprintf(". %s does not read them there, since the setup holds them.", identityProviderTitles[provider])
		} else {
			note += fmt.Sprintf(". %s refuses the server's tokens until it has. 'dagu identity show' tells when it has.", identityProviderTitles[provider])
		}
		notes = append(notes, note)
	}
	return notes
}

// identitySetupHoldsKeys reports whether the setup of provider holds the
// server's public keys, rather than leaving the provider to read them at the
// issuer.
func identitySetupHoldsKeys(provider ir.IdentityProvider) bool {
	return provider == ir.IdentityProviderGCP || provider == ir.IdentityProviderVault
}

// identitySetupKeys returns the JSON Web Key Set for the setup of provider, or
// nil when that holds no keys. It creates the server's first key.
func identitySetupKeys(ctx *Context, provider ir.IdentityProvider) ([]byte, error) {
	if !identitySetupHoldsKeys(provider) {
		return nil, nil
	}
	now := time.Now()
	keys, err := identity.EnsureKeys(ctx, ctx.serverStores.IdentityKeyStore(), now)
	if err != nil {
		return nil, err
	}
	return json.Marshal(keys.JWKS(now))
}

// identitySettingsNote names the settings without which the tokens of a DAG
// that names target have another sub or audience, or returns "".
func identitySettingsNote(target ir.IdentityTarget) string {
	defaults := target
	defaults.Scope, defaults.Audience = "", ""
	defaults = defaults.WithDefaults()
	var settings []string
	if target.Scope != defaults.Scope {
		settings = append(settings, "scope: "+string(target.Scope))
	}
	// A provider without a default audience requires one in the DAG anyway.
	if defaults.Audience != "" && target.Audience != defaults.Audience {
		settings = append(settings, "audience: "+target.Audience)
	}
	if len(settings) == 0 {
		return ""
	}
	return fmt.Sprintf("The identity in the DAG must set %s, or its tokens do not match the setup.", strings.Join(settings, " and "))
}

// identityFormat returns the form that --format names, or "" for all that
// provider has.
func identityFormat(ctx *Context, provider ir.IdentityProvider) (string, error) {
	format, err := ctx.StringParam(identityFormatFlag.name)
	if err != nil {
		return "", err
	}
	switch format {
	case "", identityFormTerraform, identityFormCLI:
		return format, nil
	case identityFormCloudFormation:
		if provider != ir.IdentityProviderAWS {
			return "", fmt.Errorf("--%s %s is for aws only", identityFormatFlag.name, format)
		}
		return format, nil
	}
	return "", fmt.Errorf("--%s must be %s, %s, or %s", identityFormatFlag.name,
		identityFormTerraform, identityFormCLI, identityFormCloudFormation)
}

// identityExisting returns what the command's flags tell of what provider
// holds. It refuses a flag of another provider.
func identityExisting(ctx *Context, provider ir.IdentityProvider) (setup.Existing, error) {
	for _, flags := range identityExistingFlags {
		for _, flag := range flags {
			if ctx.Command.Flags().Changed(flag.name) && !slices.Contains(identityExistingFlags[provider], flag) {
				return setup.Existing{}, fmt.Errorf("--%s is not for %s", flag.name, provider)
			}
		}
	}
	// The command of one provider lacks the flags of the others.
	value := func(flag commandLineFlag) string {
		if given := ctx.Command.Flags().Lookup(flag.name); given != nil {
			return given.Value.String()
		}
		return ""
	}
	existing := setup.Existing{
		Provider: value(identityProviderExistsFlag) == "true",
		Pool:     value(identityPoolExistsFlag) == "true",
	}
	managed := setup.AzureManagedIdentity{ResourceGroup: value(identityResourceGroupFlag), Name: value(identityManagedIdentityFlag)}
	if (managed.Name == "") != (managed.ResourceGroup == "") {
		return setup.Existing{}, fmt.Errorf("--%s and --%s are given together", identityManagedIdentityFlag.name, identityResourceGroupFlag.name)
	}
	if managed.Name != "" {
		existing.ManagedIdentity = &managed
	}
	return existing, nil
}

// identityExistingNotes returns which flags to pass when provider already
// holds a part of what the setup creates.
func identityExistingNotes(provider ir.IdentityProvider, existing setup.Existing) []string {
	switch {
	case provider == ir.IdentityProviderAWS && !existing.Provider:
		return []string{"The setup creates the IAM OIDC provider of the issuer. If an earlier setup of this server did, pass --provider-exists."}
	case provider == ir.IdentityProviderGCP && !existing.Provider && !existing.Pool:
		return []string{"The setup creates the pool and its provider. If the pool exists, pass --pool-exists. If an earlier setup of this server created the provider, pass --provider-exists."}
	case provider == ir.IdentityProviderGCP && !existing.Provider:
		return []string{"The setup creates the provider in the pool. If an earlier setup of this server did, pass --provider-exists."}
	case provider == ir.IdentityProviderAzure && existing.ManagedIdentity == nil:
		return []string{"The setup is for the client ID of an application. For that of a managed identity, pass --managed-identity and --resource-group."}
	case provider == ir.IdentityProviderVault && !existing.Provider:
		return []string{"The setup enables the auth method. If an earlier setup of this server did, pass --provider-exists."}
	}
	return nil
}

func printIdentityClaims(out io.Writer, claims identityClaims, target ir.IdentityTarget, dataDir string) {
	pin := "not pinned"
	if claims.pinned {
		pin = "pinned"
	}
	rows := []labeledValue{
		{"Issuer", fmt.Sprintf("%s (%s, %s)", claims.issuer, issuerSourceText(new(api.IdentityIssuerSource(claims.source))), pin)},
		{"Subject", claims.subject},
		{"Audience", target.Audience},
		{"Server ID", claims.serverID},
		{"Data directory", dataDir},
	}
	if target.Vault != nil {
		// The Vault CLI sends the admin's token to VAULT_ADDR, so the admin
		// compares the two.
		rows = append(rows, labeledValue{"Vault address", target.Vault.Address})
	}
	printLabeled(out, "", rows)
	_, _ = fmt.Fprintln(out)
}

// identityHostComment returns the head comment of a document, which says whose
// identity the setup is for.
func identityHostComment(serverID, dataDir string) string {
	// An interactive zsh runs a pasted comment as a command, so the comment
	// holds no character that a shell reads.
	plain := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" .,:/_-", r) {
			return r
		}
		return '_'
	}, filepath.ToSlash(dataDir))
	return fmt.Sprintf("# Dagu server ID: %s\n# Data directory: %s\n#\n", serverID, plain)
}

// identitySetupText returns the form of documents that format names, or every
// form under its own heading. Each form starts with head.
func identitySetupText(documents *setup.Setup, format, head string) string {
	type form struct{ format, title, text string }
	forms := []form{
		{identityFormTerraform, "Terraform", documents.Terraform},
		{identityFormCLI, "CLI", documents.CLI},
	}
	if stack := documents.CloudFormation; stack != nil {
		forms = append(forms, form{identityFormCloudFormation, "CloudFormation", stack.CLI})
	}
	var sections []string
	for _, form := range forms {
		text := head + strings.TrimSuffix(form.text, "\n") + "\n"
		if format == form.format {
			return text
		}
		sections = append(sections, fmt.Sprintf("==> %s (--format %s)\n\n%s", form.title, form.format, text))
	}
	return strings.Join(sections, "\n")
}
