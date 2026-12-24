// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

// identityScope is the setting that the API holds as an enum and not as text.
const identityScope = "scope"

// identityField is how the API names a setting of an identity target, and where
// a request or response holds it.
type identityField struct {
	name  string
	value func(*api.ConnectionIdentity) **string
}

// identityFields holds the field of each setting of ir but identityScope, by
// the setting's name.
var identityFields = map[string]identityField{
	"role_arn":        {"roleArn", func(i *api.ConnectionIdentity) **string { return &i.RoleArn }},
	"region":          {"region", func(i *api.ConnectionIdentity) **string { return &i.Region }},
	"pool_provider":   {"poolProvider", func(i *api.ConnectionIdentity) **string { return &i.PoolProvider }},
	"service_account": {"serviceAccount", func(i *api.ConnectionIdentity) **string { return &i.ServiceAccount }},
	"project":         {"project", func(i *api.ConnectionIdentity) **string { return &i.Project }},
	"tenant_id":       {"tenantId", func(i *api.ConnectionIdentity) **string { return &i.TenantId }},
	"client_id":       {"clientId", func(i *api.ConnectionIdentity) **string { return &i.ClientId }},
	"authority_host":  {"authorityHost", func(i *api.ConnectionIdentity) **string { return &i.AuthorityHost }},
	"address":         {"address", func(i *api.ConnectionIdentity) **string { return &i.Address }},
	"role":            {"role", func(i *api.ConnectionIdentity) **string { return &i.Role }},
	"mount":           {"mount", func(i *api.ConnectionIdentity) **string { return &i.Mount }},
	"vault_namespace": {"vaultNamespace", func(i *api.ConnectionIdentity) **string { return &i.VaultNamespace }},
	"ca_cert":         {"caCert", func(i *api.ConnectionIdentity) **string { return &i.CaCert }},
	"audience":        {"audience", func(i *api.ConnectionIdentity) **string { return &i.Audience }},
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
		// The test may have created the first key. Dagu Cloud is sent the keys
		// until it has them.
		a.identityUploader.KeysChanged()
	}
	switch {
	case errors.Is(err, identity.ErrNoIssuer):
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
	own := target.Settings()
	for _, owner := range ir.IdentityProviders() {
		for _, setting := range ir.NewIdentityTarget(owner).Settings() {
			if setting.Name == identityScope {
				continue
			}
			field := identityFields[setting.Name]
			value := valueOf(*field.value(identity))
			if value == "" {
				continue
			}
			i := slices.IndexFunc(own, func(s ir.IdentitySetting) bool { return s.Name == setting.Name })
			if i < 0 {
				return nil, badConnectionRequest(fmt.Sprintf("identity.%s is a setting of %s, not of %s", field.name, owner, provider))
			}
			*own[i].Value = value
		}
	}
	if err := target.Validate(); err != nil {
		return nil, identityTargetError(err)
	}
	return target, nil
}

// identityTargetError is the bad request of a target that failed with err.
func identityTargetError(err error) error {
	setting, ok := errors.AsType[*ir.IdentitySettingError](err)
	if !ok {
		return badConnectionRequest(err.Error())
	}
	return badConnectionRequest(fmt.Sprintf("identity.%s %s", identityFieldName(setting.Setting), setting.Problem))
}

// identityFieldName returns the name in the API of a setting of ir.
func identityFieldName(setting string) string {
	if setting == identityScope {
		return setting
	}
	return identityFields[setting].name
}

// toConnectionIdentity returns target as the API shows it, or nil for a nil
// target. A setting that is not set is absent: its default is in force.
func toConnectionIdentity(target *ir.IdentityTarget) *api.ConnectionIdentity {
	if target == nil {
		return nil
	}
	identity := &api.ConnectionIdentity{Scope: ptrOf(api.ConnectionIdentityScope(target.Scope))}
	for _, setting := range target.Settings() {
		if setting.Name != identityScope {
			*identityFields[setting.Name].value(identity) = ptrOf(*setting.Value)
		}
	}
	return identity
}

// toIdentityFields returns the settings that a connection of provider, an
// identity provider, takes. A default that depends on a required setting
// holds that setting's key in angle brackets.
func toIdentityFields(provider connection.Provider) []api.ConnectionIdentityField {
	target := ir.NewIdentityTarget(ir.IdentityProvider(provider))
	for _, setting := range target.Settings() {
		if setting.Required {
			*setting.Value = "<" + identityFieldName(setting.Name) + ">"
		}
	}
	defaults := target.WithDefaults()
	var fields []api.ConnectionIdentityField
	for _, setting := range defaults.Settings() {
		field := api.ConnectionIdentityField{Name: identityFieldName(setting.Name), Required: setting.Required}
		if !setting.Required {
			field.Default = ptrOf(*setting.Value)
		}
		fields = append(fields, field)
	}
	return fields
}
