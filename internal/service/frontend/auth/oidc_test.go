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
	"github.com/dagucloud/dagu/v3/internal/audit"
	authmodel "github.com/dagucloud/dagu/v3/internal/auth"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	persiststore "github.com/dagucloud/dagu/v3/internal/persis/store"
	authservice "github.com/dagucloud/dagu/v3/internal/service/auth"
	"github.com/dagucloud/dagu/v3/internal/service/oidcprovision"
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

func TestBuiltinOIDCCallbackHandlerAudit(t *testing.T) {
	t.Parallel()

	const clientID = "c1"
	var issuerURL, rawIDToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":            issuerURL,
				"token_endpoint":    issuerURL + "/token",
				"userinfo_endpoint": issuerURL + "/userinfo",
			})
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-token",
				"token_type":   "Bearer",
				"id_token":     rawIDToken,
			})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":   "oidc-sub-1",
				"email": "alice@example.com",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	issuerURL = srv.URL

	payload, err := json.Marshal(map[string]any{
		"iss":                issuerURL,
		"sub":                "oidc-sub-1",
		"aud":                clientID,
		"nonce":              "nonce-1",
		"email":              "alice@example.com",
		"preferred_username": "alice",
		"exp":                time.Now().Add(time.Hour).Unix(),
	})
	require.NoError(t, err)
	rawIDToken = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + ".sig"

	provider, err := oidc.NewProvider(t.Context(), issuerURL)
	require.NoError(t, err)

	newTestConfig := func(t *testing.T, autoSignup bool, users ...*authmodel.User) (*BuiltinOIDCConfig, *memoryAuditStore) {
		t.Helper()
		userStore, err := persiststore.NewUserStore(persisfile.NewCollection(t.TempDir()))
		require.NoError(t, err)
		for _, user := range users {
			require.NoError(t, userStore.Create(t.Context(), user))
		}
		provisionSvc, err := oidcprovision.New(userStore, oidcprovision.Config{
			Issuer:      issuerURL,
			AutoSignup:  autoSignup,
			DefaultRole: authmodel.RoleDeveloper,
			RoleMapping: oidcprovision.RoleMapperConfig{
				DefaultRole: authmodel.RoleDeveloper,
				Namespaces:  namespaceregistry.New(t.TempDir()),
			},
		})
		require.NoError(t, err)
		secret, err := authmodel.NewTokenSecretFromString("test-oidc-audit-secret")
		require.NoError(t, err)
		authSvc := authservice.New(userStore, authservice.Config{
			TokenSecret: secret,
			TokenTTL:    time.Hour,
		})
		auditStore := &memoryAuditStore{}
		cfg := &BuiltinOIDCConfig{
			Provider:      provider,
			Verifier:      oidc.NewVerifier(issuerURL, staticOIDCKeySet{payload: payload}, &oidc.Config{ClientID: clientID}),
			OAuth2Config:  &oauth2.Config{ClientID: clientID, Endpoint: provider.Endpoint()},
			Provision:     provisionSvc,
			AuthService:   authSvc,
			AuditService:  audit.New(auditStore),
			LoginBasePath: "/dagu",
			InitialSetupComplete: func(context.Context) (bool, error) {
				return true, nil
			},
		}
		return cfg, auditStore
	}

	t.Run("success writes login entry", func(t *testing.T) {
		cfg, auditStore := newTestConfig(t, true)
		req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?code=ok&state=state-1", nil)
		req = req.WithContext(authmodel.WithClientIP(req.Context(), "203.0.113.50"))
		req.AddCookie(&http.Cookie{Name: cookieState, Value: "state-1"})
		req.AddCookie(&http.Cookie{Name: cookieNonce, Value: "nonce-1"})
		rec := httptest.NewRecorder()

		BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

		require.Equal(t, http.StatusFound, rec.Code)
		assert.Contains(t, rec.Header().Get("Location"), "/dagu/login?welcome=true#token=")
		require.Len(t, auditStore.entries, 1)
		entry := auditStore.entries[0]
		assert.Equal(t, audit.CategoryUser, entry.Category)
		assert.Equal(t, "login", entry.Action)
		assert.NotEmpty(t, entry.UserID)
		assert.Equal(t, "alice", entry.Username)
		assert.Equal(t, "oidc", entry.CredentialType)
		assert.Equal(t, "203.0.113.50", entry.IPAddress)
		assert.Contains(t, entry.Details, `"new_user":true`)
	})

	t.Run("provisioning refusal writes login_failed entry with its reason", func(t *testing.T) {
		disabledUser := authmodel.NewUser("alice", "", authmodel.RoleDeveloper)
		disabledUser.AuthProvider = authmodel.AuthProviderOIDC
		disabledUser.OIDCIssuer = issuerURL
		disabledUser.OIDCSubject = "oidc-sub-1"
		disabledUser.IsDisabled = true

		tests := []struct {
			name       string
			autoSignup bool
			users      []*authmodel.User
			reason     string
		}{
			{name: "auto-signup disabled", reason: "auto_signup_disabled"},
			{name: "account disabled", autoSignup: true, users: []*authmodel.User{disabledUser}, reason: "account_disabled"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				cfg, auditStore := newTestConfig(t, tt.autoSignup, tt.users...)
				req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?code=ok&state=state-1", nil)
				req = req.WithContext(authmodel.WithClientIP(req.Context(), "203.0.113.51"))
				req.AddCookie(&http.Cookie{Name: cookieState, Value: "state-1"})
				req.AddCookie(&http.Cookie{Name: cookieNonce, Value: "nonce-1"})
				rec := httptest.NewRecorder()

				BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

				require.Equal(t, http.StatusFound, rec.Code)
				assert.Contains(t, rec.Header().Get("Location"), "/dagu/login?error=")
				require.Len(t, auditStore.entries, 1)
				entry := auditStore.entries[0]
				assert.Equal(t, audit.CategoryUser, entry.Category)
				assert.Equal(t, "login_failed", entry.Action)
				assert.Equal(t, "failed", entry.Result)
				assert.Equal(t, "alice", entry.Username)
				assert.Equal(t, "oidc", entry.CredentialType)
				assert.Equal(t, "203.0.113.51", entry.IPAddress)
				assert.JSONEq(t, `{"method":"oidc","reason":"`+tt.reason+`"}`, entry.Details)
			})
		}
	})

	t.Run("state mismatch writes login_failed entry", func(t *testing.T) {
		cfg, auditStore := newTestConfig(t, true)
		req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?code=ok&state=wrong", nil)
		req.AddCookie(&http.Cookie{Name: cookieState, Value: "state-1"})
		rec := httptest.NewRecorder()

		BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

		require.Equal(t, http.StatusFound, rec.Code)
		require.Len(t, auditStore.entries, 1)
		assert.Equal(t, "login_failed", auditStore.entries[0].Action)
		assert.Equal(t, "failed", auditStore.entries[0].Result)
		assert.Equal(t, "oidc", auditStore.entries[0].CredentialType)
		assert.Contains(t, auditStore.entries[0].Details, `"state_mismatch"`)
	})

	t.Run("setup check failure writes login_failed entry", func(t *testing.T) {
		tests := []struct {
			name  string
			check func(context.Context) (bool, error)
		}{
			{name: "check error", check: func(context.Context) (bool, error) {
				return false, errors.New("storage unavailable")
			}},
			{name: "check not configured"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				cfg, auditStore := newTestConfig(t, true)
				cfg.InitialSetupComplete = tt.check
				req := httptest.NewRequest(http.MethodGet, "/dagu/oidc-callback?code=ok&state=state-1", nil)
				rec := httptest.NewRecorder()

				BuiltinOIDCCallbackHandler(cfg).ServeHTTP(rec, req)

				require.Equal(t, http.StatusFound, rec.Code)
				assert.Equal(t, "/dagu/setup", rec.Header().Get("Location"))
				require.Len(t, auditStore.entries, 1)
				assert.Equal(t, "login_failed", auditStore.entries[0].Action)
				assert.Equal(t, "failed", auditStore.entries[0].Result)
				assert.Equal(t, "oidc", auditStore.entries[0].CredentialType)
				assert.JSONEq(t, `{"method":"oidc","reason":"setup_check_failed"}`, auditStore.entries[0].Details)
			})
		}
	})
}
