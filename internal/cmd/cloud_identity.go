// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
)

// newIdentityUploader returns what keeps Dagu Cloud's copy of the server's
// identity keys current, or nil while workload identity is off.
func newIdentityUploader(ctx *Context, entries audit.Store) (*cloudidentity.Uploader, error) {
	if !ctx.Config.WorkloadIdentityEnabled {
		return nil, nil
	}
	uploader, err := ctx.serverStores.IdentityUploader(ctx, entries)
	if err != nil {
		return nil, fmt.Errorf("publish the identity keys through Dagu Cloud: %w", err)
	}
	if ctx.LicenseManager != nil {
		ctx.LicenseManager.OnChange(uploader.LicenseChanged)
	}
	return uploader, nil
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

// newCommandIdentityUploader is newIdentityUploader for a command, which opens
// the audit log itself.
func newCommandIdentityUploader(ctx *Context) (*cloudidentity.Uploader, error) {
	var entries audit.Store
	if ctx.Config.Server.Audit.Enabled {
		store, err := ctx.serverStores.AuditStore(0, fileaudit.WithMasker(audit.NewMasker(ctx.settings.SecretStore(ctx))))
		if err != nil {
			logger.Warn(ctx, "Failed to open the audit log", tag.Error(err))
		} else {
			entries = store
		}
	}
	return newIdentityUploader(ctx, entries)
}

// uploadIdentityKeysForRun is Uploader.UploadForRun for a command.
func uploadIdentityKeysForRun(ctx *Context) error {
	uploader, err := newCommandIdentityUploader(ctx)
	if err != nil {
		return err
	}
	if uploader != nil {
		uploader.UploadForRun(ctx)
	}
	return nil
}
