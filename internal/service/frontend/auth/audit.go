// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/dagucloud/dagu/v3/internal/audit"
	authmodel "github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/license"
)

func isAuditLicensed(auditSvc *audit.Service, checker license.Checker) bool {
	if auditSvc == nil {
		return false
	}
	if checker == nil {
		return true
	}
	return checker.IsFeatureEnabled(license.FeatureAudit)
}

func logSignInAudit(ctx context.Context, auditSvc *audit.Service, checker license.Checker, user *authmodel.User, credentialType, method string, newUser bool) {
	if !isAuditLicensed(auditSvc, checker) || user == nil {
		return
	}

	clientIP, _ := authmodel.ClientIPFromContext(ctx)
	fields := map[string]any{"method": method}
	if newUser {
		fields["new_user"] = true
	}
	details, err := json.Marshal(fields)
	if err != nil {
		logger.Warn(ctx, "Failed to marshal audit details", tag.Error(err))
		details = []byte("{}")
	}

	entry := audit.NewEntry(audit.CategoryUser, "login", user.ID, user.Username).
		WithDetails(string(details)).
		WithIPAddress(clientIP)
	if credentialType != "" {
		entry.CredentialType = credentialType
	}
	if err := auditSvc.Log(ctx, entry); err != nil {
		logger.Warn(ctx, "Failed to write audit log",
			tag.Error(err),
			slog.String("action", entry.Action),
			slog.String("category", string(entry.Category)),
		)
	}
}

func logSignInFailureAudit(ctx context.Context, auditSvc *audit.Service, checker license.Checker, username, credentialType, method, reason string) {
	if !isAuditLicensed(auditSvc, checker) {
		return
	}

	clientIP, _ := authmodel.ClientIPFromContext(ctx)
	details, err := json.Marshal(map[string]string{
		"method": method,
		"reason": reason,
	})
	if err != nil {
		logger.Warn(ctx, "Failed to marshal audit details", tag.Error(err))
		details = []byte("{}")
	}

	entry := audit.NewEntry(audit.CategoryUser, "login_failed", "", username).
		WithDetails(string(details)).
		WithIPAddress(clientIP)
	entry.Result = "failed"
	if credentialType != "" {
		entry.CredentialType = credentialType
	}
	if err := auditSvc.Log(ctx, entry); err != nil {
		logger.Warn(ctx, "Failed to write audit log",
			tag.Error(err),
			slog.String("action", entry.Action),
			slog.String("category", string(entry.Category)),
		)
	}
}
