// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProfileEligibility(t *testing.T) {
	builtin := func(edit func(*config.Config)) *config.Config {
		cfg := &config.Config{Server: config.Server{Auth: config.Auth{Mode: config.AuthModeBuiltin}}}
		if edit != nil {
			edit(cfg)
		}
		return cfg
	}
	admin := &auth.User{Role: auth.RoleAdmin, PasswordHash: "hash"}
	viewer := &auth.User{Role: auth.RoleViewer, PasswordHash: "hash"}
	disabledAdmin := &auth.User{Role: auth.RoleAdmin, PasswordHash: "hash", IsDisabled: true}
	oidcAdmin := &auth.User{Role: auth.RoleAdmin, AuthProvider: auth.AuthProviderOIDC}

	tests := []struct {
		name  string
		cfg   *config.Config
		users []*auth.User
		want  desktopEligibility
	}{
		{
			name: "AdminYAML",
			cfg: builtin(func(c *config.Config) {
				c.Paths.ConfigFileUsed = "/home/alice/.config/dagu/config.yaml"
				c.Paths.AdminConfigFile = "/home/alice/.config/dagu/admin.yaml"
				c.Server.Headless = true
			}),
			want: desktopEligibility{Verdict: "none", Reason: "admin-yaml", Message: "This profile also reads the legacy /home/alice/.config/dagu/admin.yaml: move its settings into /home/alice/.config/dagu/config.yaml"},
		},
		{
			name: "Headless",
			cfg:  builtin(func(c *config.Config) { c.Server.Headless = true; c.Server.PublicURL = "https://dagu.example.com" }),
			want: desktopEligibility{Verdict: "none", Reason: "headless", Message: "This profile runs without the web UI (headless: true)"},
		},
		{
			name: "Distributed",
			cfg:  builtin(func(c *config.Config) { c.DefaultExecMode = config.ExecutionModeDistributed }),
			want: desktopEligibility{Verdict: "none", Reason: "distributed", Message: "This profile runs workflows on workers (default_execution_mode: distributed)"},
		},
		{
			name: "PublicURL",
			cfg:  builtin(func(c *config.Config) { c.Server.PublicURL = "https://dagu.example.com" }),
			want: desktopEligibility{Verdict: "none", Reason: "fixed-address", Message: "This profile is served at a fixed address (public_url)"},
		},
		{
			name: "OIDCClientURL",
			cfg:  builtin(func(c *config.Config) { c.Server.Auth.OIDC.ClientURL = "https://dagu.example.com" }),
			want: desktopEligibility{Verdict: "none", Reason: "fixed-address", Message: "This profile is served at a fixed address (auth.oidc.client_url)"},
		},
		{
			name: "TrustedProxies",
			cfg:  builtin(func(c *config.Config) { c.Server.IPAccess.TrustedProxies = []string{"10.0.0.0/8"} }),
			want: desktopEligibility{Verdict: "none", Reason: "trusted-proxies", Message: "This profile trusts proxy addresses (ip_access.trusted_proxies)"},
		},
		{
			name: "NoAuth",
			cfg:  &config.Config{Server: config.Server{Auth: config.Auth{Mode: config.AuthModeNone}}},
			want: desktopEligibility{Verdict: "none", Reason: "no-auth", Message: "This profile has no sign-in (auth.mode: none)"},
		},
		{
			name: "BasicAuth",
			cfg:  &config.Config{Server: config.Server{Auth: config.Auth{Mode: config.AuthModeBasic}}},
			want: desktopEligibility{Verdict: "browser", Reason: "basic-auth", Message: "This profile uses basic authentication, so it opens in the browser"},
		},
		{
			name: "Setup",
			cfg:  builtin(nil),
			want: desktopEligibility{Verdict: "window", Reason: "setup"},
		},
		{
			name:  "PasswordAdmin",
			cfg:   builtin(func(c *config.Config) { c.Server.Auth.Proxy.Enabled = true }),
			users: []*auth.User{viewer, admin},
			want:  desktopEligibility{Verdict: "window", Reason: "password-admin"},
		},
		{
			name:  "ProxyOnly",
			cfg:   builtin(func(c *config.Config) { c.Server.Auth.Proxy.Enabled = true }),
			users: []*auth.User{viewer, disabledAdmin},
			want:  desktopEligibility{Verdict: "none", Reason: "proxy-only", Message: "This profile signs in only through a trusted proxy"},
		},
		{
			name:  "NoPasswordAdmin",
			cfg:   builtin(nil),
			users: []*auth.User{viewer, disabledAdmin, oidcAdmin},
			want:  desktopEligibility{Verdict: "none", Reason: "no-password-admin", Message: "No administrator of this profile signs in with a password"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := profileEligibility(tt.cfg, func() ([]*auth.User, error) { return tt.users, nil })

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestProfileEligibilityReadsUsersLast shows that the users folder is read
// only when the verdict depends on it, and that a failed read is an error.
func TestProfileEligibilityReadsUsersLast(t *testing.T) {
	failing := func() ([]*auth.User, error) { return nil, errors.New("permission denied") }

	got, err := profileEligibility(&config.Config{Server: config.Server{Auth: config.Auth{Mode: config.AuthModeNone}}}, failing)
	require.NoError(t, err)
	assert.Equal(t, "no-auth", got.Reason)

	_, err = profileEligibility(&config.Config{Server: config.Server{Auth: config.Auth{Mode: config.AuthModeBuiltin}}}, failing)
	assert.ErrorContains(t, err, "permission denied")
}
