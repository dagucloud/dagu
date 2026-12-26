// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
)

const setupVault = "https://vault.example.com:8200"

const (
	plainDAG = "steps:\n  - run: \"true\"\n"
	awsDAG   = "identity: {aws: " + identityRoleARN + "}\n" + plainDAG
	vaultDAG = "identity: {vault: {address: \"" + setupVault + "\", role: etl, audience: vault}}\n" + plainDAG
)

// setupClient sends requests about identities with one login.
type setupClient struct {
	server test.Server
	token  string
	// query follows each path, such as "?namespace=weather".
	query string
}

// of names the only identity of dag.
func of(dag string) api.IdentityRequest { return api.IdentityRequest{Dag: &dag} }

// named names the identity connection name.
func named(name string) api.IdentityRequest { return api.IdentityRequest{Identity: &name} }

func (c setupClient) do(t *testing.T, body api.IdentityRequest, status int) *test.Response {
	t.Helper()
	return c.server.Client().Post("/api/v1/identity/setup"+c.query, body).WithBearerToken(c.token).ExpectStatus(status).Send(t)
}

func (c setupClient) setup(t *testing.T, body api.IdentityRequest) api.IdentitySetup {
	t.Helper()
	var setup api.IdentitySetup
	c.do(t, body, http.StatusOK).Unmarshal(t, &setup)
	return setup
}

func (c setupClient) addWorkspaces(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		c.server.Client().Post("/api/v1/workspaces", map[string]string{"name": name}).
			WithBearerToken(c.token).ExpectStatus(http.StatusCreated).Send(t)
	}
}

func (c setupClient) connect(t *testing.T, body api.CreateConnectionRequest) api.Connection {
	t.Helper()
	body.Services = []api.ConnectionServiceRequest{}
	var created api.Connection
	c.server.Client().Post("/api/v1/connections"+c.query, body).WithBearerToken(c.token).
		ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &created)
	return created
}

func (c setupClient) status(t *testing.T) api.IdentityStatus {
	t.Helper()
	var status api.IdentityStatus
	c.server.Client().Get("/api/v1/identity").WithBearerToken(c.token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &status)
	return status
}

func writeDAG(t *testing.T, dir, file, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(file)), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600))
}

// The page of a DAG lists the identities that the DAG names, and each one's
// setup trusts the sub of that DAG's file.
func TestIdentitySetupOfDAG(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, withIdentity(t))
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	writeDAG(t, server.Config.Paths.DAGsDir, "nightly.yaml", `
name: backup
labels: [workspace=ops]
identity:
  aws: arn:aws:iam::111122223333:role/dagu-backup
steps:
  - id: dump
    run: "true"
  - id: load
    identity:
      vault: {address: "`+setupVault+`", role: etl, audience: vault}
    run: "true"
  - id: notify
    identity: warehouse
    run: "true"
handler_on:
  failure:
    run: "true"
`)
	admin.addWorkspaces(t, "ops")
	ops := admin
	ops.query = "?workspace=ops"
	ops.connect(t, api.CreateConnectionRequest{
		Name: "warehouse", Provider: new(api.CreateConnectionRequestProviderAzure),
		Identity: &api.ConnectionIdentity{TenantId: new("contoso.example"), ClientId: new(identityClientID)},
	})

	var details api.GetDAGDetails200JSONResponse
	server.Client().Get("/api/v1/dags/nightly").WithBearerToken(admin.token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.NotNil(t, details.Dag.Identities)
	assert.Nil(t, details.Dag.IdentityErrorCode)
	identities := *details.Dag.Identities
	require.Len(t, identities, 3)
	assert.Equal(t, new(api.ConnectionProviderNameAws), identities[0].Provider)
	assert.True(t, identities[0].OfDag)
	assert.Equal(t, []string{"dump", "onFailure"}, identities[0].Steps)
	assert.Equal(t, new(setupVault), identities[1].Identity.Address)
	assert.Equal(t, []string{"load"}, identities[1].Steps)
	assert.Equal(t, api.DAGIdentity{Name: "warehouse", Connection: new("warehouse"), Steps: []string{"notify"}, Secrets: []string{}}, identities[2])

	serverID := admin.status(t).ServerId
	namespace := "server:" + serverID + ":namespace:ops"
	setupOf := func(name string) api.IdentitySetup {
		return admin.setup(t, api.IdentityRequest{Dag: new("nightly"), Identity: &name})
	}
	aws := setupOf(identities[0].Name)
	require.Nil(t, aws.Error, valueOf(aws.Error))
	assert.Equal(t, new(namespace+":dag:nightly"), aws.Subject)
	assert.Equal(t, new(cloudIssuer(serverID)), aws.Issuer)
	assert.Equal(t, new("sts.amazonaws.com"), aws.Identity.Audience)
	assert.Equal(t, setup.TrustBoundary, aws.TrustBoundary)
	for _, document := range []string{*aws.Terraform, *aws.Cli} {
		assert.Contains(t, document, *aws.Subject)
	}
	assert.Contains(t, *setupOf(identities[1].Name).Cli, "BEGIN PUBLIC KEY")

	// The scope of Azure is the namespace, whatever the DAG.
	azure := setupOf("warehouse")
	assert.Equal(t, &namespace, azure.Subject)
	assert.Contains(t, *azure.Cli, "az ad app federated-credential")
}

// A DAG with one identity needs no name for it. With several, or none, the
// answer says what to name or to write.
func TestIdentitySetupPicksIdentity(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, withIdentity(t))
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	const (
		otherRole     = "arn:aws:iam::111122223333:role/other"
		connectedRole = "arn:aws:iam::111122223333:role/connected"
		pool          = "projects/1/locations/global/workloadIdentityPools/dagu/providers/osaka"
		loader        = "loader@example.iam.gserviceaccount.com"
		reader        = "reader@example.iam.gserviceaccount.com"
	)
	step := func(role string) string { return "  - run: \"true\"\n    identity: {aws: " + role + "}\n" }
	for file, content := range map[string]string{
		"none.yaml":  plainDAG,
		"one.yaml":   awsDAG,
		"steps.yaml": "steps:\n" + step(identityRoleARN) + step(otherRole),
		"google.yaml": "steps:\n  - run: \"true\"\n    identity: {gcp: {pool_provider: " + pool + ", service_account: " + loader + "}}\n" +
			"  - run: \"true\"\n    identity: {gcp: {pool_provider: " + pool + ", service_account: " + reader + "}}\n",
		"local.yaml":   "steps:\n  - action: dag.run\n    with: {dag: child}\n---\nname: child\nsteps:\n" + step(otherRole),
		"invalid.yaml": "identity: {aws: not-an-arn}\n" + plainDAG,
		"alone.yaml":   "identity: {oidc: {audience: aws}}\n" + plainDAG,
		"clash.yaml":   "identity: aws\nsteps:\n  - run: \"true\"\n    identity: {oidc: {audience: aws}}\n",
		// Unquoted, the settings of both would read the same.
		"joined.yaml": "steps:\n  - run: \"true\"\n    identity: {vault: {address: " + setupVault + ", role: etl, audience: vault, vault_namespace: \"ops,ca_cert=/x\"}}\n" +
			"  - run: \"true\"\n    identity: {vault: {address: " + setupVault + ", role: etl, audience: vault, vault_namespace: ops, ca_cert: /x}}\n",
		"twice.yaml": "identity:\n  - aws: " + otherRole + "\n  - vault: {address: " + setupVault + ", role: etl, audience: vault}\nsteps:\n" +
			"  - run: \"true\"\n    identity:\n      - aws: {role_arn: " + otherRole + ", region: eu-west-1}\n" +
			"      - vault: {address: " + setupVault + ", role: etl, audience: vault, vault_namespace: ops}\n",
	} {
		writeDAG(t, server.Config.Paths.DAGsDir, file, content)
	}

	assert.Equal(t, new(identityRoleARN), admin.setup(t, of("one")).Identity.RoleArn)
	assert.Contains(t, admin.do(t, api.IdentityRequest{Dag: new("one"), Identity: new("aws")}, http.StatusNotFound).Body, "Leave the name out")
	// A provider is no name: a connection of the DAG's target may have it.
	admin.connect(t, api.CreateConnectionRequest{
		Name: "aws", Provider: new(api.CreateConnectionRequestProviderAws), Identity: &api.ConnectionIdentity{RoleArn: new(connectedRole)},
	})
	assert.Equal(t, new(connectedRole), admin.setup(t, api.IdentityRequest{Dag: new("one"), Identity: new("aws")}).Identity.RoleArn)
	// So may the audience of an oidc identity, whether or not the DAG has the
	// connection too.
	for _, dag := range []string{"alone", "clash"} {
		assert.Equal(t, new(connectedRole), admin.setup(t, api.IdentityRequest{Dag: &dag, Identity: new("aws")}).Identity.RoleArn, dag)
	}
	// Every identity that an error lists, and that the DAG's page has, can be
	// chosen.
	for file, want := range map[string]int{"clash": 2, "joined": 2, "twice": 4} {
		var refusal api.Error
		admin.do(t, of(file), http.StatusBadRequest).Unmarshal(t, &refusal)
		_, list, _ := strings.Cut(refusal.Message, "in the CLI: ")
		var details api.GetDAGDetails200JSONResponse
		server.Client().Get("/api/v1/dags/"+file).WithBearerToken(admin.token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
		var names []string
		for _, held := range *details.Dag.Identities {
			names = append(names, held.Name)
		}
		for _, names := range [][]string{names, strings.Split(list, " or ")} {
			targets := map[string]bool{}
			for _, name := range names {
				target, err := json.Marshal(admin.setup(t, api.IdentityRequest{Dag: &file, Identity: &name}).Identity)
				require.NoError(t, err)
				targets[string(target)] = true
			}
			assert.Len(t, targets, want, "%v", names)
		}
	}
	assert.Contains(t, admin.do(t, api.IdentityRequest{Dag: new("twice"), Identity: new(otherRole)}, http.StatusBadRequest).Body, "region=eu-west-1")
	// The tokens of a DAG in the file have the sub of the file.
	local := admin.setup(t, of("local"))
	assert.Equal(t, new(otherRole), local.Identity.RoleArn)
	assert.True(t, strings.HasSuffix(*local.Subject, ":dag:local"), *local.Subject)

	inSteps := func(name string) api.IdentityRequest { return api.IdentityRequest{Dag: new("steps"), Identity: &name} }
	assert.Equal(t, new(otherRole), admin.setup(t, inSteps(otherRole)).Identity.RoleArn)
	assert.Contains(t, admin.do(t, of("steps"), http.StatusBadRequest).Body, "--identity in the CLI: "+identityRoleARN+" or "+otherRole)
	// Service accounts share the pool provider of their server.
	assert.Equal(t, new(reader), admin.setup(t, api.IdentityRequest{Dag: new("google"), Identity: new(reader)}).Identity.ServiceAccount)
	assert.Contains(t, admin.do(t, inSteps("warehouse"), http.StatusNotFound).Body, "dagu connection add")
	assert.Contains(t, admin.do(t, of("none"), http.StatusBadRequest).Body, "Add one to its YAML")
	assert.Contains(t, admin.do(t, of("invalid"), http.StatusBadRequest).Body, "role_arn")
}

func TestIdentitySetupOfConnection(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, withIdentity(t))
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	writeDAG(t, server.Config.Paths.DAGsDir, "of-ops.yaml", "name: ops-report\nlabels: [workspace=ops]\n"+awsDAG)
	writeDAG(t, server.Config.Paths.DAGsDir, "plain.yaml", plainDAG)

	serverID := admin.status(t).ServerId
	created := admin.connect(t, api.CreateConnectionRequest{
		Name: "warehouse", Provider: new(api.CreateConnectionRequestProviderGcp),
		Identity: &api.ConnectionIdentity{PoolProvider: new(identityPoolProvider), Scope: new(api.ConnectionIdentityScopeNamespace)},
	})
	namespace := "server:" + serverID + ":namespace:default"
	assert.Equal(t, new(cloudIssuer(serverID)), created.Issuer)
	assert.Equal(t, &namespace, created.SubjectPrefix)

	// The first setup for Google creates the server's key, which a viewer may
	// not do. TestIdentitySetupCreatesKey covers who may.
	admin.setup(t, named("warehouse"))
	viewer := admin
	viewer.token = createAPIKeyForRole(t, server, admin.token, "viewer", api.UserRoleViewer)
	setup := viewer.setup(t, named("warehouse"))
	assert.Nil(t, setup.Error)
	assert.Equal(t, &namespace, setup.Subject)
	assert.Empty(t, setup.Notes)
	assert.Contains(t, *setup.Cli, "workload-identity-pools create ")

	// The relying party of an oidc identity states its trust in its own way.
	oidc := api.CreateConnectionRequest{
		Name: "api", Provider: new(api.CreateConnectionRequestProviderOidc),
		Identity: &api.ConnectionIdentity{Audience: new("https://api.example"), Scope: new(api.ConnectionIdentityScopeServer)},
	}
	admin.connect(t, oidc)
	setup = viewer.setup(t, named("api"))
	assert.Equal(t, new("server:"+serverID), setup.Subject)
	assert.Nil(t, setup.Terraform)
	assert.Nil(t, setup.Error)

	// A connection of the scope dag is set up for one DAG, which need not name
	// it yet.
	admin.connect(t, api.CreateConnectionRequest{
		Name: "backup", Provider: new(api.CreateConnectionRequestProviderAws), Identity: &api.ConnectionIdentity{RoleArn: new(identityRoleARN)},
	})
	assert.Contains(t, viewer.do(t, named("backup"), http.StatusBadRequest).Body, "Name the DAG too")
	assert.Equal(t, new(namespace+":dag:plain"), viewer.setup(t, api.IdentityRequest{Identity: new("backup"), Dag: new("plain")}).Subject)

	// The access to a DAG is checked by its name, which a path would get around.
	viewer.do(t, of("./of-ops"), http.StatusBadRequest)
	viewer.do(t, api.IdentityRequest{}, http.StatusBadRequest)
	assert.Contains(t, viewer.do(t, named("missing"), http.StatusNotFound).Body, "no connection missing")
	assert.Contains(t, viewer.do(t, of("missing"), http.StatusNotFound).Body, "There is no DAG missing")
	// 'dagu ls' lists a DAG by the name in its definition.
	assert.Contains(t, viewer.do(t, of("ops-report"), http.StatusNotFound).Body, "is in the file of-ops")
	// A DAG uses the connections of its own workspace only.
	ofOps := api.IdentityRequest{Identity: new("warehouse"), Dag: new("of-ops")}
	viewer.do(t, ofOps, http.StatusNotFound)
	viewer.query = "?workspace=global"
	assert.Contains(t, viewer.do(t, ofOps, http.StatusBadRequest).Body, "is not of the workspace global")

	admin.addWorkspaces(t, "ops", "lab")
	request := newCreateAPIKeyRequest("outsider", api.UserRoleViewer)
	request.WorkspaceAccess = &api.WorkspaceAccess{Grants: []api.WorkspaceGrant{{Workspace: "lab", Role: api.UserRoleViewer}}}
	outsider := setupClient{server: server, token: createAPIKey(t, server, admin.token, request).Key}
	outsider.do(t, named("api"), http.StatusNotFound)
	outsider.do(t, of("of-ops"), http.StatusNotFound)
	assert.Contains(t, outsider.do(t, of("ops-report"), http.StatusNotFound).Body, "There is no DAG ops-report")
	admin.query, outsider.query = "?workspace=lab", "?workspace=lab"
	oidc.Identity.Scope = new(api.ConnectionIdentityScopeNamespace)
	admin.connect(t, oidc)
	assert.Equal(t, new("server:"+serverID+":namespace:lab"), outsider.setup(t, named("api")).Subject)
	server.Client().Post("/api/v1/identity/setup", named("api")).ExpectStatus(http.StatusUnauthorized).Send(t)
}

// Google holds the server's keys itself, so its setup needs one. Only a caller
// who may create connections in the workspace that the request names creates it.
// Anyone else reads the claims and who can.
func TestIdentitySetupCreatesKey(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, withIdentity(t))
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	admin.addWorkspaces(t, "ops", "lab")
	writeDAG(t, server.Config.Paths.DAGsDir, "of-ops.yaml", "labels: [workspace=ops]\n"+vaultDAG)
	// The key has no role at all for the connections of no workspace.
	writeDAG(t, server.Config.Paths.DAGsDir, "of-none.yaml", vaultDAG)
	google := api.CreateConnectionRequest{
		Name: "google", Provider: new(api.CreateConnectionRequestProviderGcp),
		Identity: &api.ConnectionIdentity{PoolProvider: new(identityPoolProvider), Scope: new(api.ConnectionIdentityScopeNamespace)},
	}
	for _, workspace := range []string{"ops", "lab"} {
		owner := admin
		owner.query = "?workspace=" + workspace
		owner.connect(t, google)
	}
	request := newCreateAPIKeyRequest("lab-manager", api.UserRoleViewer)
	request.WorkspaceAccess = &api.WorkspaceAccess{Grants: []api.WorkspaceGrant{
		{Workspace: "ops", Role: api.UserRoleDeveloper}, {Workspace: "lab", Role: api.UserRoleManager},
	}}
	labManager := setupClient{server: server, token: createAPIKey(t, server, admin.token, request).Key}
	inOps, inLab := labManager, labManager
	inOps.query, inLab.query = "?workspace=ops", "?workspace=lab"

	serverID := admin.status(t).ServerId
	for _, tc := range []struct {
		namespace string
		setup     api.IdentitySetup
	}{
		{"ops", inOps.setup(t, named("google"))},
		{"ops", labManager.setup(t, of("of-ops"))},
		{"default", labManager.setup(t, of("of-none"))},
	} {
		setup := tc.setup
		require.NotNil(t, setup.Error)
		assert.Equal(t, new(api.IdentitySetupErrorCodeNoKey), setup.ErrorCode)
		assert.Contains(t, *setup.Error, "no signing key yet")
		assert.Contains(t, *setup.Error, "may create connections here")
		assert.Equal(t, new(cloudIssuer(serverID)), setup.Issuer)
		assert.Contains(t, *setup.Subject, ":namespace:"+tc.namespace)
		assert.Nil(t, setup.Terraform)
		assert.Nil(t, setup.Cli)
	}
	assert.Empty(t, admin.status(t).Keys)

	created := inLab.setup(t, named("google"))
	assert.Nil(t, created.Error)
	assert.Nil(t, created.ErrorCode)
	status := admin.status(t)
	require.Len(t, status.Keys, 1)
	assert.Contains(t, *created.Terraform, status.Keys[0].Kid)
	assert.Contains(t, *inOps.setup(t, named("google")).Terraform, status.Keys[0].Kid)
}

// AWS reads the keys at the issuer, so the first setup for it sends them there
// before it answers. A caller who may not create the first key gets the
// documents too, which hold none.
func TestIdentitySetupSendsKeys(t *testing.T) {
	t.Parallel()
	cloud := &fakeCloudIssuer{issuer: identityIssuer, served: make(chan identity.JWKS, 1)}
	keys, server := &identitytest.KeyStore{}, connectedServer()
	f := newIdentityFixture(t,
		apiv1.WithWorkloadIdentity(identity.NewPublisher(identity.NewMinter(keys, server))),
		apiv1.WithCloudIdentity(cloudidentity.New(cloudidentity.Config{
			Server: server, Keys: keys, Cloud: cloud, State: monitor.NewStateStore(filepath.Join(t.TempDir(), "state.json")),
		})))
	_, err := f.createIn(opsManager(), &api.CreateConnectionRequest{
		Name: "target", Provider: new(api.CreateConnectionRequestProviderAws),
		Identity: &api.ConnectionIdentity{RoleArn: new(identityRoleARN), Scope: new(api.ConnectionIdentityScopeNamespace)},
	})
	require.NoError(t, err)
	setup := func(ctx context.Context) api.GetIdentitySetup200JSONResponse {
		resp, err := f.api.GetIdentitySetup(ctx, api.GetIdentitySetupRequestObject{
			Params: api.GetIdentitySetupParams{Workspace: new("ops")},
			Body:   new(named("target")),
		})
		require.NoError(t, err)
		return resp.(api.GetIdentitySetup200JSONResponse)
	}

	assert.Contains(t, *setup(viewerIn("ops")).Terraform, identityIssuer)
	_, err = keys.Keys(t.Context())
	require.ErrorIs(t, err, identity.ErrNoKeySet)
	assert.Empty(t, cloud.served)

	assert.Contains(t, *setup(opsManager()).Terraform, identityIssuer)
	require.Len(t, cloud.served, 1)
	assert.Len(t, (<-cloud.served).Keys, 1)
}

// The sub of a DAG whose file is outside the DAG directory holds only the
// DAG's name. An inline spec can take that name, so the setup says so.
func TestIdentitySetupOfOutsideDAG(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	writeDAG(t, outside, "report.yaml", awsDAG)
	server := setupBuiltinAuthServerWith(t, append(namespacesOn(t, withIdentity(t)),
		test.WithBeforeServe(func(helper test.Helper) {
			_, err := namespaceregistry.New(helper.Config.Paths.DataDir).RegisterMigrated(t.Context(), namespace.CreateInput{
				Name: "legacy", MigratedFrom: "legacy", InPlaceFiles: []string{filepath.Join(outside, "report.yaml")},
			})
			require.NoError(t, err)
		}))...)
	admin := setupClient{server: server, token: getAdminToken(t, server), query: "?namespace=legacy"}

	setup := admin.setup(t, of("report"))
	assert.Contains(t, *setup.Subject, ":inline:report")
	require.Len(t, setup.Notes, 1)
	assert.Equal(t, api.IdentitySetupNoteCodeInlineSubject, setup.Notes[0].Code)
	assert.Contains(t, setup.Notes[0].Message, "gets the same sub")

	writeDAG(t, outside, "report.yaml", "identity: {aws: {role_arn: "+identityRoleARN+", scope: namespace}}\n"+plainDAG)
	assert.Empty(t, admin.setup(t, of("report")).Notes, "the sub of the namespace names no DAG")
}

// A link in the DAG directory names its DAG as a file there does, wherever it
// leads.
func TestIdentitySetupOfLinkedDAG(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		withIdentity(t)(cfg)
		cfg.DAGDiscovery.Symlinks = true
	})
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	outside := t.TempDir()
	writeDAG(t, outside, "report.yaml", awsDAG)
	if err := os.Symlink(filepath.Join(outside, "report.yaml"), filepath.Join(server.Config.Paths.DAGsDir, "linked.yaml")); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	setup := admin.setup(t, of("linked"))
	assert.Contains(t, *setup.Subject, ":dag:linked")
	assert.Empty(t, setup.Notes)
}

// A file system that ignores case finds a DAG by any spelling, and only that of
// its file, or of the link to it, is in the sub of its scheduled runs.
func TestIdentitySetupNamesListedFile(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		withIdentity(t)(cfg)
		cfg.DAGDiscovery.Symlinks = true
	})
	dagsDir, outside := server.Config.Paths.DAGsDir, t.TempDir()
	writeDAG(t, dagsDir, "nightly.yaml", awsDAG)
	writeDAG(t, dagsDir, "nightly.yml", awsDAG)
	writeDAG(t, outside, "report.yaml", awsDAG)
	if !fileutil.IsCaseInsensitiveFS(filepath.Join(dagsDir, "nightly.yaml")) {
		t.Skip("the file system tells names apart by case")
	}
	if err := os.Symlink(filepath.Join(outside, "report.yaml"), filepath.Join(dagsDir, "linked.yaml")); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	for dag, subject := range map[string]string{
		"nightly": ":dag:nightly", "Nightly": ":dag:nightly", "Nightly.yml": ":dag:nightly.yml",
		"linked": ":dag:linked", "Linked": ":dag:linked", "LINKED": ":dag:linked",
	} {
		setup := admin.setup(t, of(dag))
		assert.True(t, strings.HasSuffix(*setup.Subject, subject), "%s: %s", dag, *setup.Subject)
	}
}

// The key belongs to the server, so a DAG whose label names a workspace that
// has no record gets the same setup before the key exists as after.
func TestIdentitySetupWithoutWorkspaceRecord(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, withIdentity(t))
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	writeDAG(t, server.Config.Paths.DAGsDir, "of-data.yaml", "labels: [workspace=data]\n"+vaultDAG)
	setup := admin.setup(t, of("of-data"))
	assert.Nil(t, setup.Error)
	assert.Contains(t, *setup.Cli, "BEGIN PUBLIC KEY")
}

// Why a key store fails names files of the server. Only an admin reads it, as
// in the identity's status, and the log has it for everyone else.
func TestIdentitySetupHidesPaths(t *testing.T) {
	t.Parallel()
	const keysFile = "keys.json"
	for _, tc := range []struct {
		name  string
		role  api.UserRole
		spoil func(t *testing.T, dir string)
	}{
		{"UnreadableKeys", api.UserRoleViewer, func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, keysFile), []byte("spoiled"), 0o600))
		}},
		// A link to nothing reads as a missing file and lets none be created.
		{"UncreatableKeys", api.UserRoleManager, func(t *testing.T, dir string) {
			if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, keysFile)); err != nil {
				t.Skipf("symlink creation is unavailable: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := setupBuiltinAuthServerWith(t, test.WithConfigMutator(withIdentity(t)), test.WithCaptureLoggingOutput())
			admin := setupClient{server: server, token: getAdminToken(t, server)}
			dir := filepath.Join(server.Config.Paths.DataDir, "identity")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			tc.spoil(t, dir)
			writeDAG(t, server.Config.Paths.DAGsDir, "nightly.yaml", vaultDAG)

			other := admin
			other.token = createAPIKeyForRole(t, server, admin.token, "other", tc.role)
			setup := other.setup(t, of("nightly"))
			require.NotNil(t, setup.Error)
			assert.Nil(t, setup.ErrorCode)
			assert.NotContains(t, *setup.Error, keysFile)
			assert.Contains(t, *setup.Error, "the server's log")
			assert.NotNil(t, setup.Subject)
			assert.Regexp(t, "cannot sign identity tokens.*"+keysFile, server.LoggingOutput.String())

			assert.Contains(t, *admin.setup(t, of("nightly")).Error, keysFile)
		})
	}
}

// On a server that is not connected to Dagu Cloud, the claims still show, and
// every caller reads how to connect it. No key is stored.
func TestIdentitySetupNotConnected(t *testing.T) {
	t.Parallel()
	// A target in the DAG needs no connections, which are off here.
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		cfg.ConnectionsEnabled = false
		cfg.Identity.CloudURL = test.CloudURL
	})
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	writeDAG(t, server.Config.Paths.DAGsDir, "nightly.yaml", awsDAG)
	admin.do(t, named("warehouse"), http.StatusServiceUnavailable)
	viewer := admin
	viewer.token = createAPIKeyForRole(t, server, admin.token, "viewer", api.UserRoleViewer)
	setup := viewer.setup(t, of("nightly"))
	assert.Equal(t, new(identity.ErrNotConnected.Error()), setup.Error)
	assert.Equal(t, new(api.IdentitySetupErrorCodeNotConnected), setup.ErrorCode)
	assert.NotNil(t, setup.Subject)
	status := admin.status(t)
	assert.Equal(t, new(cloudIssuer(status.ServerId)), setup.Issuer)
	assert.Nil(t, setup.Cli)
	assert.Empty(t, status.Keys)
}

// Each answer from which the page of a DAG takes its identities says that the
// server is not connected. None of them creates the server's ID.
func TestDAGIdentityErrorCode(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	viewer := createAPIKeyForRole(t, server, admin.token, "viewer", api.UserRoleViewer)
	const nightly = awsDAG + "---\nname: child\n" + awsDAG
	writeDAG(t, server.Config.Paths.DAGsDir, "nightly.yaml", nightly)
	writeDAG(t, server.Config.Paths.DAGsDir, "plain.yaml", plainDAG)

	get := func(path string, body any) {
		server.Client().Get("/api/v1/dags/"+path).WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, body)
	}
	notConnected := new(api.IdentitySetupErrorCodeNotConnected)
	var details api.GetDAGDetails200JSONResponse
	get("nightly", &details)
	assert.Equal(t, notConnected, details.Dag.IdentityErrorCode)
	require.Len(t, details.LocalDags, 1)
	assert.Equal(t, notConnected, details.LocalDags[0].Dag.IdentityErrorCode)
	var spec api.GetDAGSpec200JSONResponse
	get("nightly/spec", &spec)
	assert.Equal(t, notConnected, spec.Dag.IdentityErrorCode)
	var draft api.ValidateDAGSpec200JSONResponse
	server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{Spec: nightly}).
		WithBearerToken(admin.token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &draft)
	assert.Equal(t, notConnected, draft.Dag.IdentityErrorCode)

	var plain api.GetDAGDetails200JSONResponse
	get("plain", &plain)
	assert.Nil(t, plain.Dag.IdentityErrorCode)
	licenseDir := file.LicenseDir(server.Config)
	assert.False(t, license.HasServerID(licenseDir))

	// An activation that cannot be read does not tell that there is none.
	require.NoError(t, os.MkdirAll(licenseDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(licenseDir, "activation.json"), []byte("{"), 0o600))
	var unknown api.GetDAGDetails200JSONResponse
	get("nightly", &unknown)
	assert.NotNil(t, unknown.Dag.Identities)
	assert.Nil(t, unknown.Dag.IdentityErrorCode)
}

// A server that cannot read its server ID signs nothing and changes no key. Only
// an admin reads why, since the cause names a file of the server.
func TestIdentityServerIDUnreadable(t *testing.T) {
	t.Parallel()
	var licenseDir string
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		// A file in place of the directory fails for root and on Windows too.
		licenseDir = file.LicenseDir(cfg)
		require.NoError(t, os.MkdirAll(filepath.Dir(licenseDir), 0o750))
		require.NoError(t, os.WriteFile(licenseDir, nil, 0o600))
	})
	writeDAG(t, server.Config.Paths.DAGsDir, "nightly.yaml", awsDAG)
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	developer := admin
	developer.token = createAPIKeyForRole(t, server, admin.token, "developer", api.UserRoleDeveloper)
	post := func(c setupClient, path string, body any) string {
		return server.Client().Post("/api/v1/identity/"+path, body).WithBearerToken(c.token).ExpectStatus(http.StatusConflict).Send(t).Body
	}

	status := admin.status(t)
	assert.Empty(t, status.ServerId)
	assert.Nil(t, status.Issuer)
	assert.Contains(t, valueOf(status.Error), licenseDir)
	post(admin, "rotate", map[string]string{"step": "add"})

	assert.Contains(t, valueOf(admin.setup(t, of("nightly")).Error), licenseDir)
	setup := developer.setup(t, of("nightly"))
	assert.Nil(t, setup.Subject)
	require.NotNil(t, setup.Error)
	assert.NotContains(t, *setup.Error, licenseDir)
	assert.NotContains(t, post(developer, "test", of("nightly")), licenseDir)
}

// While namespaces are on, the namespace that the request addresses is in the
// sub, and its connection is the one set up.
func TestIdentitySetupInNamespace(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) {
		withIdentity(t)(cfg)
		cfg.DAGDiscovery.Recursive = true
	}, "weather")
	weather := setupClient{server: server, token: getAdminToken(t, server), query: "?namespace=weather"}
	writeDAG(t, server.Config.Paths.NamespacesDir, "weather/etl/readings.yaml", "identity: loader\n"+plainDAG)
	created := weather.connect(t, api.CreateConnectionRequest{
		Name: "loader", Provider: new(api.CreateConnectionRequestProviderAws), Identity: &api.ConnectionIdentity{RoleArn: new(identityRoleARN)},
	})
	namespace := "server:" + weather.status(t).ServerId + ":namespace:weather"
	assert.Equal(t, &namespace, created.SubjectPrefix)
	setup := weather.setup(t, of("readings"))
	assert.Equal(t, new(namespace+":dag:etl/readings"), setup.Subject)

	// A namespace has no workspaces, also where the request names no connection.
	inWorkspace := weather
	inWorkspace.query += "&workspace=lab"
	assert.Contains(t, inWorkspace.do(t, of("readings"), http.StatusBadRequest).Body, "takes no workspace")

	other := weather
	other.query = "?namespace=default"
	other.do(t, named("loader"), http.StatusNotFound)
}

// A library DAG is shared by every namespace, and only an admin changes it. So
// only an admin has a token sent that is as good as one of its runs'.
func TestTestIdentityOfLibraryDAG(t *testing.T) {
	t.Parallel()
	server, admin := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		withIdentity(t)(cfg)
		cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
		writeDAG(t, cfg.Paths.AltDAGsDir, "shared.yaml", "identity: {oidc: {audience: vault}}\n"+plainDAG)
	})
	for role, status := range map[api.UserRole]int{api.UserRoleDeveloper: http.StatusForbidden, api.UserRoleManager: http.StatusForbidden, api.UserRoleAdmin: http.StatusOK} {
		token := admin
		if role != api.UserRoleAdmin {
			token = createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("infra-"+string(role), api.NamespaceGrant{Namespace: "infra", Role: role})).Key
		}
		resp := server.Client().Post("/api/v1/identity/test?namespace=infra&library=true", api.IdentityRequest{Dag: new("shared")}).
			WithBearerToken(token).Send(t)
		assert.Equal(t, status, resp.Response.StatusCode(), "%s: %s", role, resp.Body)
	}
}
