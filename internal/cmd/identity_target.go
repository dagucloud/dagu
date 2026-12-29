// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// identitySetting is a setting of an identity's target with what the CLI adds
// to it: its label, the usage of its flag, and where a connection holds it.
type identitySetting struct {
	ir.IdentitySetting
	label string
	usage string
	value func(*api.ConnectionIdentity) **string
}

const (
	identityScopeSetting   = "scope"
	identityProjectSetting = "project"
	// identityProjectFlag is the flag of identityProjectSetting: --project is
	// the old name of --namespace.
	identityProjectFlag = "gcp-project"
)

// flag returns the command-line flag that gives s.
func (s identitySetting) flag() commandLineFlag {
	usage := s.usage
	if s.Required {
		usage += " (required)"
	}
	return commandLineFlag{name: identityFlagName(s.Name), usage: usage}
}

// identityFlagName returns the name of the flag that gives the setting key.
func identityFlagName(key string) string {
	if key == identityProjectSetting {
		return identityProjectFlag
	}
	return strings.ReplaceAll(key, "_", "-")
}

// identitySettings holds what the CLI adds to each setting of ir, by the
// setting's name. A connection does not hold the scope as text, so
// identityScopeFlag stands for it.
var identitySettings = map[string]identitySetting{
	"role_arn":             {label: "Role ARN", usage: "ARN of the IAM role to assume", value: func(i *api.ConnectionIdentity) **string { return &i.RoleArn }},
	"region":               {label: "Region", usage: "AWS region of the token exchange and of the tools", value: func(i *api.ConnectionIdentity) **string { return &i.Region }},
	"pool_provider":        {label: "Pool provider", usage: "Workload identity pool provider, as projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>", value: func(i *api.ConnectionIdentity) **string { return &i.PoolProvider }},
	"service_account":      {label: "Service account", usage: "Email of a service account to impersonate", value: func(i *api.ConnectionIdentity) **string { return &i.ServiceAccount }},
	identityProjectSetting: {label: "Project", usage: "Google Cloud project that the tools work in", value: func(i *api.ConnectionIdentity) **string { return &i.Project }},
	"tenant_id":            {label: "Tenant ID", usage: "Microsoft Entra tenant, by ID or domain name", value: func(i *api.ConnectionIdentity) **string { return &i.TenantId }},
	"client_id":            {label: "Client ID", usage: "Client ID of the app registration or the managed identity", value: func(i *api.ConnectionIdentity) **string { return &i.ClientId }},
	"authority_host":       {label: "Authority host", usage: "HTTPS URL of a national cloud's sign-in endpoint (default: the public cloud's)", value: func(i *api.ConnectionIdentity) **string { return &i.AuthorityHost }},
	"address":              {label: "Address", usage: "HTTPS URL of the Vault server", value: func(i *api.ConnectionIdentity) **string { return &i.Address }},
	"role":                 {label: "Role", usage: "Role of the JWT auth method", value: func(i *api.ConnectionIdentity) **string { return &i.Role }},
	"mount":                {label: "Mount", usage: "Path of the JWT auth method (default: " + ir.DefaultVaultIdentityMount + ")", value: func(i *api.ConnectionIdentity) **string { return &i.Mount }},
	"vault_namespace":      {label: "Vault namespace", usage: "Vault namespace of the auth method", value: func(i *api.ConnectionIdentity) **string { return &i.VaultNamespace }},
	"ca_cert":              {label: "CA certificate", usage: "File with the CA certificate of the Vault server, on the host that calls it (default: the host's own CAs)", value: func(i *api.ConnectionIdentity) **string { return &i.CaCert }},
	"audience":             {label: "Audience", usage: "Audience of a token", value: func(i *api.ConnectionIdentity) **string { return &i.Audience }},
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

// identitySettingsOf returns the settings that target has, without the scope, in
// the order a person is asked for them.
func identitySettingsOf(target *ir.IdentityTarget) []identitySetting {
	var settings []identitySetting
	for _, held := range target.Settings() {
		if held.Name == identityScopeSetting {
			continue
		}
		setting := identitySettings[held.Name]
		setting.IdentitySetting = held
		settings = append(settings, setting)
	}
	return settings
}

// identityTargetFlags returns the flags that identityTargetOf reads.
func identityTargetFlags(provider ir.IdentityProvider) []commandLineFlag {
	var flags []commandLineFlag
	for _, setting := range identitySettingsOf(ir.NewIdentityTarget(provider)) {
		flags = append(flags, setting.flag())
	}
	return append(flags, identityScopeFlag)
}

// identityTargetOf returns the target of provider that the command's flags
// describe, which may lack settings.
func identityTargetOf(ctx *Context, provider ir.IdentityProvider) (*ir.IdentityTarget, error) {
	target := ir.NewIdentityTarget(provider)
	for _, setting := range identitySettingsOf(target) {
		value, err := ctx.StringParam(setting.flag().name)
		if err != nil {
			return nil, err
		}
		*setting.Value = value
	}
	scope, err := ctx.StringParam(identityScopeFlag.name)
	if err != nil {
		return nil, err
	}
	target.Scope = ir.IdentityScope(scope)
	return target, nil
}

// identityUpdateFlags returns the flags that givenIdentitySettings reads: those
// of every provider, since a command line does not say which one a connection
// has.
func identityUpdateFlags() []commandLineFlag {
	flags := []commandLineFlag{identityScopeFlag}
	for name, setting := range identitySettings {
		flags = append(flags, commandLineFlag{name: identityFlagName(name), usage: setting.usage})
	}
	return flags
}

// givenIdentitySettings returns the settings whose flags are on the command
// line, by their names. One with an empty value is there too.
func givenIdentitySettings(ctx *Context) (map[string]string, error) {
	given := make(map[string]string)
	for _, name := range append(slices.Collect(maps.Keys(identitySettings)), identityScopeSetting) {
		flag := identityFlagName(name)
		if !ctx.Command.Flags().Changed(flag) {
			continue
		}
		value, err := ctx.StringParam(flag)
		if err != nil {
			return nil, err
		}
		given[name] = value
	}
	return given, nil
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
	for _, setting := range identitySettingsOf(target) {
		if value := *setting.Value; value != "" {
			*setting.value(identity) = &value
		}
	}
	return identity
}

// identityTargetFrom returns the target at provider that identity, as the API
// gives it, holds.
func identityTargetFrom(provider api.ConnectionProviderName, identity *api.ConnectionIdentity) *ir.IdentityTarget {
	target := ir.NewIdentityTarget(ir.IdentityProvider(provider))
	for _, setting := range identitySettingsOf(target) {
		*setting.Value = derefString(*setting.value(identity))
	}
	if identity.Scope != nil {
		target.Scope = ir.IdentityScope(*identity.Scope)
	}
	return target
}

// needsNewTrust reports whether a provider that trusts before must be set up
// again for after, which has the same provider: whether they differ in a setting
// that is in the tokens or that the setup uses.
func needsNewTrust(before, after ir.IdentityTarget) bool {
	before, after = before.WithDefaults(), after.WithDefaults()
	old := before.Settings()
	for i, setting := range after.Settings() {
		switch {
		case slices.Contains([]string{"region", "authority_host", "ca_cert"}, setting.Name):
			// It is in no token and no setup.
		case setting.Name == identityProjectSetting && after.GCP.ServiceAccount != "":
			// The setup grants a role on the project only without an account.
		case *setting.Value != *old[i].Value:
			return true
		}
	}
	return false
}

// identityRows returns the settings of identity, whose target is at provider,
// or nothing for a nil one. One that is not set has no value.
func identityRows(provider api.ConnectionProviderName, identity *api.ConnectionIdentity) []labeledValue {
	if identity == nil {
		return nil
	}
	var rows []labeledValue
	for _, setting := range identitySettingsOf(ir.NewIdentityTarget(ir.IdentityProvider(provider))) {
		rows = append(rows, labeledValue{setting.label, derefString(*setting.value(identity))})
	}
	if scope := identity.Scope; scope != nil {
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
	for _, setting := range identitySettingsOf(ir.NewIdentityTarget(ir.IdentityProvider(conn.Provider))) {
		if value := derefString(*setting.value(conn.Identity)); value != "" {
			settings = append(settings, setting.flag().name+"="+value)
		}
	}
	if scope := conn.Identity.Scope; scope != nil {
		settings = append(settings, identityScopeSetting+"="+string(*scope))
	}
	return strings.Join(settings, ", ")
}
