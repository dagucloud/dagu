// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
)

// IdentityServer returns what the issuer and the subjects of the server's
// identity tokens depend on, from its configuration, its license, and its
// server ID. Every process that shares the data directory and the configuration
// gets the same. It reads nothing until it is used, and creates the server ID
// when something then needs one that the server lacks.
func (s *ServerStores) IdentityServer() identity.Server {
	serverID := openedServerID(LicenseDir(s.cfg))
	return identity.Server{
		ID:       serverID,
		CloudURL: s.cfg.Identity.CloudURL,
		Licensed: s.connectedToCloud(serverID),
		CloudLacksKey: func(ctx context.Context, issuer, keyID string) bool {
			return cloudidentity.LacksKey(ctx, s.identityUploads(), issuer, keyID)
		},
	}
}

// openedServerID returns a function that opens the server ID in licenseDir on
// its first call, and keeps it from then on. A call after one that failed tries
// again.
func openedServerID(licenseDir string) func() (string, error) {
	var mu sync.Mutex
	var id string
	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if id != "" {
			return id, nil
		}
		opened, err := license.GetOrCreateServerID(licenseDir)
		if err != nil {
			return "", err
		}
		id = opened
		return id, nil
	}
}

// IdentityMinter returns the minter of the server's identity tokens, which
// signs with the key set of IdentityKeyStore.
func (s *ServerStores) IdentityMinter() *identity.Minter {
	return identity.NewMinter(s.IdentityKeyStore(), s.IdentityServer())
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
		UploadKeys: s.uploadKeysForRun,
	}
}

// uploadKeysForRun is Uploader.UploadForRun in the process of a run, which
// opens the audit log itself.
func (s *ServerStores) uploadKeysForRun(ctx context.Context) {
	var entries audit.Store
	if s.cfg.Server.Audit.Enabled {
		secrets := NewSecretStore(ctx, s.cfg, s.backend.Collection(persis.CollectionSecrets))
		log, err := s.AuditStore(0, fileaudit.WithMasker(audit.NewMasker(secrets)))
		if err != nil {
			logger.Warn(ctx, "Failed to open the audit log", tag.Error(err))
		} else {
			entries = log
		}
	}
	uploader, err := s.IdentityUploader(ctx, entries)
	if err != nil {
		logger.Warn(ctx, "Dagu Cloud was not sent the server's identity keys", tag.Error(err))
		return
	}
	// UploadForRun logs its failure itself.
	_ = uploader.UploadForRun(ctx)
}

// IdentityProber returns what tests an identity with the tokens of
// IdentityMinter.
func (s *ServerStores) IdentityProber() *probe.Prober {
	return &probe.Prober{Keys: s.IdentityKeyStore(), Server: s.IdentityServer()}
}

// IdentityUploader returns what sends the server's identity keys to Dagu Cloud.
// Every process of the server may use one: they share what Dagu Cloud answered.
//
// Keys that Dagu Cloud serves differently are recorded in entries. Pass nil
// only while the audit log is off, since no other process finds them again.
func (s *ServerStores) IdentityUploader(ctx context.Context, entries audit.Store) (*cloudidentity.Uploader, error) {
	server := s.IdentityServer()
	cloud, err := cloudconn.ForServer(s.LicenseStore(ctx), server.CloudURL)
	if err != nil {
		return nil, err
	}
	return cloudidentity.New(cloudidentity.Config{
		Server: server,
		Keys:   s.IdentityKeyStore(),
		Cloud:  cloud,
		State:  s.identityUploads(),
		Audit:  entries,
	}), nil
}

// identityUploadState keeps what Dagu Cloud answered to the last upload in a
// file, which several processes may write at once.
type identityUploadState struct{ path string }

func (s *ServerStores) identityUploads() identityUploadState {
	return identityUploadState{path: filepath.Join(s.cfg.Paths.DataDir, "cloud", "identity-keys-state.json")}
}

func (s identityUploadState) Load(context.Context) ([]byte, bool, error) {
	data, err := fileutil.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

func (s identityUploadState) Save(_ context.Context, data []byte) error {
	if err := fileutil.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(s.path, data, 0o600)
}

// connectedToCloud returns the function that reports whether Dagu Cloud takes
// the keys of the server whose ID serverID returns.
func (s *ServerStores) connectedToCloud(serverID func() (string, error)) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		id, err := serverID()
		if err != nil {
			return false, err
		}
		pubKey, err := license.PublicKey()
		if err != nil {
			return false, err
		}
		cfg := license.ManagerConfig{LicenseDir: LicenseDir(s.cfg), ConfigKey: s.cfg.Identity.LicenseKey}
		return license.ConnectedToCloud(cfg, pubKey, s.LicenseStore(ctx), id)
	}
}
