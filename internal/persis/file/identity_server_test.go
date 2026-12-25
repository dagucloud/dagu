// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// The license of the server alone decides whether its tokens have an issuer.
func TestIdentityServerIssuer(t *testing.T) {
	t.Parallel()

	newConfig := func(t *testing.T) *config.Config {
		return &config.Config{
			Paths:    config.PathsConfig{DataDir: t.TempDir()},
			Identity: config.IdentityConfig{CloudURL: "https://console.example.com"},
		}
	}
	issuerOf := func(t *testing.T, cfg *config.Config) (issuer, serverID string, err error) {
		server := file.NewServerStores(cfg).IdentityServer()
		serverID, err = server.ID()
		require.NoError(t, err)
		issuer, err = server.Issuer(t.Context())
		return issuer, serverID, err
	}

	t.Run("Connected", func(t *testing.T) {
		t.Parallel()
		cfg := newConfig(t)
		test.ConnectToCloud(t, cfg)
		issuer, serverID, err := issuerOf(t, cfg)
		require.NoError(t, err)
		assert.Equal(t, "https://console.example.com/oidc/servers/"+serverID, issuer)
	})

	t.Run("NoLicense", func(t *testing.T) {
		t.Parallel()
		_, _, err := issuerOf(t, newConfig(t))
		require.ErrorIs(t, err, identity.ErrNotConnected)
	})

	// Dagu Cloud takes no keys from a server with an offline license.
	t.Run("OfflineLicense", func(t *testing.T) {
		t.Parallel()
		cfg := newConfig(t)
		require.NoError(t, os.MkdirAll(file.LicenseDir(cfg), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(file.LicenseDir(cfg), "license.jwt"), []byte("token"), 0o600))
		_, _, err := issuerOf(t, cfg)
		require.ErrorIs(t, err, identity.ErrNotConnected)
	})

	// Connecting the server again is the wrong advice for a damaged record.
	t.Run("UnreadableLicense", func(t *testing.T) {
		t.Parallel()
		cfg := newConfig(t)
		test.ConnectToCloud(t, cfg)
		files, err := filepath.Glob(filepath.Join(file.LicenseDir(cfg), "*.json"))
		require.NoError(t, err)
		require.Len(t, files, 1)
		require.NoError(t, os.WriteFile(files[0], []byte("{"), 0o600))
		_, _, err = issuerOf(t, cfg)
		require.ErrorIs(t, err, identity.ErrNoIssuer)
		assert.NotErrorIs(t, err, identity.ErrNotConnected)
	})
}
