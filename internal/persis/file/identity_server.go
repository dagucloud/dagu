// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/persis"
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

// IdentitySigner returns the signer of the identity tokens of the namespace's
// runs, those of library DAGs for the stores of the library.
func (s *NamespaceStores) IdentitySigner() *identity.Signer {
	return s.server.identitySigner(s.dags.namespace, s.Paths.DAGsDir, s.DAGRunRepository)
}

// IdentitySigner returns the signer of the identity tokens of the runs in
// runs, whose DAGs are in the configured DAG directory, while namespaces are
// off.
func (s *ServerStores) IdentitySigner(runs *persis.DAGRunRepository) *identity.Signer {
	return s.identitySigner("", s.cfg.Paths.DAGsDir, runs)
}

func (s *ServerStores) identitySigner(namespaceName, dagsDir string, runs *persis.DAGRunRepository) *identity.Signer {
	return &identity.Signer{
		Namespace:  namespaceName,
		DAGsDir:    dagsDir,
		LibraryDir: s.cfg.Paths.AltDAGsDir,
		Minter:     s.IdentityMinter,
		Connection: func(ctx context.Context, key connection.Key) (*connection.Connection, error) {
			if !s.cfg.ConnectionsEnabled {
				return nil, connection.ErrDisabled
			}
			store, err := s.ConnectionStore()
			if err != nil {
				return nil, err
			}
			return store.Get(ctx, key)
		},
		ReadDAG: func(ctx context.Context, run ir.DAGRunRef) (*ir.DAG, error) {
			attempt, err := runs.FindAttempt(ctx, run)
			if err != nil {
				return nil, err
			}
			return attempt.ReadDAG(ctx)
		},
	}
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
