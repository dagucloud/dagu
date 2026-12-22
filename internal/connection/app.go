// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"fmt"
	"time"
)

// App is an OAuth client registration that several connections share, or,
// for ProviderModel, a shared key: one model API key that connections in
// several namespaces use.
type App struct {
	ID       string
	Name     string
	Provider Provider
	Kind     AppKind
	ClientID string
	// ClientSecret is empty for a public client.
	ClientSecret string
	ClientType   ClientType
	// CallbackURI is the localhost server callback, in full, that a web
	// client was registered with on a server without a public URL, or
	// empty.
	CallbackURI string
	// Agent records the admin's attestation that the client is set up for
	// use by an AI-powered agent.
	Agent bool
	// Endpoints is set only for ProviderOAuth2 and ProviderMCP.
	Endpoints *Endpoints
	// DisablePKCE turns PKCE off for a ProviderOAuth2 server that rejects
	// it. PKCE is on for every other app.
	DisablePKCE bool
	// AuthorizationParams is set only for ProviderOAuth2: the parameters
	// that its authorization requests send beyond those the connect flow
	// sets, such as access_type=offline. The device code and client
	// credentials grants send none of them.
	AuthorizationParams map[string]string
	// TokenAuth is how a ProviderOAuth2 or ProviderMCP client with a secret
	// sends it to the token and revoke endpoints. Empty means
	// TokenAuthBasic.
	TokenAuth TokenAuth
	// Model is set only for ProviderModel: the shared key's preset, what
	// may be shown of its endpoints, and its models URL. It has no allowed
	// models; each connection on the key sets its own.
	Model *ModelSettings
	// ModelCredential is set only for ProviderModel: the key with the base
	// URLs, auth forms, and models URL saved with it.
	ModelCredential *ModelCredential
	// Generation names the stored ModelCredential. The store increases it
	// with each change of the credential, so a rejection or a catalog read
	// of a replaced key changes nothing.
	Generation int64
	// SharedWithAll is set only for ProviderModel: the key is shared with
	// every namespace, also with each namespace created later.
	SharedWithAll bool

	Status       AppStatus
	StatusReason string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Endpoints are the URLs of a provider that Dagu does not know in advance.
type Endpoints struct {
	Authorize string
	Token     string
	Revoke    string
	Device    string
	// Issuer is the authorization server's issuer, which its metadata
	// named, or empty when no metadata was read. An authorization response
	// that names another issuer is refused (RFC 9207).
	Issuer string
	// IssuerInResponse reports that the authorization server names its
	// issuer in every authorization response, so one without it is
	// refused.
	IssuerInResponse bool
}

// Provider is the identity provider a client and its connections belong to.
type Provider string

const (
	ProviderGoogle Provider = "google"
	ProviderOAuth2 Provider = "oauth2"
	ProviderMCP    Provider = "mcp"
	// ProviderModel is a model API. A connection holds its own key, or uses
	// an app of the provider, a shared key.
	ProviderModel Provider = "model"
	// ProviderGitHub is a GitHub account that Dagu Cloud's GitHub App
	// reaches. Dagu Cloud holds its connections.
	ProviderGitHub Provider = "github"
	// ProviderAWS, ProviderGCP, ProviderAzure, ProviderVault, and
	// ProviderOIDC are targets that trust the tokens this server signs. An
	// identity connection names one and holds no credential.
	ProviderAWS   Provider = "aws"
	ProviderGCP   Provider = "gcp"
	ProviderAzure Provider = "azure"
	ProviderVault Provider = "vault"
	ProviderOIDC  Provider = "oidc"
)

// TokenAuth is how a client sends its secret to a token endpoint, named as
// RFC 7591's token_endpoint_auth_method names it.
type TokenAuth string

const (
	// TokenAuthBasic sends it with HTTP Basic, which RFC 6749 requires
	// every server to take.
	TokenAuthBasic TokenAuth = "client_secret_basic"
	// TokenAuthPost sends it in the form, for a server that takes nothing
	// else.
	TokenAuthPost TokenAuth = "client_secret_post"
)

// AppKind says who owns a client.
type AppKind string

const (
	// AppKindBYO is a client the user registered.
	AppKindBYO AppKind = "byo"
	// AppKindCIMD is this server's own Client ID Metadata Document.
	AppKindCIMD AppKind = "cimd"
	// AppKindDCR is a client Dagu registered through RFC 7591.
	AppKindDCR AppKind = "dcr"
	// AppKindHosted is reserved for a client Dagu owns. It is refused.
	AppKindHosted AppKind = "hosted"
)

// ClientType decides which grants and redirect modes a client supports.
type ClientType string

const (
	ClientTypeWeb     ClientType = "web"
	ClientTypeDesktop ClientType = "desktop"
	ClientTypePublic  ClientType = "public"
)

// AppStatus says whether the provider accepts a client.
type AppStatus string

const (
	AppStatusOK      AppStatus = "ok"
	AppStatusInvalid AppStatus = "invalid"
)

// Validate reports whether the app can be stored. A reserved kind fails
// with ErrReserved; any other invalid field fails with ErrInvalid.
func (a *App) Validate() error {
	if a.Name == "" {
		return invalidf("app name is required")
	}
	if err := validateProvider(a.Provider); err != nil {
		return err
	}
	if a.Provider.HoldsModelKey() {
		return a.validateSharedKey()
	}
	if a.Provider.WorkloadIdentity() {
		return invalidf("the provider %s takes no app", a.Provider)
	}
	if a.Model != nil || a.ModelCredential != nil || a.SharedWithAll {
		return invalidf("only a %s app holds a model key", ProviderModel)
	}
	switch a.Kind {
	case AppKindBYO, AppKindCIMD, AppKindDCR:
	case AppKindHosted:
		return fmt.Errorf("%w: app kind %q", ErrReserved, a.Kind)
	default:
		return invalidf("unknown app kind %q", a.Kind)
	}
	if a.ClientID == "" {
		return invalidf("client ID is required")
	}
	switch a.ClientType {
	case ClientTypeWeb, ClientTypeDesktop:
	case ClientTypePublic:
		if a.ClientSecret != "" {
			return invalidf("a public client has no secret")
		}
	default:
		return invalidf("unknown client type %q", a.ClientType)
	}
	if a.CallbackURI != "" {
		if a.ClientType != ClientTypeWeb {
			return invalidf("only a %s client has a callback URI", ClientTypeWeb)
		}
		if err := validateCallbackURI(a.CallbackURI); err != nil {
			return invalidf("callback URI %s: %v", a.CallbackURI, err)
		}
	}
	if a.Endpoints != nil && a.Provider != ProviderOAuth2 && a.Provider != ProviderMCP {
		return invalidf("endpoints are set only for %s and %s", ProviderOAuth2, ProviderMCP)
	}
	if a.DisablePKCE && a.Provider != ProviderOAuth2 {
		return invalidf("PKCE can be turned off only for %s", ProviderOAuth2)
	}
	if len(a.AuthorizationParams) > 0 && a.Provider != ProviderOAuth2 {
		return invalidf("authorization parameters are set only for %s", ProviderOAuth2)
	}
	if err := validateAuthorizationParams(a.AuthorizationParams); err != nil {
		return err
	}
	switch {
	case a.TokenAuth == "":
	case a.Provider != ProviderOAuth2 && a.Provider != ProviderMCP:
		return invalidf("the token endpoint auth method is set only for %s and %s", ProviderOAuth2, ProviderMCP)
	case a.TokenAuth != TokenAuthBasic && a.TokenAuth != TokenAuthPost:
		return invalidf("unknown token endpoint auth method %q", a.TokenAuth)
	}
	if a.Provider == ProviderOAuth2 || a.Provider == ProviderMCP {
		if a.Endpoints == nil || a.Endpoints.Token == "" {
			return invalidf("an %s app needs its token URL", a.Provider)
		}
		// An mcp connection signs in only with the authorization code grant.
		if a.Provider == ProviderMCP && a.Endpoints.Authorize == "" {
			return invalidf("an %s app needs its authorize URL", a.Provider)
		}
		if err := a.Endpoints.validate(); err != nil {
			return err
		}
	}
	switch a.Status {
	case AppStatusOK, AppStatusInvalid:
	default:
		return invalidf("unknown app status %q", a.Status)
	}
	return nil
}

// validateSharedKey reports whether a fits the provider model: a name that
// its connections take, a key with its endpoints, and none of the fields of
// an OAuth client.
func (a *App) validateSharedKey() error {
	if err := ValidateName(a.Name); err != nil {
		return invalidf("a shared key's connections take its name: %v", err)
	}
	switch {
	case a.Kind != "", a.ClientID != "", a.ClientSecret != "", a.ClientType != "", a.CallbackURI != "":
		return invalidf("a shared key has no kind, client ID, client secret, client type, or callback URI")
	case a.Agent, a.Endpoints != nil, a.DisablePKCE, len(a.AuthorizationParams) > 0, a.TokenAuth != "":
		return invalidf("a shared key has no agent flag, endpoints, PKCE setting, authorization parameters, or token auth")
	case a.Model == nil || a.ModelCredential == nil || a.ModelCredential.Key == "":
		return invalidf("a shared key needs its preset, protocols, and key")
	case len(a.Model.AllowedModels) > 0:
		return invalidf("a shared key has no allowed models; each of its connections sets its own")
	}
	if err := a.Model.validate(GrantAPIKey); err != nil {
		return err
	}
	switch a.Status {
	case AppStatusOK, AppStatusInvalid:
	default:
		return invalidf("unknown app status %q", a.Status)
	}
	return nil
}

// UsesBasicAuth reports whether a's client sends its secret to an oauth2
// or mcp server's token and revoke endpoints with HTTP Basic. A client without a
// secret, or one set to TokenAuthPost, sends its credentials in the form.
func (a *App) UsesBasicAuth() bool {
	return a.ClientSecret != "" && a.TokenAuth != TokenAuthPost
}

// TokenURL returns the token URL that a names, or "" for a provider whose
// endpoints Dagu knows.
func (a *App) TokenURL() string {
	if a.Endpoints == nil {
		return ""
	}
	return a.Endpoints.Token
}

func validateProvider(p Provider) error {
	if !p.Known() {
		return invalidf("unknown provider %q", p)
	}
	return nil
}
