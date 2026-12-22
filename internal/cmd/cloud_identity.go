// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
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

// newIdentityUploader returns what sends the server's identity keys to Dagu
// Cloud while the server is pinned to its issuer there. Keys that Dagu Cloud
// serves differently are recorded in entries, unless it is nil. It returns nil
// while workload identity is off, or when the server can have no issuer at Dagu
// Cloud.
func newIdentityUploader(ctx *Context, entries audit.Store) *cloudidentity.Uploader {
	if !ctx.Config.WorkloadIdentityEnabled {
		return nil
	}
	server, err := ctx.serverStores.IdentityServer()
	if err != nil {
		logger.Warn(ctx, "Identity keys cannot be published through Dagu Cloud", tag.Error(err))
		return nil
	}
	issuer, err := server.IssuerURL(identity.IssuerCloud)
	if err != nil {
		// Such as a cloud_url without HTTPS, which no verifier accepts.
		logger.Warn(ctx, "Identity keys cannot be published through Dagu Cloud", tag.Error(err))
		return nil
	}
	cloud, err := cloudconn.ForServer(ctx.serverStores.LicenseStore(ctx), ctx.Config.Identity.CloudURL)
	if err != nil {
		logger.Warn(ctx, "Identity keys cannot be published through Dagu Cloud", tag.Error(err))
		return nil
	}
	return cloudidentity.New(cloudidentity.Config{
		Keys:   ctx.serverStores.IdentityKeyStore(),
		Issuer: issuer,
		Cloud:  cloud,
		State:  filemonitor.NewStateStore(identityKeysStateFile(ctx.Config)),
		Audit:  entries,
	})
}

// uploadIdentityKeys sends the server's identity keys to Dagu Cloud when that is
// the pinned issuer, and tells how it went. The command that calls it succeeded
// before, so a failure is only reported.
func uploadIdentityKeys(ctx *Context) {
	uploader := newIdentityUploader(ctx, nil)
	if uploader == nil {
		return
	}
	err := uploader.Upload(ctx)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(ctx.Command.ErrOrStderr(), "Dagu Cloud does not have the server's keys, so clouds refuse its tokens: %v\n"+
			"The server sends the keys when it starts, or when 'dagu identity show' asks a running one.\n", err)
	case uploader.Status(ctx).Hosted:
		_, _ = fmt.Fprintln(ctx.Command.OutOrStdout(), "Dagu Cloud has the server's keys.")
	}
}

// startIdentityUploader runs uploader until the returned function stops it. It
// does nothing when uploader is nil.
func startIdentityUploader(ctx *Context, uploader *cloudidentity.Uploader) (stop func()) {
	if uploader == nil {
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		uploader.Run(runCtx)
	}()
	return func() {
		cancel()
		<-done
	}
}
