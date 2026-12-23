// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
)

const (
	testPoolProvider = "projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka"
	testTenantID     = "11111111-2222-4333-8444-555555555555"
	testClientID     = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

	// awsIdentityDAG is a DAG whose step call has the identity of awsSetup.
	awsIdentityDAG = "steps:\n  - id: call\n    identity: {aws: " + testRoleARN + "}\n    run: echo ok\n"
)

// awsSetup returns the arguments of the setup of testRoleARN.
func awsSetup(args ...string) []string {
	return append([]string{"aws", "--role-arn", testRoleARN}, args...)
}

func (h namespacesHome) setUpIdentity(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	return h.runDagu(t, []*cobra.Command{Identity()}, append([]string{"identity", "setup"}, args...)...)
}

// The setup names the issuer and the sub that the tokens of the DAG's runs
// carry, wherever the DAG's file lies, and pins no issuer.
func TestIdentitySetupMatchesToken(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		namespace string
		file      string // Relative to the DAG directory.
		yaml      string
		dag       string // As --dag gets it, or empty for the file's path.
		subject   string
	}{
		"Name":             {"", "etl/daily.yaml", awsIdentityDAG, "etl/daily", ":namespace:default:dag:etl/daily"},
		"Path":             {"", "etl/daily.yaml", awsIdentityDAG, "", ":namespace:default:dag:etl/daily"},
		"YmlExtension":     {"", "weekly.yml", awsIdentityDAG, "weekly.yml", ":namespace:default:dag:weekly.yml"},
		"Workspace":        {"", "daily.yaml", "labels: [workspace=ops]\n" + awsIdentityDAG, "daily", ":namespace:ops:dag:daily"},
		"Library":          {"", "library/shared.yaml", awsIdentityDAG, "", ":namespace:default:library:shared"},
		"Inline":           {"", "../elsewhere/daily.yaml", awsIdentityDAG, "", ":namespace:default:inline:daily"},
		"OwnScope":         {"", "daily.yaml", "identity: {aws: {role_arn: '" + testRoleARN + "', scope: namespace}}\nsteps:\n  - {id: call, run: ls}\n", "daily", ":namespace:default"},
		"OwnAudience":      {"", "daily.yaml", "steps:\n  - {id: call, run: ls, identity: {aws: {role_arn: '" + testRoleARN + "', audience: dagu}}}\n", "daily", ":namespace:default:dag:daily"},
		"Namespace":        {"weather", "namespaces/weather/etl/daily.yaml", awsIdentityDAG, "etl/daily", ":namespace:weather:dag:etl/daily"},
		"NamespaceLibrary": {"weather", "library/shared.yaml", awsIdentityDAG, "", ":namespace:weather:library:shared"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, tt.namespace != "")
			path := h.write(t, tt.file, tt.yaml)
			if tt.dag == "" {
				tt.dag = path
			}
			args := awsSetup("--dag", tt.dag)
			if tt.namespace != "" {
				args = append(args, "--namespace", tt.namespace)
			}
			stdout, stderr, err := h.setUpIdentity(t, args...)
			require.NoError(t, err)
			assert.NoFileExists(t, filepath.Join(h.home, "data", "identity", "issuer"))
			assert.Contains(t, stderr, "The issuer is not pinned yet")

			ctx, err := NewContext(h.command(t, "start", tt.namespace), nil)
			require.NoError(t, err)
			dag, err := ctx.loadDAGArg(tt.dag)
			require.NoError(t, err)
			run := identity.Run{DAG: dag, ID: "run", AttemptID: "attempt"}
			token, err := ctx.namespaceStores.IdentitySigner().Source(run).Token(ctx, identity.TokenRequest{Provider: "aws", Step: "call"})
			require.NoError(t, err)
			require.True(t, strings.HasSuffix(token.Subject, tt.subject), token.Subject)
			assert.Regexp(t, `Issuer: +`+token.Issuer+` \(`, stderr)
			assert.Regexp(t, `Subject: +`+token.Subject+`\n`, stderr)
			assert.Regexp(t, `Audience: +`+token.Audience+`\n`, stderr)
			// Once in each form.
			assert.Equal(t, 3, strings.Count(stdout, token.Subject+`"`))
		})
	}
}

// Without a DAG, and at a scope that names none, the sub is that of the
// namespace, of the workspace, or of the server.
func TestIdentitySetupScope(t *testing.T) {
	t.Parallel()
	azure := []string{"azure", "--tenant-id", testTenantID, "--client-id", testClientID}
	for name, tt := range map[string]struct {
		namespace string
		args      []string
		subject   string
		note      string
	}{
		"Workspace":        {"", awsSetup("--scope=namespace", "--workspace=ops"), ":namespace:ops", "The identity in the DAG must set scope: namespace, or"},
		"DefaultNamespace": {"", awsSetup("--scope=namespace", "--audience=dagu"), ":namespace:default", "must set scope: namespace and audience: dagu, or"},
		"Namespace":        {"weather", awsSetup("--scope=namespace", "--namespace=weather"), ":namespace:weather", "scope: namespace"},
		"Server":           {"", awsSetup("--scope=server", "--dag=daily"), "", "trusts every DAG of the server, not only daily"},
		"AzureDefault":     {"", append(azure, "--dag=daily"), ":namespace:ops", "trusts every DAG of the namespace, not only daily"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, tt.namespace != "")
			h.write(t, "daily.yaml", "labels: [workspace=ops]\n"+awsIdentityDAG)
			stdout, stderr, err := h.setUpIdentity(t, tt.args...)
			require.NoError(t, err)
			assert.Regexp(t, `Subject: +server:[0-9a-f-]{36}`+tt.subject+`\n`, stderr)
			assert.Regexp(t, `server:[0-9a-f-]{36}`+tt.subject+`"`, stdout)
			assert.Contains(t, stderr, tt.note)
		})
	}
}

// A command that would print a sub that no token carries, or the wrong
// provider's setup, prints nothing.
func TestIdentitySetupRefusals(t *testing.T) {
	t.Parallel()
	google := []string{"gcp", "--pool-provider", testPoolProvider}
	longDir := strings.Repeat("x", 80)
	for name, tt := range map[string]struct {
		namespace string
		args      []string
		err       string
	}{
		"NoProvider":            {"", nil, "name a provider"},
		"UnknownProvider":       {"", []string{"oidc"}, `unknown command "oidc"`},
		"NoDAG":                 {"", awsSetup(), "add --dag <name>, or --scope namespace for every DAG of the namespace"},
		"MissingDAG":            {"", awsSetup("--dag=nosuch"), "nosuch"},
		"TestFile":              {"", awsSetup("--dag=daily.test.yaml"), "a test file is not a DAG"},
		"OtherWorkspace":        {"", awsSetup("--dag=daily", "--workspace=dev"), "the DAG daily is of the workspace global"},
		"TwoWorkspaces":         {"", awsSetup("--dag=two"), "name no single valid workspace"},
		"OtherNamespace":        {"weather", awsSetup("--dag=../intraday/hourly", "--namespace=weather"), "belongs to namespace intraday"},
		"LongGoogleSubject":     {"", append(google, "--dag="+longDir+"/daily"), "at most 127"},
		"UnknownForm":           {"", awsSetup("--dag=daily", "--format=json"), "--format must be terraform, cli, or cloudformation"},
		"CloudFormationForGCP":  {"", append(google, "--dag=daily", "--format=cloudformation"), "--format cloudformation is for aws only"},
		"HalfOfManagedIdentity": {"", []string{"azure", "--tenant-id", testTenantID, "--client-id", testClientID, "--managed-identity=loader"}, "--managed-identity and --resource-group are given together"},
		"InvalidSetting":        {"", []string{"aws", "--role-arn=dagu", "--dag=daily"}, "--role-arn"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, tt.namespace != "")
			h.file(t, "daily.yaml")
			h.file(t, longDir+"/daily.yaml")
			h.file(t, "namespaces/intraday/hourly.yaml")
			h.write(t, "two.yaml", "labels: [workspace=dev, workspace=ops]\n"+awsIdentityDAG)
			stdout, _, err := h.setUpIdentity(t, tt.args...)
			require.ErrorContains(t, err, tt.err)
			assert.Empty(t, stdout)
		})
	}
}

// The server follows the link of a DAG's file and 'dagu start <path>' does not,
// so the two give the DAG two subs, and no setup for one DAG holds for both.
func TestIdentitySetupLinkedFile(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	link := filepath.Join(h.dags, "daily.yaml")
	if err := os.Symlink(h.file(t, "releases/7/daily.yaml"), link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	stdout, _, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.ErrorContains(t, err, "is behind a symbolic link")
	require.ErrorContains(t, err, "dag:daily for 'dagu start', and dag:releases/7/daily for a run that the server starts, if it finds the file")
	assert.Empty(t, stdout)

	_, stderr, err := h.setUpIdentity(t, awsSetup("--dag=daily", "--scope=namespace")...)
	require.NoError(t, err)
	assert.Regexp(t, `Subject: +server:[0-9a-f-]{36}:namespace:default\n`, stderr)
}

// A scheduled run names the DAG as its directory lists the file, however the
// admin writes it.
func TestIdentitySetupIgnoredCase(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	path := h.file(t, "etl/daily.yaml")
	if !fileutil.IsCaseInsensitiveFS(path) {
		t.Skip("the file system tells etl/daily from ETL/Daily")
	}
	_, stderr, err := h.setUpIdentity(t, awsSetup("--dag=ETL/Daily")...)
	require.NoError(t, err)
	assert.Regexp(t, `Subject: .*:dag:etl/daily\n`, stderr)
	assert.Contains(t, stderr, "started as ETL/Daily has the sub of dag:ETL/Daily")

	shouted := filepath.Join(filepath.Dir(h.dags), strings.ToUpper(filepath.Base(h.dags)), "ETL", "Daily.yaml")
	_, stderr, err = h.setUpIdentity(t, awsSetup("--dag", shouted)...)
	require.NoError(t, err)
	assert.Regexp(t, `Subject: .*:dag:etl/daily\n`, stderr)
	assert.Contains(t, stderr, "has the sub of inline:Daily")

	_, stderr, err = h.setUpIdentity(t, awsSetup("--dag=etl/daily")...)
	require.NoError(t, err)
	assert.NotContains(t, stderr, "started as")

	// The sub of a run that follows a link out of the directory holds the name
	// of the DAG.
	if err := os.Symlink(h.file(t, "../releases/7.yaml"), filepath.Join(h.dags, "linked.yaml")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	_, _, err = h.setUpIdentity(t, awsSetup("--dag=Linked")...)
	require.ErrorContains(t, err, "it is dag:linked for 'dagu start', and inline:linked for a run that the server starts")
}

// A path that reaches the DAG directory by another name still names a DAG of
// that directory, as its scheduled runs do.
func TestIdentitySetupOtherPathToDirectory(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, true)
	h.file(t, "namespaces/weather/etl/daily.yaml")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(h.dags, alias); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	path := filepath.Join(alias, "namespaces", "weather", "etl", "daily.yaml")
	_, stderr, err := h.setUpIdentity(t, awsSetup("--dag", path, "--namespace=weather")...)
	require.NoError(t, err)
	assert.Regexp(t, `Subject: .*:namespace:weather:dag:etl/daily\n`, stderr)
	assert.Contains(t, stderr, "A run that is started as "+path+" has the sub of inline:daily")

	_, _, err = h.setUpIdentity(t, awsSetup("--dag", path, "--namespace=intraday")...)
	require.ErrorContains(t, err, "belongs to namespace weather")
}

// The setup is for one identity of the DAG: the only one that has the value of
// each flag. What the flags leave out comes from it.
func TestIdentitySetupChoosesIdentity(t *testing.T) {
	t.Parallel()
	role := func(settings string) string { return "aws: {role_arn: '" + testRoleARN + "'" + settings + "}" }
	pool := func(settings string) string {
		return "gcp: {pool_provider: '" + testPoolProvider + "'" + settings + "}"
	}
	client := func(settings string) string {
		return "azure: {tenant_id: " + testTenantID + ", client_id: " + strings.ToUpper(testClientID) + settings + "}"
	}
	login := func(settings string) string {
		return "vault: {address: 'https://vault.example.com', role: etl" + settings + "}"
	}
	google := func(args ...string) []string {
		return append([]string{"gcp", "--pool-provider", testPoolProvider}, args...)
	}
	azure := func() []string { return []string{"azure", "--tenant-id", testTenantID, "--client-id", testClientID} }
	vault := func(args ...string) []string {
		return append([]string{"vault", "--address=https://vault.example.com/", "--role=etl"}, args...)
	}
	const (
		inDAG       = `Subject: .*:dag:daily\n`
		inNamespace = `Subject: .*:namespace:default\n`
		others      = "WARNING: The DAG has other identities for this target, which this setup gives no access:"
		none        = "WARNING: No identity of the DAG matches this setup."
		several     = "the DAG has several identities for this target: choose one by its flags"
		roleEach    = "need the same scope and audience, or a role each"
	)
	twoRoles := []string{role(", audience: one"), role(", audience: two, scope: namespace")}
	twoAccounts := []string{pool(", service_account: a@x.iam.gserviceaccount.com"), pool(", service_account: b@x.iam.gserviceaccount.com, scope: namespace")}
	twoLogins := []string{login(", audience: internal, mount: jwt"), login(", audience: vault, mount: ci, vault_namespace: team, scope: namespace")}
	inTeam := []string{"auth/ci/role/etl", "VAULT_NAMESPACE=team", inNamespace, `Audience: +vault\n`}
	atRoot := []string{"auth/jwt/role/etl", "unset VAULT_NAMESPACE", inDAG, `Audience: +internal\n`}
	rootLogin, teamLogin := "\n  --mount=jwt --vault-namespace='' --audience=internal --scope=dag", "\n  --mount=ci --vault-namespace=team --audience=vault --scope=namespace"

	for name, tt := range map[string]struct {
		identities []string // Of the DAG.
		args       []string
		want       []string // Patterns in the output.
		warning    []string // Its parts, or none.
		err        []string // Its parts, for a refusal.
	}{
		"Only":           {[]string{role(", scope: namespace, audience: dagu")}, awsSetup(), []string{inNamespace, `Audience: +dagu\n`}, nil, nil},
		"SameTwice":      {[]string{role(", scope: namespace"), role(", scope: namespace, region: eu-west-1")}, awsSetup(), []string{inNamespace}, nil, nil},
		"NoneOfScope":    {[]string{role(", scope: namespace, audience: dagu")}, awsSetup("--scope=dag"), []string{inDAG, `Audience: +sts.amazonaws.com\n`}, []string{none, "\n  --audience=dagu --scope=namespace"}, nil},
		"OtherRole":      {[]string{"aws: {role_arn: '" + testRoleARN + "-other', scope: namespace}"}, awsSetup(), []string{inDAG}, []string{none}, nil},
		"TwoOfRole":      {twoRoles, awsSetup(), nil, nil, []string{several, "\n  --audience=one --scope=dag\n  --audience=two --scope=namespace\n", roleEach}},
		"OneOfRole":      {twoRoles, awsSetup("--scope=dag"), []string{inDAG, `Audience: +one\n`}, []string{others, "\n  --audience=two --scope=namespace", roleEach}, nil},
		"TwoOfClient":    {[]string{client(", audience: one"), client(", audience: two")}, azure(), nil, nil, []string{several, "\n  --audience=one\n  --audience=two\n", "--audience=two\nEach scope needs a setup of its own. A client ID takes one audience for each sub, so identities of one scope need the same audience, or a client ID each."}},
		"OtherCaseAzure": {[]string{client(", scope: dag")}, azure(), []string{inDAG}, nil, nil},

		// The account that the DAG acts as is the admin's to name.
		"AccountOfDAG": {twoAccounts[1:], google(), []string{inDAG}, []string{none, "\n  --service-account='b@x.iam.gserviceaccount.com' --scope=namespace"}, nil},
		"Account":      {twoAccounts[1:], google("--service-account=b@x.iam.gserviceaccount.com"), []string{inNamespace}, nil, nil},
		"OtherAccount": {twoAccounts, google("--service-account=a@x.iam.gserviceaccount.com"), []string{inDAG}, []string{others, "\n  --service-account='b@x.iam.gserviceaccount.com' --scope=namespace"}, nil},
		"NoAccount":    {[]string{pool(", scope: namespace"), twoAccounts[0]}, google(), []string{inNamespace}, []string{others, "\n  --service-account='a@x.iam.gserviceaccount.com' --scope=dag"}, nil},
		"TwoOfPool":    {[]string{pool(""), pool(", scope: namespace")}, google(), nil, nil, []string{several, "\n  --scope=dag\n  --scope=namespace\n"}},

		"Login":           {twoLogins[1:], vault(), inTeam, nil, nil},
		"LoginSpelled":    {twoLogins[1:], vault("--mount=ci", "--vault-namespace=team/"), inTeam, nil, nil},
		"TwoLogins":       {twoLogins, vault(), nil, nil, []string{several, rootLogin, teamLogin, roleEach}},
		"LoginByMount":    {twoLogins, vault("--mount=ci"), inTeam, []string{others, rootLogin}, nil},
		"LoginByAudience": {twoLogins, vault("--audience=vault"), inTeam, []string{others, rootLogin}, nil},
		"LoginByScope":    {twoLogins, vault("--scope=namespace"), inTeam, []string{others, rootLogin}, nil},
		"LoginAtRoot":     {twoLogins, vault("--vault-namespace="), atRoot, []string{others, teamLogin}, nil},
		"LoginByMixture":  {twoLogins, vault("--mount=ci", "--audience=internal"), []string{"auth/ci/role/etl", "unset VAULT_NAMESPACE", inDAG}, []string{none, rootLogin, teamLogin}, nil},
		"NoAudience":      {twoLogins, vault("--mount=x"), nil, nil, []string{"--audience is required", none, rootLogin, teamLogin}},
		"TwoAtMount":      {[]string{login(", audience: one"), login(", audience: two")}, vault("--mount=jwt"), nil, nil, []string{several, "\n  --audience=one\n  --audience=two\n", roleEach}},
		"NoLoginInTeam":   {twoLogins[:1], vault("--vault-namespace=ops", "--audience=internal"), []string{"auth/jwt/role/etl", "VAULT_NAMESPACE=ops", inDAG}, []string{none, "\n  --vault-namespace=''\n"}, nil},
		"NoLoginAtMount":  {twoLogins, vault("--mount=x", "--audience=internal"), []string{"auth/x/role/etl", "unset VAULT_NAMESPACE", inDAG}, []string{none, rootLogin, teamLogin}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, false)
			steps := "steps:\n"
			for _, identity := range tt.identities {
				steps += "  - {run: ls, identity: {" + identity + "}}\n"
			}
			h.write(t, "daily.yaml", steps)
			stdout, stderr, err := h.setUpIdentity(t, append(tt.args, "--dag=daily", "--format=cli")...)
			if tt.err != nil {
				for _, part := range tt.err {
					require.ErrorContains(t, err, part)
				}
				assert.Empty(t, stdout)
				return
			}
			require.NoError(t, err)
			for _, pattern := range tt.want {
				assert.Regexp(t, pattern, stdout+stderr)
			}
			for _, part := range tt.warning {
				assert.Contains(t, stderr, part)
			}
			// Another one is about the server ID, which is new.
			assert.Equal(t, min(len(tt.warning), 1)+1, strings.Count(stderr, "WARNING"), stderr)
		})
	}
}

// The DAG gives nothing that a wrong or a missing flag needs but the audience,
// so the error says nothing of the DAG.
func TestIdentitySetupInvalidFlag(t *testing.T) {
	t.Parallel()
	vault := []string{"vault", "--address=https://vault.example.com", "--role=etl", "--scope=bogus"}
	for name, tt := range map[string]struct {
		args []string
		err  string
	}{
		"Scope":           {awsSetup("--scope=bogus"), `--scope "bogus" must be`},
		"ScopeNoAudience": {vault, "--audience is required"},
		"NoRole":          {[]string{"aws", "--scope=namespace"}, "--role-arn is required"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, false)
			h.write(t, "daily.yaml", "steps: [{run: ls}]\n")
			_, _, err := h.setUpIdentity(t, append(tt.args, "--dag=daily")...)
			require.ErrorContains(t, err, tt.err)
			assert.NotContains(t, err.Error(), "WARNING")
		})
	}
}

// The help of each provider says which flags --dag makes needless.
func TestIdentitySetupHelp(t *testing.T) {
	t.Parallel()
	for _, provider := range ir.IdentityProviders() {
		if provider == ir.IdentityProviderOIDC {
			continue
		}
		cmd := identitySetupProviderCommand(provider)
		assert.Contains(t, cmd.Long, "With --dag, omitted settings come from the DAG's identity", provider)
		assert.Equal(t, provider == ir.IdentityProviderVault, strings.Contains(cmd.Long, "the mount, and the Vault namespace"), provider)
		assert.NotContains(t, cmd.Flags().Lookup("audience").Usage, "(required)", provider)
	}
}

// The setup is for the identity in the data directory of this host. Each
// document says which one that is, and a new one calls for a warning, since no
// server has used it.
func TestIdentitySetupNamesHost(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, false)
	h.file(t, "daily.yaml")
	data := filepath.Join(h.home, "it's $(touch x)")
	content, err := os.ReadFile(h.config)
	require.NoError(t, err)
	settings := "paths:\n  data_dir: " + strconv.Quote(data) + "\n" + strings.TrimPrefix(string(content), "paths:\n") +
		"experimental_workload_identity: true\n"
	google := []string{"gcp", "--pool-provider", testPoolProvider, "--dag=daily"}

	// The next command finds what a failed one created.
	require.NoError(t, os.WriteFile(h.config, []byte(settings), 0o600))
	_, stderr, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.ErrorIs(t, err, identity.ErrNoIssuer)
	assert.Contains(t, stderr, "WARNING: This command just created the server ID")
	require.NoError(t, os.RemoveAll(data))

	require.NoError(t, os.WriteFile(h.config, []byte(settings+"identity: {issuer: '"+testIssuer+"'}\n"), 0o600))
	stdout, stderr, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.NoError(t, err)
	assert.Contains(t, stderr, "WARNING: This command just created the server ID in "+data)
	assert.Contains(t, stderr, "as its user and with its DAGU_HOME")
	assert.Regexp(t, `Data directory: +`+regexp.QuoteMeta(data)+`\n`, stderr)
	id := regexp.MustCompile(`server:([0-9a-f-]{36})`).FindStringSubmatch(stderr)[1]
	assert.Regexp(t, `Server ID: +`+id+`\n`, stderr)
	// A shell reads the comments of a script that is pasted into zsh.
	directory := filepath.ToSlash(h.home) + "/it_s __touch x_"
	assert.Equal(t, 3, strings.Count(stdout, "# Dagu server ID: "+id+"\n# Data directory: "+directory+"\n#\n"), stdout)

	_, stderr, err = h.setUpIdentity(t, google...)
	require.NoError(t, err)
	assert.Contains(t, stderr, "WARNING: This command just created the server's first signing key")
	_, stderr, err = h.setUpIdentity(t, google...)
	require.NoError(t, err)
	assert.NotContains(t, stderr, "This command just created")
}

// Another spelling of a namespace's directory does not hide whose DAG it is.
func TestIdentitySetupOtherNamespaceIgnoredCase(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, true)
	if !fileutil.IsCaseInsensitiveFS(h.file(t, "namespaces/intraday/hourly.yaml")) {
		t.Skip("the file system tells intraday from INTRADAY")
	}
	stdout, _, err := h.setUpIdentity(t, awsSetup("--namespace=weather", "--dag", filepath.Join(h.dags, "Namespaces", "INTRADAY", "hourly.yaml"))...)
	require.ErrorContains(t, err, "belongs to namespace intraday")
	assert.Empty(t, stdout)
}

// The setup runs no step, so it needs nothing that only a step reads.
func TestIdentitySetupMissingSkill(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	h.write(t, "daily.yaml", "steps:\n  - {id: call, action: agent.run, with: {provider: claude, connection: work, model: any, prompt: hello, skills: [gone]}}\n")
	_, stderr, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.NoError(t, err)
	assert.Regexp(t, `Subject: .*:dag:daily\n`, stderr)
}

func TestIdentitySetupForms(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	h.file(t, "daily.yaml")
	forms := map[string]string{}
	for _, format := range []string{identityFormTerraform, identityFormCLI, identityFormCloudFormation} {
		stdout, _, err := h.setUpIdentity(t, awsSetup("--dag=daily", "--format", format)...)
		require.NoError(t, err)
		forms[format] = stdout
	}
	assert.Contains(t, forms[identityFormTerraform], `resource "aws_iam_role"`)
	assert.Contains(t, forms[identityFormCLI], "aws iam create-role")

	every, _, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.NoError(t, err)
	assert.Equal(t, "==> Terraform (--format terraform)\n\n"+forms[identityFormTerraform]+
		"\n==> CLI (--format cli)\n\n"+forms[identityFormCLI]+
		"\n==> CloudFormation (--format cloudformation)\n\n"+forms[identityFormCloudFormation], every)

	vault, _, err := h.setUpIdentity(t, "vault", "--address=https://vault.example.com", "--role=etl", "--audience=vault", "--dag=daily")
	require.NoError(t, err)
	assert.NotContains(t, vault, "CloudFormation")
}

// The CloudFormation form is one script: it saves the template that its stack
// is made from.
func TestIdentitySetupCloudFormationRuns(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the script needs a POSIX shell")
	}
	h := newIdentityHome(t, false)
	h.file(t, "daily.yaml")
	script, _, err := h.setUpIdentity(t, awsSetup("--dag=daily", "--format=cloudformation")...)
	require.NoError(t, err)
	assert.NotContains(t, script, "Save the template")
	published, err := os.ReadFile(filepath.Join("..", "connection", "identity", "setup", "dagu-identity-aws.yaml"))
	require.NoError(t, err)

	// An interactive zsh, where macOS users paste, runs a comment as a command.
	// So does a bash that is told to, for hosts without zsh. Without its line
	// editor, zsh reads the script and not the terminal of the test.
	for name, shell := range map[string][]string{
		"sh":              {"sh"},
		"InteractiveZsh":  {"zsh", "-f", "-i", "+o", "zle"},
		"InteractiveBash": {"bash", "--norc", "--noprofile", "+O", "interactive_comments", "-i"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(shell[0]); err != nil {
				t.Skip(err)
			}
			bin, work := t.TempDir(), t.TempDir()
			calls, template := filepath.Join(work, "calls"), filepath.Join(work, "dagu-identity-aws.yaml")
			aws := "#!/bin/sh\ncase $1 in sts) echo 111122223333 ;; *) echo \"$1 $2\" >> calls ;; esac\n"
			require.NoError(t, os.WriteFile(filepath.Join(bin, "aws"), []byte(aws), 0o700)) //nolint:gosec // It must be executable.
			run := func() ([]byte, error) {
				command := exec.Command(shell[0], shell[1:]...) //nolint:gosec // The shells above.
				command.Dir, command.Stdin = work, strings.NewReader(script)
				// An interactive shell writes its history to HOME.
				command.Env = append(os.Environ(), "HOME="+t.TempDir(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				return command.CombinedOutput()
			}
			output, err := run()
			require.NoError(t, err, string(output))
			called, err := os.ReadFile(calls)
			require.NoError(t, err)
			assert.Equal(t, "cloudformation create-stack\ncloudformation wait\n", string(called))
			saved, err := os.ReadFile(template)
			require.NoError(t, err)
			assert.Equal(t, string(published), string(saved))

			// A template that cannot be saved creates no stack, not even from an
			// older one.
			require.NoError(t, os.Remove(calls))
			require.NoError(t, os.Remove(template))
			require.NoError(t, os.Mkdir(template, 0o750))
			_, err = run()
			require.Error(t, err)
			assert.NoFileExists(t, calls)
		})
	}
}

// A setup that could not be written, as to a full disk, does not end as one
// that was.
func TestIdentitySetupWriteError(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	h.file(t, "daily.yaml")
	full, out := io.Pipe()
	require.NoError(t, full.CloseWithError(errors.New("no space left")))
	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(Identity())
	root.SetOut(out)
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"identity", "setup"}, awsSetup("--dag=daily", "--dagu-home="+h.home, "--config="+h.config)...))
	require.ErrorContains(t, root.ExecuteContext(t.Context()), "no space left")
}

// The setup of Google Cloud and Vault holds the server's public keys, and no
// private one. That of the others creates no key.
func TestIdentitySetupKeys(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	h.file(t, "daily.yaml")
	keys := filepath.Join(h.home, "data", "identity", "keys.json")
	_, _, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.NoError(t, err)
	assert.NoFileExists(t, keys)

	google, stderr, err := h.setUpIdentity(t, "gcp", "--pool-provider", testPoolProvider, "--dag=daily", "--pool-exists")
	require.NoError(t, err)
	assert.FileExists(t, keys)
	assert.NotContains(t, google, `resource "google_iam_workload_identity_pool" `)
	assert.Contains(t, stderr, "pass --provider-exists")
	vault, stderr, err := h.setUpIdentity(t, "vault", "--address=https://vault.example.com", "--role=etl", "--audience=vault", "--dag=daily")
	require.NoError(t, err)
	assert.Regexp(t, `Vault address: +https://vault\.example\.com\n`, stderr)

	ctx, err := NewContext(h.command(t, "start", ""), nil)
	require.NoError(t, err)
	set, err := ctx.serverStores.IdentityKeyStore().Keys(ctx)
	require.NoError(t, err)
	jwks := set.JWKS(time.Now())
	require.Len(t, jwks.Keys, 1)
	assert.Contains(t, google, jwks.Keys[0].Modulus)
	assert.Contains(t, vault, "BEGIN PUBLIC KEY")
	assert.NotContains(t, google+vault, "PRIVATE")
}

// takingCloud is a Dagu Cloud that serves the keys it is sent.
type takingCloud struct{ issuer string }

func (takingCloud) LicenseID() string { return "" }

func (c takingCloud) PublishIdentityKeys(_ context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	return cloudconn.IdentityIssuer{Issuer: c.issuer, JWKS: keys}, nil
}

// Until Dagu Cloud acknowledged the keys, a provider that reads them there
// refuses the server's tokens.
func TestIdentitySetupCloudKeys(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, false)
	h.configure(t, "experimental_workload_identity: true\n")
	h.file(t, "daily.yaml")
	ctx, err := NewContext(h.command(t, "start", ""), nil)
	require.NoError(t, err)
	server, err := ctx.serverStores.IdentityServer()
	require.NoError(t, err)
	issuer, err := server.IssuerURL(identity.IssuerCloud)
	require.NoError(t, err)
	keys := ctx.serverStores.IdentityKeyStore()
	_, err = keys.PinIssuer(ctx, issuer)
	require.NoError(t, err)

	const missing = "Dagu Cloud has not acknowledged the server's keys yet"
	_, stderr, err := h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.NoError(t, err)
	assert.Contains(t, stderr, issuer+" (published by Dagu Cloud, pinned)")
	assert.Contains(t, stderr, missing+". AWS refuses the server's tokens until it has.")
	assert.NotContains(t, stderr, "not pinned")
	_, stderr, err = h.setUpIdentity(t, "gcp", "--pool-provider", testPoolProvider, "--dag=daily")
	require.NoError(t, err)
	assert.Contains(t, stderr, missing+". Google Cloud does not read them there")

	server.Licensed = func(context.Context) (bool, error) { return true, nil }
	require.NoError(t, cloudidentity.New(cloudidentity.Config{
		Server: server, Keys: keys, Cloud: takingCloud{issuer},
		State: filemonitor.NewStateStore(filepath.Join(ctx.Config.Paths.DataDir, "cloud", "identity-keys-state.json")),
	}).Upload(ctx))
	_, stderr, err = h.setUpIdentity(t, awsSetup("--dag=daily")...)
	require.NoError(t, err)
	assert.NotContains(t, stderr, missing)
}
