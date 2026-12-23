// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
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

// newIdentityFixture is newConnectionsFixture whose server has workload
// identity on.
func newIdentityFixture(t *testing.T, opts ...apiv1.APIOption) *connectionsFixture {
	t.Helper()
	f := newConnectionsFixture(t, opts...)
	f.cfg.WorkloadIdentityEnabled = true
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

// newProbedFixture is newIdentityFixture for server, whose tests of a connection
// trade with sts.
func newProbedFixture(t *testing.T, sts *fakeSTS, server identity.Server) *connectionsFixture {
	t.Helper()
	aws := httptest.NewServer(sts)
	t.Cleanup(aws.Close)
	f := newIdentityFixture(t, apiv1.WithIdentityProber(&probe.Prober{
		Keys:   &identitytest.KeyStore{},
		Server: server,
		Clouds: exchange.Client{Endpoints: exchange.Endpoints{AWSSTS: aws.URL}},
	}))
	f.cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true, config.PermissionRunDAGs: true}
	return f
}

// test tests the connection target in the workspace ws.
func (f *connectionsFixture) test(ctx context.Context, ws string) (apigen.TestConnection200JSONResponse, error) {
	resp, err := f.api.TestConnection(ctx, apigen.TestConnectionRequestObject{Name: "target", Params: apigen.TestConnectionParams{Workspace: &ws}})
	if err := expectResponse[apigen.TestConnection200JSONResponse](resp, err); err != nil {
		return apigen.TestConnection200JSONResponse{}, err
	}
	return resp.(apigen.TestConnection200JSONResponse), nil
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
			scope("dag"), {Name: "audience", Default: new("sts.amazonaws.com")},
		},
		apigen.ConnectionProviderNameGcp: {
			{Name: "poolProvider", Required: true}, {Name: "serviceAccount"}, {Name: "project"},
			scope("dag"), {Name: "audience", Default: new("https://iam.googleapis.com/<poolProvider>")},
		},
		apigen.ConnectionProviderNameAzure: {
			{Name: "tenantId", Required: true}, {Name: "clientId", Required: true}, {Name: "authorityHost"},
			scope("namespace"), {Name: "audience", Default: new("api://AzureADTokenExchange")},
		},
		apigen.ConnectionProviderNameVault: {
			{Name: "address", Required: true}, {Name: "role", Required: true}, {Name: "mount", Default: new("jwt")},
			{Name: "vaultNamespace"}, {Name: "caCert"},
			scope("dag"), {Name: "audience", Required: true},
		},
		apigen.ConnectionProviderNameOidc: {scope("dag"), {Name: "audience", Required: true}},
	}, fields)
}

// With the switch off, the server neither lists nor accepts the identity
// providers, and a connection made while it was on can still be read and
// removed.
func TestIdentityProvidersSwitchedOff(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	body := func(name string) *apigen.CreateConnectionRequest {
		return &apigen.CreateConnectionRequest{
			Name: name, Provider: new(apigen.CreateConnectionRequestProviderAws), Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN)},
		}
	}
	created, err := f.createIn(opsManager(), body("target"))
	require.NoError(t, err)

	f.cfg.WorkloadIdentityEnabled = false
	assert.Empty(t, f.identityFieldsOf(t))
	_, err = f.createIn(f.admin(), body("other"))
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "The provider aws is not supported by this server")
	_, err = f.updateModel(f.admin(), "target", &apigen.UpdateConnectionRequest{Identity: created.Identity})
	requireStatus(t, http.StatusBadRequest, err)

	params := apigen.DeleteConnectionParams{Workspace: new("ops")}
	resp, err := f.api.DeleteConnection(opsManager(), apigen.DeleteConnectionRequestObject{Name: "target", Params: params})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](resp, err))
}

// A developer tests an identity connection as every other one. The response
// holds what the provider took the token for, but neither the token nor a
// credential.
func TestTestIdentityConnection(t *testing.T) {
	t.Parallel()
	sts := &fakeSTS{}
	f := newProbedFixture(t, sts, connectedServer())
	body := &apigen.CreateConnectionRequest{
		Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws), Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN)},
	}
	_, err := f.createIn(opsManager(), body)
	require.NoError(t, err)

	_, err = f.test(viewerIn("ops"), "ops")
	requireForbidden(t, err)
	assert.Empty(t, sts.token)

	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	accepted, err := f.test(developer, "ops")
	require.NoError(t, err)
	subject := "server:" + identityServerID + ":namespace:ops"
	assert.Equal(t, []apigen.ConnectionProbe{{Ok: true}}, accepted.Services)
	require.NotNil(t, accepted.Identity)
	assert.Equal(t, identityIssuer, accepted.Identity.Issuer)
	assert.Equal(t, subject+":test:target", accepted.Identity.Subject)
	assert.Equal(t, "sts.amazonaws.com", accepted.Identity.Audience)
	assert.Equal(t, new(identitySessionARN), accepted.Identity.Principal)
	assert.Contains(t, accepted.Identity.Trust, subject+":dag:<path>")
	assert.NotContains(t, accepted.Identity.Trust, ":test:")
	assert.Contains(t, strings.Join(accepted.Identity.Notes, " "), subject+":dag:<path>")
	require.NotEmpty(t, sts.token)
	for _, secret := range []string{sts.token, "secret-key"} {
		assert.NotContains(t, mustJSON(t, accepted), secret)
	}

	sts.refuse = true
	refused, err := f.test(developer, "ops")
	require.NoError(t, err)
	require.Len(t, refused.Services, 1)
	assert.False(t, refused.Services[0].Ok)
	assert.Contains(t, valueOf(refused.Services[0].Error), "AccessDenied: Not authorized")
	assert.Nil(t, refused.Identity.Principal)
	assert.NotContains(t, mustJSON(t, refused), sts.token)

	// Both tests are in the audit log, which holds no token.
	entries := auditEntriesOf(t, f.audit, "connection_test")
	require.Len(t, entries, 2)
	for _, details := range entries {
		assert.Equal(t, "target", details["name"])
		assert.Equal(t, "aws", details["provider"])
		assert.Equal(t, "sts.us-east-1.amazonaws.com", details["host"])
		assert.Equal(t, subject+":test:target", details["subject"])
		assert.Equal(t, "sts.amazonaws.com", details["audience"])
		assert.NotContains(t, mustJSON(t, details), sts.token)
	}
	assert.Equal(t, true, entries[0]["ok"])
	assert.NotContains(t, entries[0], "reason")
	assert.Equal(t, false, entries[1]["ok"])
	assert.Contains(t, entries[1]["reason"], "AccessDenied: Not authorized")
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
	f = newIdentityFixture(t, apiv1.WithCloudIdentity(uploader), apiv1.WithIdentityProber(&probe.Prober{
		Keys: keys, Server: server, Clouds: exchange.Client{Endpoints: exchange.Endpoints{AWSSTS: sts.URL}},
	}))
	f.cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true, config.PermissionRunDAGs: true}
	_, err := f.createIn(opsManager(), &apigen.CreateConnectionRequest{
		Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws), Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN)},
	})
	require.NoError(t, err)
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
func TestTestIdentityConnectionSendsKeys(t *testing.T) {
	t.Parallel()
	f, cloud, _ := newCloudTestFixture(t)
	for _, up := range []bool{false, true} {
		cloud.down.Store(!up)
		tested, err := f.test(opsManager(), "ops")
		require.NoError(t, err)
		assert.Equal(t, cloud.issuer, tested.Identity.Issuer)
		assert.Equal(t, up, tested.Services[0].Ok)
	}
}

// The server that runs a test sends the keys itself once Dagu Cloud is back,
// although it had none before the test.
func TestTestIdentityConnectionRepeatsUpload(t *testing.T) {
	t.Parallel()
	f, cloud, runUploader := newCloudTestFixture(t)
	cloud.down.Store(true)
	runUploader()

	tested, err := f.test(opsManager(), "ops")
	require.NoError(t, err)
	require.False(t, tested.Services[0].Ok)
	cloud.down.Store(false)
	select {
	case served := <-cloud.served:
		assert.Len(t, served.Keys, 1)
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not send the keys again")
	}
}

// The DAGs without a workspace use the global connections, and their tokens
// name the default namespace.
func TestTestGlobalIdentityConnection(t *testing.T) {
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
	tested, err := f.test(f.admin(), "global")
	require.NoError(t, err)
	assert.Equal(t, []apigen.ConnectionProbe{{Ok: true}}, tested.Services)
	assert.Equal(t, "server:"+identityServerID+":namespace:default", tested.Identity.Subject)
	assert.Nil(t, tested.Identity.Principal)
	assert.Len(t, tested.Identity.Notes, 1)
	assert.Contains(t, tested.Identity.Notes[0], "only the relying party")
}

func TestTestIdentityConnectionRefused(t *testing.T) {
	t.Parallel()
	sts := &fakeSTS{}
	server := connectedServer()
	var unreadable error
	server.Licensed = func(context.Context) (bool, error) { return false, unreadable }
	f := newProbedFixture(t, sts, server)
	_, err := f.createIn(opsManager(), &apigen.CreateConnectionRequest{
		Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws), Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN)},
	})
	require.NoError(t, err)
	_, err = f.test(opsManager(), "ops")
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, identity.ErrNotConnected.Error())

	unreadable = errors.New("the license is activated for another server ID")
	_, err = f.test(opsManager(), "ops")
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, unreadable.Error())

	f.cfg.WorkloadIdentityEnabled = false
	_, err = f.test(opsManager(), "ops")
	requireStatus(t, http.StatusBadRequest, err)
	assert.Empty(t, sts.token)
	assert.Empty(t, auditEntriesOf(t, f.audit, "connection_test"))
}

// Only who could write and run a DAG with the connection may have a token sent.
// Otherwise whoever sets a connection's host would get a token there that no
// run could give them.
func TestTestIdentityConnectionNeedsDAGRights(t *testing.T) {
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
			_, err := f.createIn(opsManager(), &apigen.CreateConnectionRequest{
				Name: "target", Provider: new(apigen.CreateConnectionRequestProviderAws), Identity: &apigen.ConnectionIdentity{RoleArn: new(identityRoleARN)},
			})
			require.NoError(t, err)
			restrict(f)
			_, err = f.test(opsManager(), "ops")
			requireForbidden(t, err)
			assert.Empty(t, sts.token)
		})
	}
}
