// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/audit"
	authmodel "github.com/dagucloud/dagu/v3/internal/auth"
	cmnlogger "github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/license"
	authservice "github.com/dagucloud/dagu/v3/internal/service/auth"
	"github.com/dagucloud/dagu/v3/internal/service/trustedproxyprovision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memoryAuditStore struct {
	entries []*audit.Entry
}

func (s *memoryAuditStore) Append(_ context.Context, entry *audit.Entry) error {
	s.entries = append(s.entries, entry)
	return nil
}

func (s *memoryAuditStore) Query(_ context.Context, _ audit.QueryFilter) (*audit.QueryResult, error) {
	return &audit.QueryResult{Entries: s.entries, Total: len(s.entries)}, nil
}

type trustedProxyProvisionStub struct {
	user   *authmodel.User
	isNew  bool
	err    error
	calls  int
	groups []string
}

func (s *trustedProxyProvisionStub) ProcessLogin(_ context.Context, _ string, groups []string) (*authmodel.User, bool, error) {
	s.calls++
	s.groups = append([]string(nil), groups...)
	return s.user, s.isNew, s.err
}

type trustedProxyTokenStub struct {
	result *authservice.TokenResult
	err    error
}

func (s trustedProxyTokenStub) GenerateToken(*authmodel.User) (*authservice.TokenResult, error) {
	return s.result, s.err
}

type trustedProxyLicenseStub struct {
	enabled bool
}

func (s trustedProxyLicenseStub) IsFeatureEnabled(string) bool   { return s.enabled }
func (s trustedProxyLicenseStub) Plan() string                   { return "test" }
func (s trustedProxyLicenseStub) IsGracePeriod() bool            { return false }
func (s trustedProxyLicenseStub) IsCommunity() bool              { return !s.enabled }
func (s trustedProxyLicenseStub) Claims() *license.LicenseClaims { return nil }
func (s trustedProxyLicenseStub) WarningCode() string            { return "" }

func TestTrustedProxyLoginHandlerSuccess(t *testing.T) {
	var logOutput bytes.Buffer
	user := authmodel.NewUser("proxy-user", "", authmodel.RoleDeveloper)
	provision := &trustedProxyProvisionStub{user: user, isNew: true}
	cfg := trustedProxyTestConfig(provision)

	req := httptest.NewRequest(http.MethodGet, "/base/proxy-login", nil)
	req = req.WithContext(cmnlogger.WithLogger(req.Context(), cmnlogger.NewLogger(
		cmnlogger.WithWriter(&logOutput),
		cmnlogger.WithQuiet(),
	)))
	req.Header.Set("X-Proxy-User", "stable-id")
	req.Header.Set("X-Proxy-Groups", "team-a,team-b")
	resp := httptest.NewRecorder()
	TrustedProxyLoginHandler(cfg).ServeHTTP(resp, req)

	assert.Equal(t, http.StatusFound, resp.Code)
	assert.Equal(t, "/base/login?welcome=true#token=token%2Bvalue", resp.Header().Get("Location"))
	assert.Equal(t, []string{"team-a", "team-b"}, provision.groups)
	assert.NotContains(t, logOutput.String(), "stable-id")
	assert.NotContains(t, logOutput.String(), "team-a")
	assert.NotContains(t, logOutput.String(), "team-b")
	assert.NotContains(t, logOutput.String(), "token+value")
	assert.Empty(t, resp.Body.String())
	assertTrustedProxyResponseHeaders(t, resp)
}

func TestTrustedProxyLoginHandlerFailures(t *testing.T) {
	tests := []struct {
		name          string
		method        string
		target        string
		body          string
		chunked       bool
		configure     func(*TrustedProxyLoginConfig, *trustedProxyProvisionStub)
		addIdentity   bool
		duplicateUser bool
		wantStatus    int
		wantBody      string
		wantLocation  string
		wantCalls     int
	}{
		{name: "disabled", method: http.MethodGet, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) { cfg.Enabled = false }, wantStatus: http.StatusNotFound, wantBody: "not found\n"},
		{name: "method", method: http.MethodPost, wantStatus: http.StatusMethodNotAllowed, wantBody: "method not allowed\n"},
		{name: "query", method: http.MethodGet, target: "?redirect=/other", wantStatus: http.StatusBadRequest, wantBody: "invalid request\n"},
		{name: "body", method: http.MethodGet, body: "unexpected", wantStatus: http.StatusBadRequest, wantBody: "invalid request\n"},
		{name: "chunked body", method: http.MethodGet, chunked: true, wantStatus: http.StatusBadRequest, wantBody: "invalid request\n"},
		{name: "untrusted source", method: http.MethodGet, addIdentity: true, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.TrustedSource = func(*http.Request) bool { return false }
		}, wantStatus: http.StatusForbidden, wantBody: "access denied\n"},
		{name: "no trusted source check", method: http.MethodGet, addIdentity: true, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.TrustedSource = nil
		}, wantStatus: http.StatusForbidden, wantBody: "access denied\n"},
		{name: "license", method: http.MethodGet, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.LicenseChecker = trustedProxyLicenseStub{}
		}, wantStatus: http.StatusForbidden, wantBody: "access denied\n"},
		{name: "setup", method: http.MethodGet, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.InitialSetupComplete = func(context.Context) (bool, error) { return false, nil }
		}, wantStatus: http.StatusFound, wantLocation: "/base/setup"},
		{name: "setup before license", method: http.MethodGet, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.InitialSetupComplete = func(context.Context) (bool, error) { return false, nil }
			cfg.LicenseChecker = trustedProxyLicenseStub{}
		}, wantStatus: http.StatusFound, wantLocation: "/base/setup"},
		{name: "setup check error", method: http.MethodGet, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.InitialSetupComplete = func(context.Context) (bool, error) { return false, errors.New("store unavailable") }
		}, wantStatus: http.StatusInternalServerError, wantBody: "authentication failed\n"},
		{name: "missing user", method: http.MethodGet, wantStatus: http.StatusUnauthorized, wantBody: "proxy identity unavailable\n"},
		{name: "missing required groups", method: http.MethodGet, addIdentity: true, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) { cfg.GroupsRequired = true }, wantStatus: http.StatusUnauthorized, wantBody: "proxy identity unavailable\n"},
		{name: "duplicate user", method: http.MethodGet, addIdentity: true, duplicateUser: true, wantStatus: http.StatusBadRequest, wantBody: "invalid proxy identity\n"},
		{name: "signup disabled", method: http.MethodGet, addIdentity: true, configure: provisionError(trustedproxyprovision.ErrAutoSignupDisabled), wantStatus: http.StatusForbidden, wantBody: "access denied\n", wantCalls: 1},
		{name: "mapping denied", method: http.MethodGet, addIdentity: true, configure: provisionError(trustedproxyprovision.ErrAuthorizationMapping), wantStatus: http.StatusForbidden, wantBody: "access denied\n", wantCalls: 1},
		{name: "disabled user", method: http.MethodGet, addIdentity: true, configure: provisionError(authservice.ErrUserDisabled), wantStatus: http.StatusForbidden, wantBody: "access denied\n", wantCalls: 1},
		{name: "provision error", method: http.MethodGet, addIdentity: true, configure: provisionError(errors.New("store unavailable")), wantStatus: http.StatusInternalServerError, wantBody: "authentication failed\n", wantCalls: 1},
		{name: "missing provisioned user", method: http.MethodGet, addIdentity: true, configure: func(_ *TrustedProxyLoginConfig, provision *trustedProxyProvisionStub) {
			provision.user = nil
		}, wantStatus: http.StatusInternalServerError, wantBody: "authentication failed\n", wantCalls: 1},
		{name: "setup race", method: http.MethodGet, addIdentity: true, configure: provisionError(trustedproxyprovision.ErrInitialSetupRequired), wantStatus: http.StatusFound, wantLocation: "/base/setup", wantCalls: 1},
		{name: "token error", method: http.MethodGet, addIdentity: true, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.AuthService = trustedProxyTokenStub{err: errors.New("signing failed")}
		}, wantStatus: http.StatusInternalServerError, wantBody: "authentication failed\n", wantCalls: 1},
		{name: "missing token result", method: http.MethodGet, addIdentity: true, configure: func(cfg *TrustedProxyLoginConfig, _ *trustedProxyProvisionStub) {
			cfg.AuthService = trustedProxyTokenStub{}
		}, wantStatus: http.StatusInternalServerError, wantBody: "authentication failed\n", wantCalls: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provision := &trustedProxyProvisionStub{user: authmodel.NewUser("proxy-user", "", authmodel.RoleViewer)}
			cfg := trustedProxyTestConfig(provision)
			if tt.configure != nil {
				tt.configure(cfg, provision)
			}
			target := "/base/proxy-login" + tt.target
			var body *strings.Reader
			if tt.body != "" {
				body = strings.NewReader(tt.body)
			} else {
				body = strings.NewReader("")
			}
			req := httptest.NewRequest(tt.method, target, body)
			if tt.addIdentity {
				req.Header.Add("X-Proxy-User", "stable-id")
			}
			if tt.chunked {
				req.ContentLength = -1
				req.TransferEncoding = []string{"chunked"}
			}
			if tt.duplicateUser {
				req.Header.Add("X-Proxy-User", "other-id")
			}
			resp := httptest.NewRecorder()
			TrustedProxyLoginHandler(cfg).ServeHTTP(resp, req)

			assert.Equal(t, tt.wantStatus, resp.Code)
			if tt.wantBody != "" {
				assert.Equal(t, tt.wantBody, resp.Body.String())
			}
			assert.Equal(t, tt.wantLocation, resp.Header().Get("Location"))
			if tt.wantStatus == http.StatusMethodNotAllowed {
				assert.Equal(t, http.MethodGet, resp.Header().Get("Allow"))
			}
			assert.Equal(t, tt.wantCalls, provision.calls)
			assertTrustedProxyResponseHeaders(t, resp)
		})
	}
}

func trustedProxyTestConfig(provision TrustedProxyProvisioner) *TrustedProxyLoginConfig {
	return &TrustedProxyLoginConfig{
		Enabled:        true,
		UserHeader:     "X-Proxy-User",
		GroupsHeader:   "X-Proxy-Groups",
		GroupsRequired: false,
		Provision:      provision,
		AuthService: trustedProxyTokenStub{result: &authservice.TokenResult{
			Token:     "token+value",
			ExpiresAt: time.Now().Add(time.Hour),
		}},
		InitialSetupComplete: func(context.Context) (bool, error) { return true, nil },
		TrustedSource:        func(*http.Request) bool { return true },
		LoginBasePath:        "/base",
	}
}

func provisionError(err error) func(*TrustedProxyLoginConfig, *trustedProxyProvisionStub) {
	return func(_ *TrustedProxyLoginConfig, provision *trustedProxyProvisionStub) {
		provision.err = err
	}
}

func assertTrustedProxyResponseHeaders(t *testing.T, resp *httptest.ResponseRecorder) {
	t.Helper()
	assert.Equal(t, "no-store", resp.Header().Get("Cache-Control"))
	assert.Equal(t, "no-cache", resp.Header().Get("Pragma"))
	assert.Equal(t, "no-referrer", resp.Header().Get("Referrer-Policy"))
}

func TestTrustedProxyLoginHandlerAudit(t *testing.T) {
	t.Run("success writes login entry", func(t *testing.T) {
		store := &memoryAuditStore{}
		user := authmodel.NewUser("proxy-alice", "", authmodel.RoleDeveloper)
		cfg := trustedProxyTestConfig(&trustedProxyProvisionStub{user: user, isNew: true})
		cfg.AuditService = audit.New(store)

		req := httptest.NewRequest(http.MethodGet, "/base/proxy-login", nil)
		req = req.WithContext(authmodel.WithClientIP(req.Context(), "198.51.100.10"))
		req.Header.Set("X-Proxy-User", "stable-id")
		resp := httptest.NewRecorder()
		TrustedProxyLoginHandler(cfg).ServeHTTP(resp, req)

		require.Equal(t, http.StatusFound, resp.Code)
		require.Len(t, store.entries, 1)
		entry := store.entries[0]
		assert.Equal(t, audit.CategoryUser, entry.Category)
		assert.Equal(t, "login", entry.Action)
		assert.Equal(t, user.ID, entry.UserID)
		assert.Equal(t, "proxy-alice", entry.Username)
		assert.Equal(t, "none", entry.CredentialType)
		assert.Equal(t, "198.51.100.10", entry.IPAddress)
		assert.Contains(t, entry.Details, `"trusted_proxy"`)
		assert.Contains(t, entry.Details, `"new_user":true`)
	})

	t.Run("failure writes login_failed entry", func(t *testing.T) {
		store := &memoryAuditStore{}
		cfg := trustedProxyTestConfig(&trustedProxyProvisionStub{err: trustedproxyprovision.ErrAutoSignupDisabled})
		cfg.AuditService = audit.New(store)

		req := httptest.NewRequest(http.MethodGet, "/base/proxy-login", nil)
		req = req.WithContext(authmodel.WithClientIP(req.Context(), "198.51.100.11"))
		req.Header.Set("X-Proxy-User", "blocked-user")
		resp := httptest.NewRecorder()
		TrustedProxyLoginHandler(cfg).ServeHTTP(resp, req)

		require.Equal(t, http.StatusForbidden, resp.Code)
		require.Len(t, store.entries, 1)
		entry := store.entries[0]
		assert.Equal(t, audit.CategoryUser, entry.Category)
		assert.Equal(t, "login_failed", entry.Action)
		assert.Equal(t, "failed", entry.Result)
		assert.Equal(t, "blocked-user", entry.Username)
		assert.Equal(t, "198.51.100.11", entry.IPAddress)
		assert.Contains(t, entry.Details, `"auto_signup_disabled"`)
	})

	t.Run("setup check failure writes login_failed entry", func(t *testing.T) {
		tests := []struct {
			name  string
			check func(context.Context) (bool, error)
		}{
			{name: "check error", check: func(context.Context) (bool, error) {
				return false, errors.New("store unavailable")
			}},
			{name: "check not configured"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				store := &memoryAuditStore{}
				cfg := trustedProxyTestConfig(&trustedProxyProvisionStub{})
				cfg.AuditService = audit.New(store)
				cfg.InitialSetupComplete = tt.check

				req := httptest.NewRequest(http.MethodGet, "/base/proxy-login", nil)
				resp := httptest.NewRecorder()
				TrustedProxyLoginHandler(cfg).ServeHTTP(resp, req)

				require.Equal(t, http.StatusInternalServerError, resp.Code)
				require.Len(t, store.entries, 1)
				assert.Equal(t, "login_failed", store.entries[0].Action)
				assert.JSONEq(t, `{"method":"trusted_proxy","reason":"setup_check_failed"}`, store.entries[0].Details)
			})
		}
	})

	t.Run("unlicensed audit writes no entry", func(t *testing.T) {
		store := &memoryAuditStore{}
		user := authmodel.NewUser("proxy-alice", "", authmodel.RoleDeveloper)
		cfg := trustedProxyTestConfig(&trustedProxyProvisionStub{user: user})
		cfg.AuditService = audit.New(store)
		cfg.LicenseChecker = auditDisabledChecker{}

		req := httptest.NewRequest(http.MethodGet, "/base/proxy-login", nil)
		req.Header.Set("X-Proxy-User", "stable-id")
		resp := httptest.NewRecorder()
		TrustedProxyLoginHandler(cfg).ServeHTTP(resp, req)

		require.Equal(t, http.StatusFound, resp.Code)
		assert.Empty(t, store.entries)
	})
}

type auditDisabledChecker struct{}

func (auditDisabledChecker) IsFeatureEnabled(feature string) bool {
	return feature != license.FeatureAudit
}
func (auditDisabledChecker) Plan() string                   { return "test" }
func (auditDisabledChecker) IsGracePeriod() bool            { return false }
func (auditDisabledChecker) IsCommunity() bool              { return false }
func (auditDisabledChecker) Claims() *license.LicenseClaims { return nil }
func (auditDisabledChecker) WarningCode() string            { return "" }
