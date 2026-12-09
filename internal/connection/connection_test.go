// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

func TestValidateName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"gmail", "work-mail", "0", strings.Repeat("a", 63)} {
		assert.NoError(t, connection.ValidateName(name), name)
	}
	for _, name := range []string{"", "Gmail", "-mail", "work_mail", "a/b", "a.b", strings.Repeat("a", 64)} {
		assert.ErrorIs(t, connection.ValidateName(name), connection.ErrInvalid, name)
	}
}

func TestKeyValidate(t *testing.T) {
	t.Parallel()
	// The notification connection's project is empty.
	for _, project := range []string{"", "payments", "default", "all"} {
		assert.NoError(t, connection.Key{Project: project, Name: "mail"}.Validate(), project)
	}
	for _, project := range []string{secret.GlobalWorkspace, "../x", ".other", "a b"} {
		assert.ErrorIs(t, connection.Key{Project: project, Name: "mail"}.Validate(), connection.ErrInvalid, project)
	}
}

func TestConnectionValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(*connection.Connection)
		want   error
	}{
		{name: "Valid", modify: func(*connection.Connection) {}},
		{name: "CloudHolder", modify: func(c *connection.Connection) { c.Holder = connection.HolderCloud }, want: connection.ErrReserved},
		{name: "NoApp", modify: func(c *connection.Connection) { c.App = "" }, want: connection.ErrInvalid},
		{name: "UnknownGrant", modify: func(c *connection.Connection) { c.Grant = "implicit" }, want: connection.ErrInvalid},
		{name: "UnknownAccess", modify: func(c *connection.Connection) { c.Services[0].Access = "admin" }, want: connection.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn := &connection.Connection{
				Project:  "payments",
				Name:     "mail",
				Provider: connection.ProviderGoogle,
				App:      "app-1",
				Grant:    connection.GrantAuthorizationCode,
				Services: []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
				Holder:   connection.HolderLocal,
			}
			tt.modify(conn)
			err := conn.Validate()
			if tt.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

func TestAppValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(*connection.App)
		want   error
	}{
		{name: "Valid", modify: func(*connection.App) {}},
		{name: "HostedKind", modify: func(a *connection.App) { a.Kind = connection.AppKindHosted }, want: connection.ErrReserved},
		// A model connection holds its own key; an app of the provider would
		// be a shared key.
		{name: "ModelProvider", modify: func(a *connection.App) { a.Provider = connection.ProviderModel }, want: connection.ErrInvalid},
		{name: "PublicWithSecret", modify: func(a *connection.App) { a.ClientType = connection.ClientTypePublic }, want: connection.ErrInvalid},
		{
			name: "ServiceAccountWithoutKey",
			modify: func(a *connection.App) {
				a.ClientType, a.ClientSecret = connection.ClientTypeServiceAccount, ""
			},
			want: connection.ErrInvalid,
		},
		{name: "TenantOutsideMicrosoft", modify: func(a *connection.App) { a.Tenant = "common" }, want: connection.ErrInvalid},
		{name: "UnknownStatus", modify: func(a *connection.App) { a.Status = "" }, want: connection.ErrInvalid},
		{name: "LocalhostCallback", modify: func(a *connection.App) { a.CallbackURI = "http://localhost:8080/dagu/oauth/callback" }},
		{name: "LoopbackCallbackWithoutPort", modify: func(a *connection.App) { a.CallbackURI = "http://[::1]/oauth/callback" }},
		{name: "HTTPSCallback", modify: func(a *connection.App) { a.CallbackURI = "https://localhost:8443/oauth/callback" }, want: connection.ErrInvalid},
		{name: "RemoteCallback", modify: func(a *connection.App) { a.CallbackURI = "http://dagu.example.com/oauth/callback" }, want: connection.ErrInvalid},
		{name: "CallbackWithQuery", modify: func(a *connection.App) { a.CallbackURI = "http://127.0.0.1:8080/oauth/callback?x=1" }, want: connection.ErrInvalid},
		{
			name: "DesktopClientCallback",
			modify: func(a *connection.App) {
				a.ClientType, a.CallbackURI = connection.ClientTypeDesktop, "http://localhost:8080/oauth/callback"
			},
			want: connection.ErrInvalid,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			app := &connection.App{
				Name:         "Google",
				Provider:     connection.ProviderGoogle,
				Kind:         connection.AppKindBYO,
				ClientID:     "client-id",
				ClientSecret: "client-secret",
				ClientType:   connection.ClientTypeWeb,
				Status:       connection.AppStatusOK,
			}
			tt.modify(app)
			err := app.Validate()
			if tt.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

// A Google or Microsoft app uses its provider's token endpoint, Microsoft's
// for the app's tenant; an oauth2 app uses the one it names.
func TestTokenEndpoint(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		app  connection.App
		want string
	}{
		{name: "Google", app: connection.App{Provider: connection.ProviderGoogle}, want: "https://oauth2.googleapis.com/token"},
		{
			name: "MicrosoftTenant", app: connection.App{Provider: connection.ProviderMicrosoft, Tenant: "contoso.onmicrosoft.com"},
			want: "https://login.microsoftonline.com/contoso.onmicrosoft.com/oauth2/v2.0/token",
		},
		{name: "MicrosoftCommon", app: connection.App{Provider: connection.ProviderMicrosoft}, want: "https://login.microsoftonline.com/common/oauth2/v2.0/token"},
		{
			name: "OAuth2", app: connection.App{Provider: connection.ProviderOAuth2, Endpoints: &connection.Endpoints{Token: "https://auth.example.com/token"}},
			want: "https://auth.example.com/token",
		},
		{name: "OAuth2WithoutEndpoints", app: connection.App{Provider: connection.ProviderOAuth2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.app.TokenEndpoint())
		})
	}
}

// An oauth2 app's authorization parameters may not set what the connect
// flow sets or what guards the sign-in, in any case, nor name a
// credential, and are bounded. No other provider takes them. An oauth2
// request never sets resource, so the parameters may. A stored authorize
// URL is never refused for its query, which is checked only when it is
// set.
func TestAppAuthorizationParams(t *testing.T) {
	t.Parallel()
	many := make(map[string]string)
	for i := range 17 {
		many[strings.Repeat("p", i+1)] = "v"
	}
	tests := []struct {
		name      string
		provider  connection.Provider
		authorize string
		params    map[string]string
		wantErr   string
	}{
		{name: "Valid", params: map[string]string{"access_type": "offline", "audience": "https://api.example.com"}},
		{name: "State", params: map[string]string{"state": "x"}, wantErr: `authorization parameter "state" is one that Dagu sets`},
		{name: "RedirectURIUpperCase", params: map[string]string{"Redirect_URI": "https://evil.example"}, wantErr: `"Redirect_URI" is one that Dagu sets`},
		{name: "CodeChallenge", params: map[string]string{"code_challenge": "x"}, wantErr: "is one that Dagu sets"},
		{name: "RequestURI", params: map[string]string{"request_uri": "urn:x"}, wantErr: "is one that Dagu sets"},
		{name: "Resource", params: map[string]string{"resource": "https://api.example.com"}},
		{name: "ResponseMode", params: map[string]string{"response_mode": "form_post"}, wantErr: "is one that Dagu sets"},
		{name: "EmptyValue", params: map[string]string{"prompt": ""}, wantErr: "a value has 1 to 512 bytes"},
		{name: "LongValue", params: map[string]string{"prompt": strings.Repeat("v", 513)}, wantErr: "a value has 1 to 512 bytes"},
		{name: "NameWithSpace", params: map[string]string{"access type": "offline"}, wantErr: "a name has 1 to 64 bytes"},
		{name: "TooMany", params: many, wantErr: "at most 16 authorization parameters"},
		{name: "OtherProvider", provider: connection.ProviderMCP, params: map[string]string{"prompt": "consent"}, wantErr: "set only for oauth2"},
		{name: "APIKey", params: map[string]string{"api_key": "k"}, wantErr: `"api_key" names a credential`},
		{name: "AccessToken", params: map[string]string{"access_token": "t"}, wantErr: `"access_token" names a credential`},
		{name: "CamelCaseSecret", params: map[string]string{"clientSecret": "s"}, wantErr: `"clientSecret" names a credential`},
		{name: "StoredAuthorizeQuery", authorize: "https://auth.example.com/authorize?state=x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			app := &connection.App{
				Name: "server", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
				ClientID: "client-id", ClientType: connection.ClientTypeDesktop, Status: connection.AppStatusOK,
				Endpoints: &connection.Endpoints{
					Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token",
				},
				AuthorizationParams: tt.params,
			}
			if tt.provider != "" {
				app.Provider = tt.provider
			}
			if tt.authorize != "" {
				app.Endpoints.Authorize = tt.authorize
			}
			err := app.Validate()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, connection.ErrInvalid)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// An MCP server's URL is kept in the canonical form of RFC 8707, which
// names the resource in every token request, and must be HTTPS without a
// credential.
func TestCanonicalResource(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://MCP.Example.com/mcp":     "https://mcp.example.com/mcp",
		"https://mcp.example.com:443/mcp": "https://mcp.example.com/mcp",
		"https://mcp.example.com:8443/":   "https://mcp.example.com:8443",
		"https://[::1]:8443/mcp":          "https://[::1]:8443/mcp",
	} {
		got, err := connection.CanonicalResource(raw)
		if assert.NoError(t, err, raw) {
			assert.Equal(t, want, got, raw)
		}
	}
	for _, raw := range []string{
		"http://127.0.0.1:8080/mcp",
		"mcp.example.com/mcp",
		"https://mcp.example.com/mcp#tools",
		"https://user:pass@mcp.example.com/mcp",
		"https://mcp.example.com/mcp?api_key=secret",
	} {
		_, err := connection.CanonicalResource(raw)
		assert.ErrorIs(t, err, connection.ErrInvalid, raw)
	}
}
