// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// A GitHub connection is held by Dagu Cloud: it names its account and a
// preset service, and leaves the client and grant to Dagu Cloud.
func TestGitHubConnectionValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(*connection.Connection)
	}{
		{name: "LocalHolder", modify: func(c *connection.Connection) { c.Holder = connection.HolderLocal }},
		{name: "NoAccount", modify: func(c *connection.Connection) { c.CloudAccount = "" }},
		{name: "App", modify: func(c *connection.Connection) { c.App = "app-1" }},
		{name: "Grant", modify: func(c *connection.Connection) { c.Grant = connection.GrantAuthorizationCode }},
		{name: "TokenExport", modify: func(c *connection.Connection) { c.AllowTokenExport = true }},
		{name: "NoService", modify: func(c *connection.Connection) { c.Services = nil }},
		{name: "UnknownService", modify: func(c *connection.Connection) { c.Services[0].Name = "issues" }},
		{name: "RepeatedService", modify: func(c *connection.Connection) {
			c.Services = append(c.Services, connection.Service{Name: "repos", Access: connection.AccessWrite})
		}},
	}
	valid := func() *connection.Connection {
		return &connection.Connection{
			Workspace:    "payments",
			Name:         "github-acme",
			Provider:     connection.ProviderGitHub,
			Holder:       connection.HolderCloud,
			CloudAccount: "42",
			Services:     []connection.Service{{Name: "repos", Access: connection.AccessRead}},
		}
	}
	require.NoError(t, valid().Validate())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn := valid()
			tt.modify(conn)
			assert.ErrorIs(t, conn.Validate(), connection.ErrInvalid)
		})
	}

	// Only a provider that Dagu Cloud holds takes a cloud account.
	google := &connection.Connection{
		Workspace: "payments", Name: "mail", Provider: connection.ProviderGoogle, App: "app-1",
		Grant: connection.GrantAuthorizationCode, Holder: connection.HolderLocal, CloudAccount: "42",
	}
	assert.ErrorIs(t, google.Validate(), connection.ErrInvalid)
}

func TestGitHubRepositoryOfURL(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://github.com/acme/dags":       "acme/dags",
		"https://github.com/acme/dags.git":   "acme/dags",
		"https://GitHub.com/Acme/Dags.git/":  "Acme/Dags",
		"https://github.com/acme/my.repo_v2": "acme/my.repo_v2",
	} {
		got, err := connection.GitHubRepositoryOfURL(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	for _, raw := range []string{
		"http://github.com/acme/dags",
		"https://gitlab.com/acme/dags",
		"https://user:token@github.com/acme/dags",
		"git@github.com:acme/dags.git",
		"https://github.com/acme",
		"https://github.com/acme/dags/tree/main",
		"https://github.com/acme/..",
	} {
		_, err := connection.GitHubRepositoryOfURL(raw)
		assert.ErrorIs(t, err, connection.ErrInvalid, raw)
	}
}
