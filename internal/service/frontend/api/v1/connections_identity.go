// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

const (
	identityFieldScope    = "scope"
	identityFieldAudience = "audience"
)

// identityField is a setting of one identity provider: its key in the API
// and in a DAG, and where a request or response and a target hold it.
type identityField struct {
	name     string
	dagKey   string
	required bool
	value    func(*api.ConnectionIdentity) **string
	setting  func(*ir.IdentityTarget) *string
}

// identityFields holds the settings of each identity provider, in the order
// a client asks for them. Every provider also takes a scope and an audience.
var identityFields = map[ir.IdentityProvider][]identityField{
	ir.IdentityProviderAWS: {
		{"roleArn", "role_arn", true, func(i *api.ConnectionIdentity) **string { return &i.RoleArn }, func(t *ir.IdentityTarget) *string { return &t.AWS.RoleARN }},
		{"region", "region", false, func(i *api.ConnectionIdentity) **string { return &i.Region }, func(t *ir.IdentityTarget) *string { return &t.AWS.Region }},
	},
	ir.IdentityProviderGCP: {
		{"poolProvider", "pool_provider", true, func(i *api.ConnectionIdentity) **string { return &i.PoolProvider }, func(t *ir.IdentityTarget) *string { return &t.GCP.PoolProvider }},
		{"serviceAccount", "service_account", false, func(i *api.ConnectionIdentity) **string { return &i.ServiceAccount }, func(t *ir.IdentityTarget) *string { return &t.GCP.ServiceAccount }},
		{"project", "project", false, func(i *api.ConnectionIdentity) **string { return &i.Project }, func(t *ir.IdentityTarget) *string { return &t.GCP.Project }},
	},
	ir.IdentityProviderAzure: {
		{"tenantId", "tenant_id", true, func(i *api.ConnectionIdentity) **string { return &i.TenantId }, func(t *ir.IdentityTarget) *string { return &t.Azure.TenantID }},
		{"clientId", "client_id", true, func(i *api.ConnectionIdentity) **string { return &i.ClientId }, func(t *ir.IdentityTarget) *string { return &t.Azure.ClientID }},
		{"authorityHost", "authority_host", false, func(i *api.ConnectionIdentity) **string { return &i.AuthorityHost }, func(t *ir.IdentityTarget) *string { return &t.Azure.AuthorityHost }},
	},
	ir.IdentityProviderVault: {
		{"address", "address", true, func(i *api.ConnectionIdentity) **string { return &i.Address }, func(t *ir.IdentityTarget) *string { return &t.Vault.Address }},
		{"role", "role", true, func(i *api.ConnectionIdentity) **string { return &i.Role }, func(t *ir.IdentityTarget) *string { return &t.Vault.Role }},
		{"mount", "mount", false, func(i *api.ConnectionIdentity) **string { return &i.Mount }, func(t *ir.IdentityTarget) *string { return &t.Vault.Mount }},
		{"vaultNamespace", "vault_namespace", false, func(i *api.ConnectionIdentity) **string { return &i.VaultNamespace }, func(t *ir.IdentityTarget) *string { return &t.Vault.Namespace }},
		{"caCert", "ca_cert", false, func(i *api.ConnectionIdentity) **string { return &i.CaCert }, func(t *ir.IdentityTarget) *string { return &t.Vault.CACert }},
	},
}

// workloadIdentityEnabled reports whether the experimental_workload_identity
// switch is on. While it is off, the identity providers are neither listed
// nor accepted.
func (a *API) workloadIdentityEnabled() bool {
	return a.config != nil && a.config.WorkloadIdentityEnabled
}

// createIdentity creates the identity connection that body describes in ws.
func (a *API) createIdentity(ctx context.Context, ws string, body *api.CreateConnectionRequest) (api.CreateConnectionResponseObject, error) {
	provider := connection.Provider(valueOf(body.Provider))
	if !a.workloadIdentityEnabled() {
		return nil, errIdentityProvider(provider)
	}
	if body.App != nil || body.Resource != nil || body.Client != nil || body.Token != nil || body.Headers != nil || hasModelFields(body) {
		return nil, badConnectionRequest("An identity connection takes no app, resource, client, token, headers, or model settings")
	}
	target, err := identityTarget(provider, body.Identity)
	if err != nil {
		return nil, err
	}
	grant := connection.GrantWorkloadIdentity
	if body.Grant != nil {
		grant = connection.Grant(*body.Grant)
	}
	created, err := a.storeInWorkspace(ctx, ws, &connection.Connection{
		Workspace: ws,
		Name:      body.Name,
		Provider:  provider,
		Grant:     grant,
		Identity:  target,
		// The record refuses these fields, naming them.
		Services:         connectionServices(body.Services),
		Scopes:           valueOf(body.Scopes),
		BoundHosts:       valueOf(body.BoundHosts),
		AllowTokenExport: valueOf(body.AllowTokenExport),
	})
	if err != nil {
		return nil, err
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_create", connectionAuditDetails(created))
	resp, err := a.connectionResponse(ctx, created)
	if err != nil {
		return nil, err
	}
	return api.CreateConnection201JSONResponse(resp), nil
}

// updateIdentityConnection replaces the target of conn, an identity
// connection, with the one that body describes.
func (a *API) updateIdentityConnection(ctx context.Context, conn *connection.Connection, body *api.UpdateConnectionRequest) (api.Connection, error) {
	if !a.workloadIdentityEnabled() {
		return api.Connection{}, errIdentityProvider(conn.Provider)
	}
	if body.Services != nil || body.Scopes != nil || body.BoundHosts != nil || body.AllowTokenExport != nil ||
		body.Protocols != nil || body.ModelsUrl != nil || body.AllowedModels != nil || body.Key != nil {
		return api.Connection{}, badConnectionRequest("Only identity is changed on an identity connection")
	}
	updated, err := a.connectionStore.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		if c.ID != conn.ID {
			return connection.ErrNotFound
		}
		if body.Identity == nil {
			return nil
		}
		var err error
		c.Identity, err = identityTarget(c.Provider, body.Identity)
		return err
	})
	if errors.Is(err, connection.ErrNotFound) {
		return api.Connection{}, errConnectionNotFound
	}
	if err != nil {
		return api.Connection{}, connectionWriteError("update connection", err)
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_update", connectionAuditDetails(updated))
	return a.connectionResponse(ctx, updated)
}

// testIdentityConnection trades a token with the provider of conn, an identity
// connection.
func (a *API) testIdentityConnection(ctx context.Context, conn *connection.Connection) (api.TestConnectionResponseObject, error) {
	if !a.workloadIdentityEnabled() || a.identityProber == nil {
		return nil, errIdentityProvider(conn.Provider)
	}
	namespace := conn.Workspace
	if namespace == secretpkg.GlobalWorkspace {
		// The DAGs without a workspace use it, whose tokens name the default
		// namespace.
		namespace = ""
	}
	// The provider gets a token that is as good as a run's, so only who could
	// write and run a DAG with the connection may have it sent.
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireDAGWriteForWorkspace(ctx, namespace); err != nil {
		return nil, err
	}
	if a.identityUploader != nil {
		// The test can mint the server's first token.
		a.identityUploader.UploadForRun(ctx)
	}
	result, err := a.identityProber.Test(ctx, probe.Request{Target: *conn.Identity, Name: conn.Name, Namespace: namespace})
	if a.identityUploader != nil {
		// The test may have pinned Dagu Cloud. Keys that it still lacks are
		// then sent until it has them.
		a.identityUploader.KeysChanged()
	}
	switch {
	case errors.Is(err, identity.ErrNoIssuer), errors.Is(err, identity.ErrIssuerMismatch):
		return nil, &Error{Code: api.ErrorCodeConflict, Message: err.Error(), HTTPStatus: http.StatusConflict}
	case err != nil:
		return nil, fmt.Errorf("failed to test the identity connection: %w", err)
	}
	a.auditIdentityTest(ctx, conn, result)
	return api.TestConnection200JSONResponse{
		Services: toConnectionProbes([]connection.Probe{{Error: result.Failure}}),
		Identity: &api.ConnectionIdentityTest{
			Issuer:    result.Issuer,
			Subject:   result.Subject,
			Audience:  result.Audience,
			Trust:     result.Trust,
			Principal: ptrOf(result.Principal),
			Notes:     nonNil(result.Notes),
		},
	}, nil
}

// auditIdentityTest records where a test of conn sent a token, which sub and
// aud the token had, and the outcome. The entry holds no token, and is written
// also when the client left.
func (a *API) auditIdentityTest(ctx context.Context, conn *connection.Connection, result *probe.Result) {
	details := connectionAuditKey(conn)
	details["provider"] = string(conn.Provider)
	details["host"] = result.Host
	details["subject"] = result.Subject
	details["audience"] = result.Audience
	details["ok"] = result.Failure == ""
	if result.Failure != "" {
		details["reason"] = result.Failure
	}
	a.logAudit(context.WithoutCancel(ctx), audit.CategoryConnection, "connection_test", details)
}

// requireSignIn refuses an identity connection to the routes of a sign-in or
// a token fetch, since it has no account and no token.
func requireSignIn(conn *connection.Connection) error {
	if conn.Provider.WorkloadIdentity() {
		return badConnectionRequest(fmt.Sprintf("Connection %q is an identity connection, which has nothing to sign in to", conn.Name))
	}
	return nil
}

func errIdentityProvider(provider connection.Provider) error {
	return badConnectionRequest(fmt.Sprintf("The provider %s is not supported by this server", provider))
}

// identityTarget returns the target of provider that identity describes. It
// refuses a setting of another provider and a target that is not valid,
// naming the setting as the API does.
func identityTarget(provider connection.Provider, identity *api.ConnectionIdentity) (*ir.IdentityTarget, error) {
	if identity == nil {
		return nil, badConnectionRequest("An identity connection needs identity, the settings of its target")
	}
	target := ir.NewIdentityTarget(ir.IdentityProvider(provider))
	target.Scope = ir.IdentityScope(valueOf(identity.Scope))
	target.Audience = valueOf(identity.Audience)
	for _, owner := range ir.IdentityProviders() {
		for _, field := range identityFields[owner] {
			value := valueOf(*field.value(identity))
			if value == "" {
				continue
			}
			if owner != target.Provider {
				return nil, badConnectionRequest(fmt.Sprintf("identity.%s is a setting of %s, not of %s", field.name, owner, provider))
			}
			*field.setting(target) = value
		}
	}
	if err := target.Validate(); err != nil {
		return nil, identityTargetError(target.Provider, err)
	}
	return target, nil
}

// identityTargetError is the bad request of a target of provider that failed
// with err. The key of scope and audience is the same in a DAG and the API.
func identityTargetError(provider ir.IdentityProvider, err error) error {
	setting, ok := errors.AsType[*ir.IdentitySettingError](err)
	if !ok {
		return badConnectionRequest(err.Error())
	}
	name := setting.Setting
	for _, field := range identityFields[provider] {
		if field.dagKey == name {
			name = field.name
			break
		}
	}
	return badConnectionRequest(fmt.Sprintf("identity.%s %s", name, setting.Problem))
}

// toConnectionIdentity returns target as the API shows it, or nil for a nil
// target. A setting that is not set is absent: its default is in force.
func toConnectionIdentity(target *ir.IdentityTarget) *api.ConnectionIdentity {
	if target == nil {
		return nil
	}
	identity := &api.ConnectionIdentity{
		Scope:    ptrOf(api.ConnectionIdentityScope(target.Scope)),
		Audience: ptrOf(target.Audience),
	}
	for _, field := range identityFields[target.Provider] {
		*field.value(identity) = ptrOf(*field.setting(target))
	}
	return identity
}

// toIdentityFields returns the settings that a connection of provider, an
// identity provider, takes. A default that depends on a required setting
// holds that setting's key in angle brackets.
func toIdentityFields(provider connection.Provider) []api.ConnectionIdentityField {
	target := ir.NewIdentityTarget(ir.IdentityProvider(provider))
	settings := identityFields[target.Provider]
	for _, field := range settings {
		if field.required {
			*field.setting(target) = "<" + field.name + ">"
		}
	}
	defaults := target.WithDefaults()
	fields := make([]api.ConnectionIdentityField, 0, len(settings)+2)
	for _, field := range settings {
		resp := api.ConnectionIdentityField{Name: field.name, Required: field.required}
		if !field.required {
			resp.Default = ptrOf(*field.setting(&defaults))
		}
		fields = append(fields, resp)
	}
	return append(fields,
		api.ConnectionIdentityField{Name: identityFieldScope, Default: ptrOf(string(defaults.Scope))},
		api.ConnectionIdentityField{Name: identityFieldAudience, Required: defaults.Audience == "", Default: ptrOf(defaults.Audience)},
	)
}
