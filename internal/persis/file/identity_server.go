// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/license"
)

// IdentityServer returns what the issuer and the subjects of the server's
// identity tokens depend on, from its configuration, its license, and its
// server ID, which it creates when the server has none. Every process that
// shares the data directory and the configuration gets the same.
func (s *ServerStores) IdentityServer() (identity.Server, error) {
	id, err := license.GetOrCreateServerID(LicenseDir(s.cfg))
	if err != nil {
		return identity.Server{}, err
	}
	return identity.Server{
		ID:            id,
		IssuerSetting: s.cfg.Identity.Issuer,
		CloudURL:      s.cfg.License.CloudURL,
		PublicURL:     s.cfg.Server.PublicURL,
		Licensed:      s.connectedToCloud(id),
	}, nil
}

// IdentityMinter returns the minter of the server's identity tokens, which
// signs with the key set and the pinned issuer of IdentityKeyStore.
func (s *ServerStores) IdentityMinter() (*identity.Minter, error) {
	server, err := s.IdentityServer()
	if err != nil {
		return nil, err
	}
	return identity.NewMinter(s.IdentityKeyStore(), server), nil
}

// IdentityProber returns what tests an identity with the tokens of
// IdentityMinter.
func (s *ServerStores) IdentityProber() (*probe.Prober, error) {
	server, err := s.IdentityServer()
	if err != nil {
		return nil, err
	}
	return &probe.Prober{Keys: s.IdentityKeyStore(), Server: server}, nil
}

// connectedToCloud returns the function that reports whether Dagu Cloud takes
// the keys of the server called serverID.
func (s *ServerStores) connectedToCloud(serverID string) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		pubKey, err := license.PublicKey()
		if err != nil {
			return false, err
		}
		cfg := license.ManagerConfig{LicenseDir: LicenseDir(s.cfg), ConfigKey: s.cfg.License.Key}
		return license.ConnectedToCloud(cfg, pubKey, s.LicenseStore(ctx), serverID)
	}
}
