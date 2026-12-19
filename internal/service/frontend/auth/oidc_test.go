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
	"sync/atomic"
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

type staticOIDCKeySet struct {
	payload []byte
}

func (s staticOIDCKeySet) VerifySignature(_ context.Context, _ string) ([]byte, error) {
	return s.payload, nil
}

func TestOIDCEmptyCookies(t *testing.T) {
	t.Parallel()

	t.Run("EmptyStateCookie", func(t *testing.T) {
		t.Parallel()

		var tokenCalled atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			tokenCalled.Store(true)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)

		cfg := &BuiltinOIDCConfig{
			OAuth2Config: &oauth2.Config{
				ClientID: "c1",
				Endpoint: oauth2.Endpoint{TokenURL: srv.URL + "/token"},
			},
			LoginBasePath: "/dagu",
			InitialSetupComplete: func(context.Context) (bool, error) {
				return true, nil
			},
		}
		req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?code=attacker-code", nil)
		req.AddCookie(&http.Cookie{Name: cookieState, Value: ""})
		rec := httptest.NewRecorder()

		BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

		assert.False(t, tokenCalled.Load())
		assert.Equal(t, http.StatusFound, rec.Code)
		assert.Contains(t, rec.Header().Get("Location"), "state+not+found")
	})

	t.Run("EmptyNonceCookie", func(t *testing.T) {
		t.Parallel()

		var userInfoCalled atomic.Bool
		var issuerURL string
		var idTokenRaw string
		var payloadBytes []byte

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"issuer":                 issuerURL,
					"authorization_endpoint": issuerURL + "/auth",
					"token_endpoint":         issuerURL + "/token",
					"jwks_uri":               issuerURL + "/jwks",
					"userinfo_endpoint":      issuerURL + "/userinfo",
				})
			case "/token":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "acc-token",
					"token_type":   "Bearer",
					"id_token":     idTokenRaw,
				})
			case "/userinfo":
				userInfoCalled.Store(true)
				_ = json.NewEncoder(w).Encode(map[string]any{"sub": "u1"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		issuerURL = srv.URL

		var err error
		payloadBytes, err = json.Marshal(map[string]any{
			"iss": issuerURL,
			"sub": "u1",
			"aud": "c1",
			"exp": time.Now().Add(time.Hour).Unix(),
		})
		require.NoError(t, err)
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
		payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
		idTokenRaw = header + "." + payload + ".sig"

		provider, err := oidc.NewProvider(context.Background(), issuerURL)
		require.NoError(t, err)
		verifier := oidc.NewVerifier(issuerURL, staticOIDCKeySet{payload: payloadBytes}, &oidc.Config{ClientID: "c1"})

		cfg := &BuiltinOIDCConfig{
			Provider: provider,
			Verifier: verifier,
			OAuth2Config: &oauth2.Config{
				ClientID: "c1",
				Endpoint: provider.Endpoint(),
			},
			Provision:     &oidcprovision.Service{},
			LoginBasePath: "/dagu",
			InitialSetupComplete: func(context.Context) (bool, error) {
				return true, nil
			},
		}
		req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?code=ok&state=valid", nil)
		req.AddCookie(&http.Cookie{Name: cookieState, Value: "valid"})
		req.AddCookie(&http.Cookie{Name: cookieNonce, Value: ""})
		rec := httptest.NewRecorder()

		BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

		assert.False(t, userInfoCalled.Load())
		assert.Equal(t, http.StatusFound, rec.Code)
		assert.Contains(t, rec.Header().Get("Location"), "nonce+not+found")
	})
}
