// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
)

// identityKeysStateFile records which identity keys Dagu Cloud last
// acknowledged.
func identityKeysStateFile(cfg *config.Config) string {
	return filepath.Join(cfg.Paths.DataDir, "cloud", "identity-keys-state.json")
}

// newIdentityPublisher returns what publishes the server's identity keys
// through Dagu Cloud while the server is pinned to its issuer there. Keys that
// Dagu Cloud serves differently are recorded in entries, unless it is nil.
func newIdentityPublisher(ctx *Context, entries audit.Store) (*cloudidentity.Publisher, error) {
	server, err := ctx.serverStores.IdentityServer()
	if err != nil {
		return nil, err
	}
	issuer, err := server.IssuerURL(identity.IssuerCloud)
	if err != nil {
		return nil, err
	}
	cloud, err := cloudconn.ForServer(ctx.serverStores.LicenseStore(ctx), ctx.Config.License.CloudURL)
	if err != nil {
		return nil, err
	}
	return cloudidentity.New(cloudidentity.Config{
		Keys:   ctx.serverStores.IdentityKeyStore(),
		Issuer: issuer,
		Cloud:  cloud,
		State:  filemonitor.NewStateStore(identityKeysStateFile(ctx.Config)),
		Audit:  entries,
	}), nil
}

// startIdentityPublisher runs the server's identity publisher until the
// returned function stops it. It does nothing while workload identity is off.
func startIdentityPublisher(ctx *Context, entries audit.Store) (stop func()) {
	if !ctx.Config.WorkloadIdentityEnabled {
		return func() {}
	}
	publisher, err := newIdentityPublisher(ctx, entries)
	if err != nil {
		// Such as a cloud_url without HTTPS, which no cloud accepts as an
		// issuer, so the server cannot be pinned to it.
		logger.Warn(ctx, "Identity keys cannot be published through Dagu Cloud", tag.Error(err))
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		publisher.Run(runCtx)
	}()
	return func() {
		cancel()
		<-done
	}
}
