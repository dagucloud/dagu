// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// An import sends the refresh token from stdin with the app that --app
// names, and says to replace each oauth block with the connection. The
// token is never printed.
func TestConnectionImport(t *testing.T) {
	t.Parallel()
	const refreshToken = "imported-refresh-token"
	conn := testOAuth2Connection("ops-mail", api.ConnectionGrantAuthorizationCode, api.ConnectionStatusConnected)
	conn.Account = new("ops@example.com")
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /oauth-apps":                   api.OAuthAppListResponse{Apps: []api.OAuthApp{testOAuth2App()}},
		"POST /connections/ops-mail/import": api.ImportConnectionResponse{Connection: conn, Duplicates: []string{}},
	})
	c, out := testConnectionCLI(client, strings.NewReader(refreshToken+"\n"), nil)

	err := c.importConnection(context.Background(), importRequest{
		name: "ops-mail", appRef: "reports", scopes: []string{"openid", "mail"}, boundHosts: []string{"imap.example.com"},
		grant: api.ImportConnectionRequestGrantAuthorizationCode, tokenStdin: true,
	})
	require.NoError(t, err, out.String())
	var sent api.ImportConnectionRequest
	fake.body(t, "POST /connections/ops-mail/import", &sent)
	assert.Equal(t, "app-2", sent.App)
	assert.Equal(t, refreshToken, *sent.RefreshToken)
	assert.Equal(t, []string{"openid", "mail"}, sent.Scopes)
	assert.Equal(t, []string{"imap.example.com"}, sent.BoundHosts)
	assert.Contains(t, fake.sent(), "POST /connections/ops-mail/import?namespace=ops&project=ops")
	assert.Contains(t, out.String(), "signed in as ops@example.com")
	assert.Contains(t, out.String(), "Replace every oauth block that holds this refresh token with:\n  connection: ops-mail")
	assert.NotContains(t, out.String(), refreshToken)
}
