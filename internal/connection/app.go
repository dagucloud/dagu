// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"fmt"
	"time"
)

// App is an OAuth client registration that several connections share.
type App struct {
	ID       string
	Name     string
	Provider Provider
	Kind     AppKind
	ClientID string
	// ClientSecret is empty for a public client. For a service account it
	// is the account's private key.
	ClientSecret string
	ClientType   ClientType
	// CallbackURI is the localhost server callback, in full, that a web
	// client was registered with on a server without a public URL, or
	// empty.
	CallbackURI string
	// Agent records the admin's attestation that the client is set up for
	// use by an AI-powered agent.
	Agent bool
	// Tenant is set only for ProviderMicrosoft: "common", "organizations",
	// or a tenant ID.
	Tenant string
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
	TokenAuth    TokenAuth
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
	ProviderGoogle    Provider = "google"
	ProviderMicrosoft Provider = "microsoft"
	ProviderOAuth2    Provider = "oauth2"
	ProviderMCP       Provider = "mcp"
	// ProviderModel is a model API. Its connections hold their own key and
	// have no app.
	ProviderModel Provider = "model"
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
	ClientTypeWeb            ClientType = "web"
	ClientTypeDesktop        ClientType = "desktop"
	ClientTypePublic         ClientType = "public"
	ClientTypeServiceAccount ClientType = "service_account"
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
		return invalidf("a %s app is a shared key, which is not supported yet", a.Provider)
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
	case ClientTypeServiceAccount:
		if a.ClientSecret == "" {
			return invalidf("a service account needs its key")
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
	if a.Tenant != "" && a.Provider != ProviderMicrosoft {
		return invalidf("a tenant is set only for %s", ProviderMicrosoft)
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
	if _, ok := providerTraits[p]; !ok {
		return invalidf("unknown provider %q", p)
	}
	return nil
}
