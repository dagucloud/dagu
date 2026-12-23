// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// identitySetting is a setting of an identity's target: its key in a DAG, how
// the CLI names it, and where a connection and a target hold it.
type identitySetting struct {
	key      string
	label    string
	usage    string
	required bool
	value    func(*api.ConnectionIdentity) **string
	target   func(*ir.IdentityTarget) *string
}

const (
	identityScopeSetting          = "scope"
	identityProjectSetting        = "project"
	identityAccountSetting        = "service_account"
	identityVaultNamespaceSetting = "vault_namespace"
	// identityProjectFlag is the flag of identityProjectSetting: --project is
	// the old name of --namespace.
	identityProjectFlag = "gcp-project"
)

// flag returns the command-line flag that gives s.
func (s identitySetting) flag() commandLineFlag {
	usage := s.usage
	if s.required {
		usage += " (required)"
	}
	return commandLineFlag{name: identityFlagName(s.key), usage: usage}
}

// identityFlagName returns the name of the flag that gives the setting key.
func identityFlagName(key string) string {
	if key == identityProjectSetting {
		return identityProjectFlag
	}
	return strings.ReplaceAll(key, "_", "-")
}

// identitySettings holds the settings of each provider's own, in the order a
// person is asked for them.
var identitySettings = map[ir.IdentityProvider][]identitySetting{
	ir.IdentityProviderAWS: {
		{"role_arn", "Role ARN", "ARN of the IAM role to assume", true, func(i *api.ConnectionIdentity) **string { return &i.RoleArn }, func(t *ir.IdentityTarget) *string { return &t.AWS.RoleARN }},
		{"region", "Region", "AWS region of the token exchange and of the tools", false, func(i *api.ConnectionIdentity) **string { return &i.Region }, func(t *ir.IdentityTarget) *string { return &t.AWS.Region }},
	},
	ir.IdentityProviderGCP: {
		{"pool_provider", "Pool provider", "Workload identity pool provider, as projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>", true, func(i *api.ConnectionIdentity) **string { return &i.PoolProvider }, func(t *ir.IdentityTarget) *string { return &t.GCP.PoolProvider }},
		{identityAccountSetting, "Service account", "Email of a service account to impersonate", false, func(i *api.ConnectionIdentity) **string { return &i.ServiceAccount }, func(t *ir.IdentityTarget) *string { return &t.GCP.ServiceAccount }},
		{identityProjectSetting, "Project", "Google Cloud project that the tools work in", false, func(i *api.ConnectionIdentity) **string { return &i.Project }, func(t *ir.IdentityTarget) *string { return &t.GCP.Project }},
	},
	ir.IdentityProviderAzure: {
		{"tenant_id", "Tenant ID", "Microsoft Entra tenant, by ID or domain name", true, func(i *api.ConnectionIdentity) **string { return &i.TenantId }, func(t *ir.IdentityTarget) *string { return &t.Azure.TenantID }},
		{"client_id", "Client ID", "Client ID of the app registration or the managed identity", true, func(i *api.ConnectionIdentity) **string { return &i.ClientId }, func(t *ir.IdentityTarget) *string { return &t.Azure.ClientID }},
		{"authority_host", "Authority host", "HTTPS URL of a national cloud's sign-in endpoint (default: the public cloud's)", false, func(i *api.ConnectionIdentity) **string { return &i.AuthorityHost }, func(t *ir.IdentityTarget) *string { return &t.Azure.AuthorityHost }},
	},
	ir.IdentityProviderVault: {
		{"address", "Address", "HTTPS URL of the Vault server", true, func(i *api.ConnectionIdentity) **string { return &i.Address }, func(t *ir.IdentityTarget) *string { return &t.Vault.Address }},
		{"role", "Role", "Role of the JWT auth method", true, func(i *api.ConnectionIdentity) **string { return &i.Role }, func(t *ir.IdentityTarget) *string { return &t.Vault.Role }},
		{"mount", "Mount", "Path of the JWT auth method (default: " + ir.DefaultVaultIdentityMount + ")", false, func(i *api.ConnectionIdentity) **string { return &i.Mount }, func(t *ir.IdentityTarget) *string { return &t.Vault.Mount }},
		{identityVaultNamespaceSetting, "Vault namespace", "Vault namespace of the auth method", false, func(i *api.ConnectionIdentity) **string { return &i.VaultNamespace }, func(t *ir.IdentityTarget) *string { return &t.Vault.Namespace }},
		{"ca_cert", "CA certificate", "File with the CA certificate of the Vault server, on the host that calls it (default: the host's own CAs)", false, func(i *api.ConnectionIdentity) **string { return &i.CaCert }, func(t *ir.IdentityTarget) *string { return &t.Vault.CACert }},
	},
}

// identityProviderTitles names the providers in help.
var identityProviderTitles = map[ir.IdentityProvider]string{
	ir.IdentityProviderAWS:   "AWS",
	ir.IdentityProviderGCP:   "Google Cloud",
	ir.IdentityProviderAzure: "Azure",
	ir.IdentityProviderVault: "HashiCorp Vault",
	ir.IdentityProviderOIDC:  "any other relying party",
}

var identityScopeFlag = commandLineFlag{
	name:  identityScopeSetting,
	usage: "How much of the server a token's sub names: server, namespace, or dag (default: namespace for azure, else dag)",
}

// identitySettingsOf returns the settings of provider and the audience, which
// every provider takes.
func identitySettingsOf(provider ir.IdentityProvider) []identitySetting {
	return append(slices.Clone(identitySettings[provider]), identitySetting{
		key: "audience", label: "Audience", usage: "Audience of a token",
		required: ir.NewIdentityTarget(provider).WithDefaults().Audience == "",
		value:    func(i *api.ConnectionIdentity) **string { return &i.Audience },
		target:   func(t *ir.IdentityTarget) *string { return &t.Audience },
	})
}

// identityTargetFlags returns the flags that identityTargetOf reads.
func identityTargetFlags(provider ir.IdentityProvider) []commandLineFlag {
	var flags []commandLineFlag
	for _, setting := range identitySettingsOf(provider) {
		flags = append(flags, setting.flag())
	}
	return append(flags, identityScopeFlag)
}

// identityTargetOf returns the target of provider that the command's flags
// describe, which may lack settings.
func identityTargetOf(ctx *Context, provider ir.IdentityProvider) (*ir.IdentityTarget, error) {
	target := ir.NewIdentityTarget(provider)
	for _, setting := range identitySettingsOf(provider) {
		value, err := ctx.StringParam(setting.flag().name)
		if err != nil {
			return nil, err
		}
		*setting.target(target) = value
	}
	scope, err := ctx.StringParam(identityScopeFlag.name)
	if err != nil {
		return nil, err
	}
	target.Scope = ir.IdentityScope(scope)
	return target, nil
}

// validateIdentityTarget reports the first setting of target that is not
// valid, by its flag.
func validateIdentityTarget(target *ir.IdentityTarget) error {
	err := target.Validate()
	if setting, ok := errors.AsType[*ir.IdentitySettingError](err); ok {
		return fmt.Errorf("--%s %s", identityFlagName(setting.Setting), setting.Problem)
	}
	return err
}

// identityOf returns target as the API takes it.
func identityOf(target *ir.IdentityTarget) *api.ConnectionIdentity {
	identity := &api.ConnectionIdentity{}
	if target.Scope != "" {
		identity.Scope = new(api.ConnectionIdentityScope(target.Scope))
	}
	for _, setting := range identitySettingsOf(target.Provider) {
		if value := *setting.target(target); value != "" {
			*setting.value(identity) = &value
		}
	}
	return identity
}

// identityRows returns the settings of an identity connection. One that is not
// set has no value.
func identityRows(conn *api.Connection) []labeledValue {
	if conn.Identity == nil {
		return nil
	}
	var rows []labeledValue
	for _, setting := range identitySettingsOf(ir.IdentityProvider(conn.Provider)) {
		rows = append(rows, labeledValue{setting.label, derefString(*setting.value(conn.Identity))})
	}
	if scope := conn.Identity.Scope; scope != nil {
		rows = append(rows, labeledValue{"Scope", string(*scope)})
	}
	return rows
}

// identityBrief lists the settings of an identity connection as the flags take
// them.
func identityBrief(conn *api.Connection) string {
	if conn.Identity == nil {
		return ""
	}
	var settings []string
	for _, setting := range identitySettingsOf(ir.IdentityProvider(conn.Provider)) {
		if value := derefString(*setting.value(conn.Identity)); value != "" {
			settings = append(settings, setting.flag().name+"="+value)
		}
	}
	if scope := conn.Identity.Scope; scope != nil {
		settings = append(settings, identityScopeSetting+"="+string(*scope))
	}
	return strings.Join(settings, ", ")
}

// printIdentityTest prints the token's claims, the provider's answer, and what
// the trust must hold. It fails when the test of name failed.
func printIdentityTest(out io.Writer, name string, result *probe.Result) error {
	printLabeled(out, "", []labeledValue{
		{"Issuer", result.Issuer},
		{"Subject", result.Subject},
		{"Audience", result.Audience},
		{"Accepted as", result.Principal},
		{"Failed", result.Failure},
	})
	for _, text := range append([]string{result.Trust}, result.Notes...) {
		_, _ = fmt.Fprintf(out, "\n%s\n", printable(text))
	}
	if result.Failure != "" {
		return fmt.Errorf("the test of %s failed", name)
	}
	return nil
}
