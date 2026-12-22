// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"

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
		CloudURL:      s.cfg.Identity.CloudURL,
		PublicURL:     s.cfg.Identity.PublicURL,
		Licensed:      s.checksIn,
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

// checksIn reports whether the server's license checks in with Dagu Cloud.
// Dagu Cloud takes the keys of such a server only: an offline license has no
// credentials to send them with.
func (s *ServerStores) checksIn(ctx context.Context) (bool, error) {
	activation, err := s.LicenseStore(ctx).Load()
	if err != nil {
		return false, fmt.Errorf("read the license activation: %w", err)
	}
	return activation != nil && activation.HeartbeatSecret != "", nil
}
