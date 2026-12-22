// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/license"
)

func TestIdentityMinterIssuer(t *testing.T) {
	t.Parallel()

	newStores := func(t *testing.T, issuer string) *ServerStores {
		return NewServerStores(&config.Config{
			Paths: config.PathsConfig{DataDir: t.TempDir()},
			Identity: config.IdentityConfig{
				Issuer:    issuer,
				PublicURL: "https://dagu.example.com/ops",
				CloudURL:  "https://console.example.com",
			},
		})
	}
	issuerOf := func(t *testing.T, stores *ServerStores) (string, error) {
		minter, err := stores.IdentityMinter()
		require.NoError(t, err)
		return minter.Issuer(t.Context())
	}

	t.Run("PublicURL", func(t *testing.T) {
		t.Parallel()
		issuer, err := issuerOf(t, newStores(t, ""))
		require.NoError(t, err)
		assert.Equal(t, "https://dagu.example.com/ops/oidc", issuer)
	})

	t.Run("Setting", func(t *testing.T) {
		t.Parallel()
		issuer, err := issuerOf(t, newStores(t, "https://keys.example.com"))
		require.NoError(t, err)
		assert.Equal(t, "https://keys.example.com", issuer)
	})

	// Dagu Cloud takes no keys from a server with an offline license.
	t.Run("OfflineLicense", func(t *testing.T) {
		t.Parallel()
		stores := newStores(t, identity.IssuerCloud)
		require.NoError(t, os.MkdirAll(LicenseDir(stores.cfg), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(LicenseDir(stores.cfg), "license.jwt"), []byte("token"), 0o600))
		_, err := issuerOf(t, stores)
		require.ErrorIs(t, err, identity.ErrNoIssuer)
	})

	// A wrong choice would be pinned.
	t.Run("UnreadableLicense", func(t *testing.T) {
		t.Parallel()
		stores := newStores(t, "")
		require.NoError(t, stores.LicenseStore(t.Context()).Save(&license.ActivationData{Token: "token", HeartbeatSecret: "secret"}))
		files, err := filepath.Glob(filepath.Join(LicenseDir(stores.cfg), "*.json"))
		require.NoError(t, err)
		require.Len(t, files, 1)
		require.NoError(t, os.WriteFile(files[0], []byte("{"), 0o600))
		_, err = issuerOf(t, stores)
		require.Error(t, err)
		assert.NotErrorIs(t, err, identity.ErrNoIssuer)
	})
}

// Every process of a server sees what Dagu Cloud answered to one of them, so
// none repeats a request that was refused.
func TestIdentityUploaderSharesAnswer(t *testing.T) {
	t.Parallel()
	stores := NewServerStores(&config.Config{
		Paths:    config.PathsConfig{DataDir: t.TempDir()},
		Identity: config.IdentityConfig{CloudURL: "https://console.example.com"},
	})
	server, err := stores.IdentityServer()
	require.NoError(t, err)
	issuer, err := server.IssuerURL(identity.IssuerCloud)
	require.NoError(t, err)
	_, err = stores.IdentityKeyStore().PinIssuer(t.Context(), issuer)
	require.NoError(t, err)

	command, err := stores.IdentityUploader(t.Context(), nil)
	require.NoError(t, err)
	require.EqualError(t, command.Upload(t.Context()), cloudconn.ErrNotConnected.Error())
	other, err := stores.IdentityUploader(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, cloudidentity.Status{Hosted: true, Error: cloudconn.ErrNotConnected.Error()}, other.Status(t.Context()))
}
