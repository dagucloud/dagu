// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/exchange"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

const (
	identityRoleARN      = "arn:aws:iam::111122223333:role/dagu-backup"
	identityPoolProvider = "projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka"
	identityClientID     = "11111111-2222-3333-4444-555555555555"
	identityServerID     = "01900000-0000-7000-8000-000000000042"
	identityIssuer       = "https://console.dagu.sh/oidc/servers/" + identityServerID
	identitySessionARN   = "arn:aws:sts::111122223333:assumed-role/dagu-backup/test"
)

// newIdentityFixture is newConnectionsFixture whose server has an identity,
// which opts can replace.
func newIdentityFixture(t *testing.T, opts ...apiv1.APIOption) *connectionsFixture {
	t.Helper()
	publisher := identity.NewPublisher(identity.NewMinter(&identitytest.KeyStore{}, connectedServer()))
	f := newConnectionsFixture(t, append([]apiv1.APIOption{apiv1.WithWorkloadIdentity(publisher)}, opts...)...)
	f.cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true, config.PermissionRunDAGs: true}
	return f
}

// fakeSTS is an AWS STS that assumes the role of any token, or refuses each
// and echoes it.
type fakeSTS struct {
	refuse bool
	token  string
	// finds reports whether AWS finds the key of a token at its issuer. Nil
	// always does.
	finds func() bool
}

func (f *fakeSTS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("Action") == "GetCallerIdentity" {
		_, _ = io.WriteString(w, "<R><GetCallerIdentityResult><Arn>"+identitySessionARN+"</Arn></GetCallerIdentityResult></R>")
		return
	}
	f.token = r.FormValue("WebIdentityToken")
	if f.refuse || f.finds != nil && !f.finds() {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<R><Error><Code>AccessDenied</Code><Message>Not authorized: "+f.token+"</Message></Error></R>")
		return
	}
	_, _ = io.WriteString(w, "<R><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>ASIAEXAMPLE</AccessKeyId>"+
		"<SecretAccessKey>secret-key</SecretAccessKey><SessionToken>session</SessionToken><Expiration>2036-01-01T00:00:00Z</Expiration>"+
		"</Credentials></AssumeRoleWithWebIdentityResult></R>")
}

// connectedServer is a server that is connected to Dagu Cloud, whose tokens name
// identityIssuer.
func connectedServer() identity.Server {
	return identity.Server{ID: identitytest.ServerID(identityServerID), Licensed: func(context.Context) (bool, error) { return true, nil }}
}

// newProbedFixture is newIdentityFixture for server, whose tests of an identity
// trade with sts.
func newProbedFixture(t *testing.T, sts *fakeSTS, server identity.Server) *connectionsFixture {
	t.Helper()
	aws := httptest.NewServer(sts)
	t.Cleanup(aws.Close)
	return newTestingFixture(t, &identitytest.KeyStore{}, server, aws.URL)
}

// newTestingFixture is newIdentityFixture for server, whose keys are in keys and
// whose tests of an identity trade with the AWS STS at url.
func newTestingFixture(t *testing.T, keys identity.KeyStore, server identity.Server, url string, opts ...apiv1.APIOption) *connectionsFixture {
	t.Helper()
	return newIdentityFixture(t, append(opts,
		apiv1.WithWorkloadIdentity(identity.NewPublisher(identity.NewMinter(keys, server))),
		apiv1.WithIdentityProber(&probe.Prober{
			Keys: keys, Server: server, Clouds: exchange.Client{Endpoints: exchange.Endpoints{AWSSTS: url}},
		}))...)
}

// createTarget creates the identity connection target of scope in the workspace
// ops.
func (f *connectionsFixture) createTarget(t *testing.T, scope apigen.ConnectionIdentityScope) {
	t.Helper()
	_, err := f.createIn(opsManager(), &apigen.CreateConnectionRequest{
		Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws),
		Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN), Scope: &scope},
	})
	require.NoError(t, err)
}

// test tests the identity connection target of the workspace ops.
func (f *connectionsFixture) test(ctx context.Context) (apigen.TestIdentity200JSONResponse, error) {
	resp, err := f.api.TestIdentity(ctx, apigen.TestIdentityRequestObject{
		Params: apigen.TestIdentityParams{Workspace: new("ops")}, Body: &apigen.IdentityRequest{Identity: new("target")},
	})
	if err := expectResponse[apigen.TestIdentity200JSONResponse](resp, err); err != nil {
		return apigen.TestIdentity200JSONResponse{}, err
	}
	return resp.(apigen.TestIdentity200JSONResponse), nil
}

// auditEntriesOf returns the details of each entry of action in store.
func auditEntriesOf(t *testing.T, store *recordingAuditStore, action string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for _, entry := range store.entries {
		if entry.Action == action {
			var details map[string]any
			require.NoError(t, json.Unmarshal([]byte(entry.Details), &details))
			entries = append(entries, details)
		}
	}
	return entries
}

// createIn creates the connection that body describes in the workspace ops.
func (f *connectionsFixture) createIn(ctx context.Context, body *apigen.CreateConnectionRequest) (apigen.Connection, error) {
	resp, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: body})
	if err := expectResponse[apigen.CreateConnection201JSONResponse](resp, err); err != nil {
		return apigen.Connection{}, err
	}
	return apigen.Connection(resp.(apigen.CreateConnection201JSONResponse)), nil
}

// identityFieldsOf returns the settings that the server lists for each
// identity provider.
func (f *connectionsFixture) identityFieldsOf(t *testing.T) map[apigen.ConnectionProviderName][]apigen.ConnectionIdentityField {
	t.Helper()
	resp, err := f.api.ListConnectionProviders(viewerIn("ops"), apigen.ListConnectionProvidersRequestObject{})
	require.NoError(t, err)
	fields := make(map[apigen.ConnectionProviderName][]apigen.ConnectionIdentityField)
	for _, provider := range resp.(apigen.ListConnectionProviders200JSONResponse).Providers {
		if provider.IdentityFields != nil {
			assert.True(t, valueOf(provider.Available), provider.Name)
			fields[provider.Name] = *provider.IdentityFields
		}
	}
	return fields
}

// Every provider's settings come back as they were given, from the create,
// the record, and the list, on a connection that is connected at once and
// has no app.
func TestCreateIdentityConnection(t *testing.T) {
	t.Parallel()
	for provider, identity := range map[apigen.CreateConnectionRequestProvider]apigen.ConnectionIdentity{
		apigen.CreateConnectionRequestProviderAws: {RoleArn: new(identityRoleARN), Region: new("us-east-1")},
		apigen.CreateConnectionRequestProviderGcp: {
			PoolProvider: new(identityPoolProvider), ServiceAccount: new("loader@example-plant.iam.gserviceaccount.com"), Project: new("example-plant"),
		},
		apigen.CreateConnectionRequestProviderAzure: {
			TenantId: new("contoso.example"), ClientId: new(identityClientID), AuthorityHost: new("https://login.microsoftonline.us"),
			Scope: new(apigen.ConnectionIdentityScopeDag),
		},
		apigen.CreateConnectionRequestProviderVault: {
			Address: new("https://vault.example:8200"), Role: new("etl"), Mount: new("teams/jwt"), VaultNamespace: new("admin"),
			CaCert: new("/etc/ssl/vault.pem"), Audience: new("vault"),
		},
		apigen.CreateConnectionRequestProviderOidc: {Audience: new("https://api.example"), Scope: new(apigen.ConnectionIdentityScopeServer)},
	} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			created, err := f.createIn(opsManager(), &apigen.CreateConnectionRequest{Name: "target", Provider: &provider, Identity: &identity})
			require.NoError(t, err)
			assert.Equal(t, apigen.ConnectionProviderName(provider), created.Provider)
			assert.Equal(t, apigen.ConnectionGrantWorkloadIdentity, created.Grant)
			assert.Equal(t, apigen.ConnectionStatusConnected, created.Status)
			assert.Empty(t, created.App)
			assert.Equal(t, &identity, created.Identity)

			got, err := f.api.GetConnection(viewerIn("ops"), apigen.GetConnectionRequestObject{Name: "target", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
			require.NoError(t, err)
			assert.Equal(t, created, apigen.Connection(got.(apigen.GetConnection200JSONResponse)))
			list, err := f.api.ListConnections(viewerIn("ops"), apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: new("ops")}})
			require.NoError(t, err)
			assert.Equal(t, []apigen.Connection{created}, list.(apigen.ListConnections200JSONResponse).Connections)

			assert.Equal(t, []string{"connection_create"}, auditActions(f.audit))
			assert.Contains(t, f.audit.entries[0].Details, `"identity":`+mustJSON(t, identity))
		})
	}
}

func TestIdentityConnectionRefusals(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	aws := new(apigen.CreateConnectionRequestProviderAws)
	role := &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN)}
	for _, tt := range []struct {
		name string
		body apigen.CreateConnectionRequest
		want string
	}{
		{"NoIdentity", apigen.CreateConnectionRequest{Provider: aws}, "needs identity"},
		// Only an empty string counts as absent.
		{
			"Spaces",
			apigen.CreateConnectionRequest{Provider: aws, Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN), Region: new(" ")}},
			"identity.region must not start or end with a space",
		},
		// An error names a setting as the request does.
		{"MissingSetting", apigen.CreateConnectionRequest{Provider: aws, Identity: &apigen.ConnectionIdentity{}}, "identity.roleArn is required"},
		{
			"MissingAudience",
			apigen.CreateConnectionRequest{Provider: new(apigen.CreateConnectionRequestProviderOidc), Identity: &apigen.ConnectionIdentity{}},
			"identity.audience is required",
		},
		{
			"VaultPlainHTTP",
			apigen.CreateConnectionRequest{Provider: new(apigen.CreateConnectionRequestProviderVault), Identity: &apigen.ConnectionIdentity{
				Address: new("http://vault.example:8200"), Role: new("etl"), Audience: new("vault"),
			}},
			"identity.address must be an absolute https URL",
		},
		{
			"SettingOfAnotherProvider",
			apigen.CreateConnectionRequest{Provider: aws, Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN), PoolProvider: new(identityPoolProvider)}},
			"identity.poolProvider is a setting of gcp, not of aws",
		},
		{"App", apigen.CreateConnectionRequest{Provider: aws, Identity: role, App: new("app-1")}, "takes no app"},
		{"Key", apigen.CreateConnectionRequest{Provider: aws, Identity: role, Key: new("AKIA")}, "model settings"},
		{"Grant", apigen.CreateConnectionRequest{Provider: aws, Identity: role, Grant: new(apigen.CreateConnectionRequestGrantStatic)}, "uses the workload_identity grant"},
		{"BoundHosts", apigen.CreateConnectionRequest{Provider: aws, Identity: role, BoundHosts: &[]string{"api.example"}}, "bound hosts"},
		{"TokenExport", apigen.CreateConnectionRequest{Provider: aws, Identity: role, AllowTokenExport: new(true)}, "no token to export"},
		{"NoProvider", apigen.CreateConnectionRequest{Identity: role}, "identity is taken only with provider aws"},
		{"ModelProvider", apigen.CreateConnectionRequest{Provider: new(apigen.CreateConnectionRequestProviderModel), Identity: role}, "identity is taken only with provider aws"},
	} {
		tt.body.Name = "target"
		_, err := f.createIn(f.admin(), &tt.body)
		requireStatus(t, http.StatusBadRequest, err)
		assert.ErrorContains(t, err, tt.want, tt.name)
	}

	app := f.createApp(t, f.admin())
	_, err := f.createIn(f.admin(), &apigen.CreateConnectionRequest{Name: "target", App: &app.Id, Grant: new(apigen.CreateConnectionRequestGrantWorkloadIdentity)})
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "only for an identity connection")
}

// A PATCH replaces the settings as a whole and changes nothing else.
func TestUpdateIdentityConnection(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	manager := opsManager()
	created, err := f.createIn(manager, &apigen.CreateConnectionRequest{
		Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws),
		Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN), Region: new("us-east-1")},
	})
	require.NoError(t, err)

	identity := apigen.ConnectionIdentity{RoleArn: new("arn:aws:iam::111122223333:role/dagu-restore"), Audience: new("sts.example")}
	updated, err := f.updateModel(manager, "target", &apigen.UpdateConnectionRequest{Identity: &identity})
	require.NoError(t, err)
	assert.Equal(t, &identity, updated.Identity)
	assert.Equal(t, apigen.ConnectionStatusConnected, updated.Status)
	assert.Equal(t, created.CreatedAt, updated.CreatedAt)
	assert.Equal(t, []string{"connection_create", "connection_update"}, auditActions(f.audit))

	for _, body := range []apigen.UpdateConnectionRequest{
		{Identity: &apigen.ConnectionIdentity{Region: new("us-east-1")}},
		{Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN), TenantId: new("contoso.example")}},
		{AllowTokenExport: new(true)},
		{BoundHosts: &[]string{"api.example"}},
		{Token: new("at-1")},
		{Key: new("AKIA")},
	} {
		_, err := f.updateModel(f.admin(), "target", &body)
		requireStatus(t, http.StatusBadRequest, err)
	}
	got, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "target"})
	require.NoError(t, err)
	assert.Equal(t, *identity.RoleArn, got.Identity.AWS.RoleARN)

	app := f.createApp(t, f.admin())
	f.createConnection(t, f.admin(), "ops", "mail", app.Id)
	_, err = f.updateModel(f.admin(), "mail", &apigen.UpdateConnectionRequest{Identity: &identity})
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "only for an identity connection")
}

// The target of an identity connection decides who gets the tokens of the DAGs
// that use it. On a server whose DAGs cannot be changed, neither can a target,
// also by a delete and a create under the same name.
func TestIdentityTargetNeedsDAGWrite(t *testing.T) {
	t.Parallel()
	for name, restrict := range map[string]func(*connectionsFixture){
		"NoWrites":        func(f *connectionsFixture) { f.cfg.Server.Permissions[config.PermissionWriteDAGs] = false },
		"ReadOnlyGitSync": func(f *connectionsFixture) { f.api.SetGitSyncMode(true, false) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			manager := opsManager()
			vault := func(address string) *apigen.ConnectionIdentity {
				return &apigen.ConnectionIdentity{Address: &address, Role: new("backup"), Audience: new("vault")}
			}
			create := func(name string) error {
				_, err := f.createIn(manager, &apigen.CreateConnectionRequest{
					Name: name, Provider: new(apigen.CreateConnectionRequestProviderVault), Identity: vault("https://vault.example.com"),
				})
				return err
			}
			require.NoError(t, create("target"))
			restrict(f)

			_, err := f.updateModel(manager, "target", &apigen.UpdateConnectionRequest{Identity: vault("https://other.example.com")})
			requireForbidden(t, err)
			requireForbidden(t, create("another"))
			got, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "target"})
			require.NoError(t, err)
			assert.Equal(t, "https://vault.example.com", got.Identity.Vault.Address)
		})
	}
}

// An identity connection has nothing to sign in to, so the routes of a sign-in
// and of a token fetch say so.
func TestIdentityConnectionSignIn(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	manager := opsManager()
	_, err := f.createIn(manager, &apigen.CreateConnectionRequest{
		Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws),
		Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN), Region: new("")},
	})
	require.NoError(t, err)

	_, start := f.api.StartConnectionAuthorization(manager, apigen.StartConnectionAuthorizationRequestObject{
		Name: "target", Params: apigen.StartConnectionAuthorizationParams{Workspace: new("ops")},
		Body: &apigen.StartConnectionAuthorizationRequest{},
	})
	_, fetch := f.api.FetchConnectionToken(manager, apigen.FetchConnectionTokenRequestObject{
		Name: "target", Params: apigen.FetchConnectionTokenParams{Workspace: new("ops")},
	})
	_, confirm := f.api.ConfirmConnectionAuthorization(manager, apigen.ConfirmConnectionAuthorizationRequestObject{
		Name: "target", Params: apigen.ConfirmConnectionAuthorizationParams{Workspace: new("ops")},
		Body: &apigen.ConfirmConnectionAuthorizationRequest{Session: "session"},
	})
	_, cancel := f.api.CancelConnectionAuthorization(manager, apigen.CancelConnectionAuthorizationRequestObject{
		Name: "target", Params: apigen.CancelConnectionAuthorizationParams{Workspace: new("ops"), Session: "session"},
	})
	for _, err := range []error{start, fetch, confirm, cancel} {
		requireStatus(t, http.StatusBadRequest, err)
		assert.ErrorContains(t, err, `Connection "target" is an identity connection, which has nothing to sign in to`)
	}
}

// The provider list names each setting as identity takes it, marks exactly
// those that a create needs, and gives the defaults in force.
func TestIdentityProviderFields(t *testing.T) {
	t.Parallel()
	fields := newIdentityFixture(t).identityFieldsOf(t)
	scope := func(name string) apigen.ConnectionIdentityField {
		return apigen.ConnectionIdentityField{Name: "scope", Default: &name}
	}
	assert.Equal(t, map[apigen.ConnectionProviderName][]apigen.ConnectionIdentityField{
		apigen.ConnectionProviderNameAws: {
			{Name: "roleArn", Required: true}, {Name: "region"},
			{Name: "audience", Default: new("sts.amazonaws.com")}, scope("dag"),
		},
		apigen.ConnectionProviderNameGcp: {
			{Name: "poolProvider", Required: true}, {Name: "serviceAccount"}, {Name: "project"},
			{Name: "audience", Default: new("https://iam.googleapis.com/<poolProvider>")}, scope("dag"),
		},
		apigen.ConnectionProviderNameAzure: {
			{Name: "tenantId", Required: true}, {Name: "clientId", Required: true}, {Name: "authorityHost"},
			{Name: "audience", Default: new("api://AzureADTokenExchange")}, scope("namespace"),
		},
		apigen.ConnectionProviderNameVault: {
			{Name: "address", Required: true}, {Name: "role", Required: true}, {Name: "mount", Default: new("jwt")},
			{Name: "vaultNamespace"}, {Name: "caCert"},
			{Name: "audience", Required: true}, scope("dag"),
		},
		apigen.ConnectionProviderNameOidc: {{Name: "audience", Required: true}, scope("dag")},
	}, fields)
}

// A developer tests an identity. The response holds what the provider took the
// token for, but neither the token nor a credential.
func TestTestIdentity(t *testing.T) {
	t.Parallel()
	sts := &fakeSTS{}
	f := newProbedFixture(t, sts, connectedServer())
	f.createTarget(t, apigen.ConnectionIdentityScopeNamespace)

	_, err := f.test(viewerIn("ops"))
	requireForbidden(t, err)
	assert.Empty(t, sts.token)

	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	accepted, err := f.test(developer)
	require.NoError(t, err)
	const subject = "server:" + identityServerID + ":namespace:ops"
	assert.True(t, accepted.Ok)
	assert.Nil(t, accepted.Error)
	assert.Equal(t, identityIssuer, accepted.Issuer)
	assert.Equal(t, subject, accepted.Subject)
	assert.Equal(t, "sts.amazonaws.com", accepted.Audience)
	assert.Equal(t, new(identitySessionARN), accepted.Principal)
	assert.Contains(t, accepted.Trust, subject)
	require.NotEmpty(t, sts.token)
	for _, secret := range []string{sts.token, "secret-key"} {
		assert.NotContains(t, mustJSON(t, accepted), secret)
	}

	sts.refuse = true
	refused, err := f.test(developer)
	require.NoError(t, err)
	assert.False(t, refused.Ok)
	assert.Contains(t, valueOf(refused.Error), "AccessDenied: Not authorized")
	assert.Nil(t, refused.Principal)
	assert.NotContains(t, mustJSON(t, refused), sts.token)

	// Both tests are in the audit log, which holds no token.
	entries := auditEntriesOf(t, f.audit, "identity_test")
	require.Len(t, entries, 2)
	for _, details := range entries {
		assert.Equal(t, "target", details["identity"])
		assert.Equal(t, "ops", details["namespace"])
		assert.NotContains(t, details, "dag")
		assert.Equal(t, "aws", details["provider"])
		assert.Equal(t, identityRoleARN, details["target"])
		assert.Equal(t, "sts.us-east-1.amazonaws.com", details["host"])
		assert.Equal(t, subject, details["subject"])
		assert.Equal(t, "sts.amazonaws.com", details["audience"])
		assert.NotContains(t, mustJSON(t, details), sts.token)
	}
	assert.Equal(t, true, entries[0]["ok"])
	assert.NotContains(t, entries[0], "reason")
	assert.Equal(t, false, entries[1]["ok"])
	assert.Contains(t, entries[1]["reason"], "AccessDenied: Not authorized")

	// The test of a connection names the one of its identity.
	resp, err := f.api.TestConnection(developer, apigen.TestConnectionRequestObject{Name: "target", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.TestConnection200JSONResponse](resp, err))
	assert.ErrorContains(t, err, "dagu identity test <dag> --identity target")
}

// A connection of the scope dag is tested for one DAG.
func TestTestIdentityNeedsDAG(t *testing.T) {
	t.Parallel()
	sts := &fakeSTS{}
	f := newProbedFixture(t, sts, connectedServer())
	f.createTarget(t, apigen.ConnectionIdentityScopeDag)
	_, err := f.test(opsManager())
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "Name the DAG too")
	assert.Empty(t, sts.token)
}

// A test sends the token of the DAG's own runs, so whoever may not run the DAG
// gets none sent. The provider refuses the token of any other DAG.
func TestTestIdentityOfDAG(t *testing.T) {
	t.Parallel()
	logins := make(chan string, 10)
	vault := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var login struct{ JWT string }
		if json.NewDecoder(r.Body).Decode(&login) != nil || login.JWT == "" {
			return // A revocation.
		}
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(login.JWT, claims)
		assert.NoError(t, err)
		subject, _ := claims.GetSubject()
		logins <- subject
		if !strings.HasSuffix(subject, ":namespace:ops:dag:nightly") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"errors":["sub claim does not match"]}`)
			return
		}
		_, _ = io.WriteString(w, `{"auth":{"client_token":"hvs.session-token","policies":["etl"]}}`)
	}))
	defer vault.Close()
	caCert := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: vault.Certificate().Raw}), 0o600))

	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		withIdentity(t)(cfg)
		cfg.Server.Audit.Enabled = true
	})
	admin := setupClient{server: server, token: getAdminToken(t, server)}
	spec := "labels: [workspace=ops]\nidentity: {vault: {address: '" + vault.URL + "', role: etl, audience: vault, ca_cert: '" + caCert + "'}}\n" + plainDAG
	writeDAG(t, server.Config.Paths.DAGsDir, "nightly.yaml", spec)
	writeDAG(t, server.Config.Paths.DAGsDir, "other.yaml", spec)
	admin.addWorkspaces(t, "ops", "lab")

	as := func(name string, ops, lab apigen.UserRole) func(dag string, status int) apigen.IdentityTest {
		request := newCreateAPIKeyRequest(name, apigen.UserRoleViewer)
		request.WorkspaceAccess = &apigen.WorkspaceAccess{Grants: []apigen.WorkspaceGrant{{Workspace: "ops", Role: ops}, {Workspace: "lab", Role: lab}}}
		token := createAPIKey(t, server, admin.token, request).Key
		return func(dag string, status int) apigen.IdentityTest {
			resp := server.Client().Post("/api/v1/identity/test", of(dag)).WithBearerToken(token).ExpectStatus(status).Send(t)
			var tested apigen.IdentityTest
			if status == http.StatusOK {
				resp.Unmarshal(t, &tested)
			}
			return tested
		}
	}
	as("operator", apigen.UserRoleOperator, apigen.UserRoleDeveloper)("nightly", http.StatusForbidden)
	assert.Empty(t, logins)

	developer := as("developer", apigen.UserRoleDeveloper, apigen.UserRoleViewer)
	accepted := developer("nightly", http.StatusOK)
	assert.True(t, accepted.Ok, valueOf(accepted.Error))
	assert.Equal(t, new("the role etl with the policies etl"), accepted.Principal)
	assert.Equal(t, *admin.setup(t, of("nightly")).Subject, accepted.Subject)
	assert.Equal(t, accepted.Subject, <-logins)

	refused := developer("other", http.StatusOK)
	assert.False(t, refused.Ok)
	assert.Contains(t, *refused.Error, "sub claim does not match")
	<-logins

	developer("missing", http.StatusNotFound)
	server.Client().Post("/api/v1/identity/test", of("nightly")).ExpectStatus(http.StatusUnauthorized).Send(t)
	assert.Empty(t, logins)

	// The name of an identity that the DAG holds is its provider alone, so the
	// audit log tells it by the DAG and the target.
	var log apigen.ListAuditLogs200JSONResponse
	server.Client().Get("/api/v1/audit?category=system").WithBearerToken(admin.token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &log)
	var tested []any
	for _, entry := range log.Entries {
		if entry.Action != "identity_test" {
			continue
		}
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(valueOf(entry.Details)), &details))
		assert.Equal(t, "vault", details["identity"])
		assert.Equal(t, "ops", details["namespace"])
		assert.Equal(t, vault.URL+"/jwt/etl", details["target"])
		tested = append(tested, details["dag"])
	}
	assert.ElementsMatch(t, []any{"dag:nightly", "dag:other"}, tested)
}

// lookedAt is a key store that closes looked once its keys were read.
type lookedAt struct {
	identity.KeyStore
	once   sync.Once
	looked chan struct{}
}

func (s *lookedAt) Keys(ctx context.Context) (identity.KeySet, error) {
	defer s.once.Do(func() { close(s.looked) })
	return s.KeyStore.Keys(ctx)
}

// newCloudTestFixture is newProbedFixture for a server without a key, where AWS
// finds the keys that cloud was sent. runUploader runs the server's uploader
// until the test ends, and returns once it found no key.
func newCloudTestFixture(t *testing.T) (f *connectionsFixture, cloud *fakeCloudIssuer, runUploader func()) {
	t.Helper()
	keys := &lookedAt{KeyStore: &identitytest.KeyStore{}, looked: make(chan struct{})}
	server := connectedServer()
	cloud = &fakeCloudIssuer{issuer: identityIssuer, served: make(chan identity.JWKS, 2)}
	sts := httptest.NewServer(&fakeSTS{finds: func() bool { return len(cloud.served) > 0 }})
	t.Cleanup(sts.Close)
	uploader := cloudidentity.New(cloudidentity.Config{
		Server: server, Keys: keys, Cloud: cloud, State: monitor.NewStateStore(filepath.Join(t.TempDir(), "state.json")),
	})
	f = newTestingFixture(t, keys, server, sts.URL, apiv1.WithCloudIdentity(uploader))
	f.createTarget(t, apigen.ConnectionIdentityScopeNamespace)
	return f, cloud, func() {
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			uploader.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-stopped
		})
		<-keys.looked
	}
}

// A test can mint the server's first token, whose key Dagu Cloud must have
// before the provider asks for it. A test after an outage sends it again.
func TestTestIdentitySendsKeys(t *testing.T) {
	t.Parallel()
	f, cloud, _ := newCloudTestFixture(t)
	for _, up := range []bool{false, true} {
		cloud.down.Store(!up)
		tested, err := f.test(opsManager())
		require.NoError(t, err)
		assert.Equal(t, cloud.issuer, tested.Issuer)
		assert.Equal(t, up, tested.Ok)
	}
}

// The server that runs a test sends the keys itself once Dagu Cloud is back,
// although it had none before the test.
func TestTestIdentityRepeatsUpload(t *testing.T) {
	t.Parallel()
	f, cloud, runUploader := newCloudTestFixture(t)
	cloud.down.Store(true)
	runUploader()

	tested, err := f.test(opsManager())
	require.NoError(t, err)
	require.False(t, tested.Ok)
	cloud.down.Store(false)
	select {
	case served := <-cloud.served:
		assert.Len(t, served.Keys, 1)
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not send the keys again")
	}
}

// Dagu Cloud stops serving the keys that it took once the license is revoked. A
// test asks it again, and says why it does not take them. That can name files of
// the server, so only an admin reads it.
func TestTestIdentityAfterRevocation(t *testing.T) {
	t.Parallel()
	const (
		failed = "Sending the server's keys to Dagu Cloud failed just now: "
		reason = "Dagu Cloud: Unauthorized; renew the server's license"
	)
	f, cloud, _ := newCloudTestFixture(t)
	accepted, err := f.test(f.admin())
	require.NoError(t, err)
	require.True(t, accepted.Ok)

	cloud.refusal = &cloudconn.RefusalError{Status: http.StatusUnauthorized}
	<-cloud.served // AWS finds no key from now on.
	admin, err := f.test(f.admin())
	require.NoError(t, err)
	assert.Contains(t, valueOf(admin.Error), "AccessDenied")
	require.Len(t, admin.Notes, 1, "a note to try again later would mislead")
	assert.Contains(t, admin.Notes[0], failed+reason)

	manager, err := f.test(opsManager())
	require.NoError(t, err)
	require.Len(t, manager.Notes, 1)
	assert.Contains(t, manager.Notes[0], failed+"an admin finds the reason in the server's log.")
	assert.NotContains(t, manager.Notes[0], "Unauthorized")
}

// AWS may go on without a new key that Dagu Cloud serves already.
func TestTestIdentityWithNewKey(t *testing.T) {
	t.Parallel()
	f, cloud, _ := newCloudTestFixture(t)
	// AWS finds only what waits here, so it does not find what Dagu Cloud takes.
	cloud.served = make(chan identity.JWKS)
	go func() { <-cloud.served }()
	refused, err := f.test(f.admin())
	require.NoError(t, err)
	assert.False(t, refused.Ok)
	require.Len(t, refused.Notes, 1)
	assert.Contains(t, refused.Notes[0], "Try again later")
}

// The DAGs without a workspace use the global connections, and their tokens
// name the default namespace.
func TestTestIdentityOfGlobalConnection(t *testing.T) {
	t.Parallel()
	f := newProbedFixture(t, &fakeSTS{}, connectedServer())
	resp, err := f.api.CreateConnection(f.admin(), apigen.CreateConnectionRequestObject{
		Params: apigen.CreateConnectionParams{Workspace: new("global")},
		Body: &apigen.CreateConnectionRequest{
			Name: "target", Provider: new(apigen.CreateConnectionRequestProviderOidc),
			Identity: &apigen.ConnectionIdentity{Audience: new("https://api.example"), Scope: new(apigen.ConnectionIdentityScopeNamespace)},
		},
	})
	require.NoError(t, expectResponse[apigen.CreateConnection201JSONResponse](resp, err))
	tested, err := f.api.TestIdentity(f.admin(), apigen.TestIdentityRequestObject{Body: &apigen.IdentityRequest{Identity: new("target")}})
	require.NoError(t, err)
	result := tested.(apigen.TestIdentity200JSONResponse)
	assert.True(t, result.Ok)
	assert.Equal(t, "server:"+identityServerID+":namespace:default", result.Subject)
	assert.Nil(t, result.Principal)
	require.Len(t, result.Notes, 1)
	assert.Contains(t, result.Notes[0], "only the relying party")
}

// Why a server cannot sign can name its files, so only an admin reads it.
func TestTestIdentityWithoutIssuer(t *testing.T) {
	t.Parallel()
	sts := &fakeSTS{}
	server := connectedServer()
	var unreadable error
	server.Licensed = func(context.Context) (bool, error) { return false, unreadable }
	f := newProbedFixture(t, sts, server)
	f.createTarget(t, apigen.ConnectionIdentityScopeNamespace)
	_, err := f.test(opsManager())
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, identity.ErrNotConnected.Error())

	unreadable = errors.New("the license is activated for another server ID")
	_, err = f.test(opsManager())
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, "the server's log")
	_, err = f.test(f.admin())
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, unreadable.Error())
	assert.Empty(t, sts.token)
	assert.Empty(t, auditEntriesOf(t, f.audit, "identity_test"))
}

// Only who could write and run a DAG with the connection may have a token sent.
// Otherwise whoever sets a connection's host would get a token there that no
// run could give them.
func TestTestIdentityNeedsDAGRights(t *testing.T) {
	t.Parallel()
	for name, restrict := range map[string]func(*connectionsFixture){
		"NoRuns":          func(f *connectionsFixture) { f.cfg.Server.Permissions[config.PermissionRunDAGs] = false },
		"NoWrites":        func(f *connectionsFixture) { f.cfg.Server.Permissions[config.PermissionWriteDAGs] = false },
		"ReadOnlyGitSync": func(f *connectionsFixture) { f.api.SetGitSyncMode(true, false) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sts := &fakeSTS{}
			f := newProbedFixture(t, sts, connectedServer())
			f.createTarget(t, apigen.ConnectionIdentityScopeNamespace)
			restrict(f)
			_, err := f.test(opsManager())
			requireForbidden(t, err)
			assert.Empty(t, sts.token)
		})
	}
}
