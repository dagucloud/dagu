// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	oidc "github.com/coreos/go-oidc"
	"github.com/dagucloud/dagu/v2/internal/service/oidcprovision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestBuiltinOIDCHandlersRequireInitialSetup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    string
		handler func(*BuiltinOIDCConfig) http.HandlerFunc
	}{
		{name: "login", path: "/dagu/oidc-login", handler: BuiltinOIDCLoginHandler},
		{name: "callback", path: "/dagu/oidc-callback", handler: BuiltinOIDCCallbackHandler},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &BuiltinOIDCConfig{
				LoginBasePath: "/dagu",
				InitialSetupComplete: func(context.Context) (bool, error) {
					return false, nil
				},
			}
			recorder := httptest.NewRecorder()

			tt.handler(cfg).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tt.path, nil))

			assert.Equal(t, http.StatusFound, recorder.Code)
			assert.Equal(t, "/dagu/setup", recorder.Header().Get("Location"))
		})
	}
}

func TestBuiltinOIDCLoginHandlerFailsClosedWhenSetupCheckFails(t *testing.T) {
	t.Parallel()

	cfg := &BuiltinOIDCConfig{
		LoginBasePath: "/dagu",
		InitialSetupComplete: func(context.Context) (bool, error) {
			return false, errors.New("storage unavailable")
		},
	}
	recorder := httptest.NewRecorder()

	BuiltinOIDCLoginHandler(cfg).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, "/dagu/oidc-login", nil),
	)

	assert.Equal(t, http.StatusFound, recorder.Code)
	assert.Equal(t, "/dagu/setup", recorder.Header().Get("Location"))
}

func TestBuiltinOIDCLoginHandlerAllowsCompletedSetup(t *testing.T) {
	t.Parallel()

	cfg := &BuiltinOIDCConfig{
		OAuth2Config: &oauth2.Config{
			Endpoint: oauth2.Endpoint{AuthURL: "https://idp.example.com/authorize"},
		},
		LoginBasePath: "/dagu",
		InitialSetupComplete: func(context.Context) (bool, error) {
			return true, nil
		},
	}
	recorder := httptest.NewRecorder()

	BuiltinOIDCLoginHandler(cfg).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, "/dagu/oidc-login", nil),
	)

	assert.Equal(t, http.StatusFound, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Location"), "https://idp.example.com/authorize?")
}

func TestBuiltinOIDCCallbackHandlerAllowsCompletedSetup(t *testing.T) {
	t.Parallel()

	cfg := &BuiltinOIDCConfig{
		LoginBasePath: "/dagu",
		InitialSetupComplete: func(context.Context) (bool, error) {
			return true, nil
		},
	}
	recorder := httptest.NewRecorder()

	BuiltinOIDCCallbackHandler(cfg).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback", nil),
	)

	assert.Equal(t, http.StatusFound, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Location"), "/dagu/login?error=Authentication+failed")
}

// staticOIDCKeySet accepts any signature and returns a fixed payload, so a test
// can issue ID tokens without a signing key.
type staticOIDCKeySet struct {
	payload []byte
}

func (s staticOIDCKeySet) VerifySignature(context.Context, string) ([]byte, error) {
	return s.payload, nil
}

// An empty cookie must not match a missing state parameter or a missing nonce
// claim. The fake provider issues an ID token without a nonce claim.
func TestBuiltinOIDCCallbackHandlerRejectsEmptyCookies(t *testing.T) {
	t.Parallel()

	const clientID = "c1"
	var issuerURL, rawIDToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":         issuerURL,
				"token_endpoint": issuerURL + "/token",
			})
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-token",
				"token_type":   "Bearer",
				"id_token":     rawIDToken,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	issuerURL = srv.URL

	payload, err := json.Marshal(map[string]any{
		"iss": issuerURL,
		"sub": "u1",
		"aud": clientID,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	require.NoError(t, err)
	rawIDToken = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + ".sig"

	provider, err := oidc.NewProvider(t.Context(), issuerURL)
	require.NoError(t, err)
	cfg := &BuiltinOIDCConfig{
		Provider:      provider,
		Verifier:      oidc.NewVerifier(issuerURL, staticOIDCKeySet{payload: payload}, &oidc.Config{ClientID: clientID}),
		OAuth2Config:  &oauth2.Config{ClientID: clientID, Endpoint: provider.Endpoint()},
		Provision:     &oidcprovision.Service{},
		LoginBasePath: "/dagu",
		InitialSetupComplete: func(context.Context) (bool, error) {
			return true, nil
		},
	}

	tests := []struct {
		name    string
		query   string
		cookies []*http.Cookie
		wantErr string
	}{
		{
			name:    "State",
			query:   "code=attacker-code",
			cookies: []*http.Cookie{{Name: cookieState, Value: ""}},
			wantErr: "Authentication failed: state not found",
		},
		{
			name:    "Nonce",
			query:   "code=code&state=state",
			cookies: []*http.Cookie{{Name: cookieState, Value: "state"}, {Name: cookieNonce, Value: ""}},
			wantErr: "Authentication failed: nonce not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?"+tt.query, nil)
			for _, c := range tt.cookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()

			BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

			assert.Equal(t, http.StatusFound, rec.Code)
			assert.Equal(t, "/dagu/login?error="+url.QueryEscape(tt.wantErr), rec.Header().Get("Location"))
		})
	}
}
