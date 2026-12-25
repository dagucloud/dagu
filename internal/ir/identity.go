// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
)

// IdentityTarget is what a workload identity reaches: a provider with its
// settings, and the scope and audience of the tokens it accepts. It holds no
// secret.
type IdentityTarget struct {
	Provider IdentityProvider `json:"provider"`
	// AWS, GCP, Azure, and Vault hold the settings of the provider they are
	// named after, and are nil for every other. IdentityProviderOIDC has no
	// settings of its own.
	AWS   *AWSIdentity   `json:"aws,omitempty"`
	GCP   *GCPIdentity   `json:"gcp,omitempty"`
	Azure *AzureIdentity `json:"azure,omitempty"`
	Vault *VaultIdentity `json:"vault,omitempty"`
	// Scope is how much of the server the subject of a token names. Empty
	// means the provider's default.
	Scope IdentityScope `json:"scope,omitempty"`
	// Audience is the audience of a token. Empty means the provider's
	// default, which IdentityProviderVault and IdentityProviderOIDC lack.
	Audience string `json:"audience,omitempty"`
}

// AWSIdentity is an IAM role to assume.
type AWSIdentity struct {
	RoleARN string `json:"roleArn"`
	Region  string `json:"region,omitempty"`
}

// GCPIdentity is a provider of a Google Cloud workload identity pool.
type GCPIdentity struct {
	// PoolProvider is the provider's resource name, with the number of its
	// project: projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>.
	PoolProvider string `json:"poolProvider"`
	// ServiceAccount is the email of the service account to impersonate, or
	// empty to use the pool's principal itself.
	ServiceAccount string `json:"serviceAccount,omitempty"`
	// Project is the project that tools work in.
	Project string `json:"project,omitempty"`
}

// AzureIdentity is an app registration or a managed identity of Microsoft
// Entra ID.
type AzureIdentity struct {
	// TenantID is the tenant's ID or one of its domain names.
	TenantID string `json:"tenantId"`
	ClientID string `json:"clientId"`
	// AuthorityHost is the HTTPS URL of a national cloud's sign-in
	// endpoint, or empty for the public cloud's.
	AuthorityHost string `json:"authorityHost,omitempty"`
}

// VaultIdentity is a role of a Vault JWT auth method.
type VaultIdentity struct {
	// Address is the server's HTTPS URL.
	Address string `json:"address"`
	Role    string `json:"role"`
	// Mount is the path of the auth method. Empty means
	// DefaultVaultIdentityMount.
	Mount string `json:"mount,omitempty"`
	// Namespace is the Vault namespace of the auth method, or empty.
	Namespace string `json:"namespace,omitempty"`
	// CACert is the path of the CA certificate file that signed the
	// server's certificate, or empty for the host's own CAs.
	CACert string `json:"caCert,omitempty"`
}

// IdentityProvider is who accepts the tokens of a workload identity.
type IdentityProvider string

const (
	IdentityProviderAWS   IdentityProvider = "aws"
	IdentityProviderGCP   IdentityProvider = "gcp"
	IdentityProviderAzure IdentityProvider = "azure"
	IdentityProviderVault IdentityProvider = "vault"
	// IdentityProviderOIDC is any other relying party of OpenID Connect
	// tokens.
	IdentityProviderOIDC IdentityProvider = "oidc"
)

// IdentityScope is how much of the server the subject of a token names. The
// subject of each scope is a prefix of the next one's.
type IdentityScope string

const (
	IdentityScopeServer    IdentityScope = "server"
	IdentityScopeNamespace IdentityScope = "namespace"
	IdentityScopeDAG       IdentityScope = "dag"
)

// DefaultVaultIdentityMount is the path at which Vault mounts the JWT auth
// method unless told otherwise.
const DefaultVaultIdentityMount = "jwt"

const (
	awsIdentityAudience       = "sts.amazonaws.com"
	azureIdentityAudience     = "api://AzureADTokenExchange"
	gcpIdentityAudiencePrefix = "https://iam.googleapis.com/"
)

// tenantSegment and mountSegment are patterns of one segment of a URL path.
// Not every character is a dot, so no segment is ".." and leads to another
// path.
const (
	tenantSegment = `[A-Za-z0-9.-]*[A-Za-z0-9-][A-Za-z0-9.-]*`
	mountSegment  = `[A-Za-z0-9._-]*[A-Za-z0-9_-][A-Za-z0-9._-]*`
)

var (
	identityScopePattern     = regexp.MustCompile(`^(dag|namespace|server)$`)
	awsRoleARNPattern        = regexp.MustCompile(`^arn:aws[a-z0-9-]*:iam::[0-9]{12}:role/[!-~]+$`)
	awsRegionPattern         = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)+$`)
	gcpPoolProviderPattern   = regexp.MustCompile(`^projects/[0-9]+/locations/global/workloadIdentityPools/[a-z0-9-]+/providers/[a-z0-9-]+$`)
	gcpServiceAccountPattern = regexp.MustCompile(`^[a-z0-9.-]+@[a-z0-9.-]+\.gserviceaccount\.com$`)
	gcpProjectPattern        = regexp.MustCompile(`^([a-z0-9.-]+:)?[a-z0-9-]+$`)
	azureTenantPattern       = regexp.MustCompile(`^` + tenantSegment + `$`)
	azureClientPattern       = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	vaultMountPattern        = regexp.MustCompile(`^` + mountSegment + `(/` + mountSegment + `)*$`)
)

// IdentityProviders returns the providers of workload identities, in the
// order people are offered them.
func IdentityProviders() []IdentityProvider {
	return []IdentityProvider{
		IdentityProviderAWS, IdentityProviderGCP, IdentityProviderAzure, IdentityProviderVault, IdentityProviderOIDC,
	}
}

// NewIdentityTarget returns a target of provider whose settings are unset.
func NewIdentityTarget(provider IdentityProvider) *IdentityTarget {
	target := &IdentityTarget{Provider: provider}
	switch provider {
	case IdentityProviderAWS:
		target.AWS = &AWSIdentity{}
	case IdentityProviderGCP:
		target.GCP = &GCPIdentity{}
	case IdentityProviderAzure:
		target.Azure = &AzureIdentity{}
	case IdentityProviderVault:
		target.Vault = &VaultIdentity{}
	case IdentityProviderOIDC:
	}
	return target
}

// WithDefaults returns a copy of t whose empty scope, audience, and Vault
// mount hold the provider's defaults. The scope defaults to
// IdentityScopeDAG, and to IdentityScopeNamespace for Azure, which matches a
// subject exactly and takes few of them.
func (t IdentityTarget) WithDefaults() IdentityTarget {
	if t.Scope == "" {
		t.Scope = IdentityScopeDAG
		if t.Provider == IdentityProviderAzure {
			t.Scope = IdentityScopeNamespace
		}
	}
	if t.Audience == "" {
		t.Audience = t.defaultAudience()
	}
	if t.Vault != nil && t.Vault.Mount == "" {
		vault := *t.Vault
		vault.Mount = DefaultVaultIdentityMount
		t.Vault = &vault
	}
	return t
}

// Name returns the setting that tells a person which target t is: the role, the
// service account or else the pool provider, the application, the Vault role
// with its auth method, or the audience.
func (t IdentityTarget) Name() string {
	switch {
	case t.AWS != nil:
		return t.AWS.RoleARN
	case t.GCP != nil:
		return cmp.Or(t.GCP.ServiceAccount, t.GCP.PoolProvider)
	case t.Azure != nil:
		return t.Azure.TenantID + "/" + t.Azure.ClientID
	case t.Vault != nil:
		return t.Vault.Address + "/" + t.Vault.Mount + "/" + t.Vault.Role
	default:
		return t.Audience
	}
}

// defaultAudience returns the audience that the provider expects when its
// side of the trust sets none, or "" when the provider has no such default.
func (t IdentityTarget) defaultAudience() string {
	switch {
	case t.Provider == IdentityProviderAWS:
		return awsIdentityAudience
	case t.Provider == IdentityProviderAzure:
		return azureIdentityAudience
	case t.Provider == IdentityProviderGCP && t.GCP != nil:
		return gcpIdentityAudiencePrefix + t.GCP.PoolProvider
	default:
		return ""
	}
}

// Validate reports whether t is complete: it has the settings of its
// provider and of no other, each of them well-formed and literal, and an
// audience when the provider has no default. A setting that is missing or
// malformed fails with an *IdentitySettingError.
func (t IdentityTarget) Validate() error {
	if err := t.validateProvider(); err != nil {
		return err
	}
	for _, setting := range t.Settings() {
		if err := setting.validate(); err != nil {
			return err
		}
	}
	return nil
}

// IdentitySettingError says what is wrong with one setting of an
// IdentityTarget.
type IdentitySettingError struct {
	// Setting is the setting as the key identity spells it, such as role_arn.
	Setting string
	// Problem follows the setting's name in the error's text.
	Problem string
}

func (e *IdentitySettingError) Error() string { return e.Setting + " " + e.Problem }

// validateProvider reports whether t names a known provider and holds the
// settings of that provider alone.
func (t IdentityTarget) validateProvider() error {
	if !slices.Contains(IdentityProviders(), t.Provider) {
		return fmt.Errorf("unknown identity provider %q", t.Provider)
	}
	for _, held := range []struct {
		provider IdentityProvider
		set      bool
	}{
		{IdentityProviderAWS, t.AWS != nil},
		{IdentityProviderGCP, t.GCP != nil},
		{IdentityProviderAzure, t.Azure != nil},
		{IdentityProviderVault, t.Vault != nil},
	} {
		switch {
		case held.set && held.provider != t.Provider:
			return fmt.Errorf("the identity provider %s takes no settings of %s", t.Provider, held.provider)
		case !held.set && held.provider == t.Provider:
			return fmt.Errorf("the settings of %s are required", t.Provider)
		}
	}
	return nil
}

// IdentitySetting is one setting of an IdentityTarget.
type IdentitySetting struct {
	// Name is the setting as the key identity spells it, such as role_arn.
	Name string
	// Value is where the target holds the setting.
	Value *string
	// Required reports whether the setting has no default and must be set.
	Required bool
	// check reports whether a value that is set is well-formed, or is nil
	// when any text is.
	check func(value string) error
}

// Settings returns the settings that a target of t's provider has: those of
// the provider alone, which t must hold, then the audience and the scope.
func (t *IdentityTarget) Settings() []IdentitySetting {
	var settings []IdentitySetting
	switch t.Provider {
	case IdentityProviderAWS:
		settings = []IdentitySetting{
			{"role_arn", &t.AWS.RoleARN, true, matches(awsRoleARNPattern, "the ARN of an IAM role, such as arn:aws:iam::111122223333:role/deploy")},
			{"region", &t.AWS.Region, false, matches(awsRegionPattern, "an AWS region, such as us-east-1")},
		}
	case IdentityProviderGCP:
		settings = []IdentitySetting{
			{"pool_provider", &t.GCP.PoolProvider, true, matches(gcpPoolProviderPattern,
				"projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>, with the number of the project and not its ID")},
			{"service_account", &t.GCP.ServiceAccount, false, matches(gcpServiceAccountPattern, "the email of a service account")},
			{"project", &t.GCP.Project, false, matches(gcpProjectPattern, "the ID of a Google Cloud project")},
		}
	case IdentityProviderAzure:
		settings = []IdentitySetting{
			{"tenant_id", &t.Azure.TenantID, true, matches(azureTenantPattern, "the ID or a domain name of a tenant")},
			{"client_id", &t.Azure.ClientID, true, matches(azureClientPattern, "the ID of an application or managed identity, a UUID")},
			{"authority_host", &t.Azure.AuthorityHost, false, checkBaseURL},
		}
	case IdentityProviderVault:
		settings = []IdentitySetting{
			{"address", &t.Vault.Address, true, checkBaseURL},
			{"role", &t.Vault.Role, true, nil},
			{"mount", &t.Vault.Mount, false, matches(vaultMountPattern, "the path of a JWT auth method, such as jwt")},
			{"vault_namespace", &t.Vault.Namespace, false, nil},
			{"ca_cert", &t.Vault.CACert, false, nil},
		}
	case IdentityProviderOIDC:
	}
	noDefault := t.Provider == IdentityProviderVault || t.Provider == IdentityProviderOIDC
	return append(settings,
		IdentitySetting{"audience", &t.Audience, noDefault, nil},
		IdentitySetting{"scope", (*string)(&t.Scope), false, matches(identityScopePattern, "dag, namespace, or server")},
	)
}

func (s IdentitySetting) validate() error {
	switch {
	case *s.Value == "" && s.Required:
		return &IdentitySettingError{s.Name, "is required"}
	case *s.Value == "":
		return nil
	case cmnvalue.HasAnyReference(*s.Value):
		return &IdentitySettingError{s.Name, "must be a literal value, not a reference"}
	case strings.TrimSpace(*s.Value) != *s.Value, strings.ContainsFunc(*s.Value, unicode.IsControl):
		return &IdentitySettingError{s.Name, "must not start or end with a space or hold a control character"}
	case s.check == nil:
		return nil
	}
	if err := s.check(*s.Value); err != nil {
		return &IdentitySettingError{s.Name, err.Error()}
	}
	return nil
}

// matches returns a check that a value has the form of pattern, which want
// describes.
func matches(pattern *regexp.Regexp, want string) func(string) error {
	return func(value string) error {
		if !pattern.MatchString(value) {
			return fmt.Errorf("%q must be %s", value, want)
		}
		return nil
	}
}

// checkBaseURL reports whether value is an HTTPS URL that other paths can be
// appended to. The requests to it carry tokens, so plain HTTP is refused, also
// to a loopback address. A URL with a user name is refused without showing
// it, since a target is shown to everyone who can read the DAG.
func checkBaseURL(value string) error {
	u, err := url.Parse(value)
	if err == nil && u.User != nil {
		return errors.New("must not hold a user name or password")
	}
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.ContainsAny(value, "?#") {
		return errors.New("must be an absolute https URL without a query or fragment")
	}
	return nil
}
