// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// Behind a proxy on the same host that appends X-Forwarded-For, the limit on
// failed sign-ins and the audit log take the address that the proxy
// appended. A forwarding header that the client sends itself gives it
// neither another bucket nor the exemption of loopback (#5197).
func TestClientBehindProxy(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			useBuiltinAuth(cfg)
			cfg.Server.Audit.Enabled = true
		}),
		test.WithServerOptions(frontend.WithLicenseManager(license.NewTestManager(license.FeatureAudit))),
	)
	token := adminToken(t, server)
	login := tcpURL(server) + "/api/v1/auth/login"
	// What the proxy forwards for the client at 203.0.113.7 that sent the
	// header before its address.
	forged := []http.Header{
		{"True-Client-Ip": {"127.0.0.1"}, "X-Forwarded-For": {"203.0.113.7"}},
		{"X-Real-Ip": {"127.0.0.1"}, "X-Forwarded-For": {"203.0.113.7"}},
		{"X-Forwarded-For": {"127.0.0.1, 203.0.113.7"}},
		{"X-Forwarded-For": {"198.51.100.66, 203.0.113.7"}},
		{"X-Forwarded-For": {"invalid, 203.0.113.7"}},
	}

	for _, header := range forged {
		resp := visit(t, http.DefaultClient, http.MethodPost, login, header, wrongPassword)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%v", header)
	}
	resp := visit(t, http.DefaultClient, http.MethodPost, login, forged[0], rightPassword)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "the limit of 203.0.113.7")
	resp = visit(t, http.DefaultClient, http.MethodPost, login, http.Header{"X-Forwarded-For": {"203.0.113.8"}}, rightPassword)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "another client signs in")

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=user&action=login_failed").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	require.Len(t, logs.Entries, len(forged))
	for _, entry := range logs.Entries {
		require.NotNil(t, entry.IpAddress)
		assert.Equal(t, "203.0.113.7", *entry.IpAddress)
	}
}

func TestTrustedProxyLoginWritesAuditEntries(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			useBuiltinAuth(cfg)
			cfg.Server.Audit.Enabled = true
			cfg.Server.IPAccess = config.IPAccessConfig{
				TrustedProxies: []string{"127.0.0.1/32"},
			}
			cfg.Server.Auth.Proxy = config.AuthTrustedProxy{
				Enabled:    true,
				AutoSignup: true,
				Source:     "corp-sso",
				Headers: config.TrustedProxyHeaders{
					User: "X-Proxy-User",
				},
				RoleMapping: config.TrustedProxyRoleMapping{
					DefaultRole: "viewer",
				},
			}
		}),
		test.WithServerOptions(frontend.WithLicenseManager(license.NewTestManager(license.FeatureAudit, license.FeatureSSO))),
	)
	token := adminToken(t, server)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	proxyURL := tcpURL(server) + "/proxy-login"

	// Missing proxy user header produces a failed login audit entry.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, proxyURL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// Valid proxy user header creates the user and logs a login audit entry.
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, proxyURL, nil)
	require.NoError(t, err)
	req.Header.Set("X-Proxy-User", "proxy-alice")
	req.Header.Set("X-Forwarded-For", "198.51.100.42")
	resp, err = client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusFound, resp.StatusCode)

	var failedLogs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=user&action=login_failed").
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &failedLogs)
	require.Len(t, failedLogs.Entries, 1)
	require.NotNil(t, failedLogs.Entries[0].Result)
	assert.Equal(t, "failed", *failedLogs.Entries[0].Result)

	var loginLogs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=user&action=login").
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &loginLogs)
	var proxyLogin *api.AuditEntry
	for i := range loginLogs.Entries {
		if loginLogs.Entries[i].Details != nil && strings.Contains(*loginLogs.Entries[i].Details, `"trusted_proxy"`) {
			proxyLogin = &loginLogs.Entries[i]
			break
		}
	}
	require.NotNil(t, proxyLogin, "expected login audit entry for trusted proxy login")
	assert.NotEmpty(t, proxyLogin.UserId)
	assert.NotEmpty(t, proxyLogin.Username)
	require.NotNil(t, proxyLogin.IpAddress)
	assert.Equal(t, "198.51.100.42", *proxyLogin.IpAddress)
}
