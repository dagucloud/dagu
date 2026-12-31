// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/dagucloud/dagu/v2/internal/audit"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/license"
)

// signInAuditor records the outcomes of sign-ins through one sign-in method
// in the audit log. It records nothing without an audit service or while the
// license does not enable auditing.
type signInAuditor struct {
	service        *audit.Service
	licenseChecker license.Checker
	method         string
	credentialType string
}

// signInAuditDetails is the details payload of a sign-in audit entry.
type signInAuditDetails struct {
	Method  string `json:"method"`
	NewUser bool   `json:"new_user,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func (cfg *BuiltinOIDCConfig) signInAuditor() signInAuditor {
	return signInAuditor{
		service:        cfg.AuditService,
		licenseChecker: cfg.LicenseChecker,
		method:         "oidc",
		credentialType: "oidc",
	}
}

func (cfg *TrustedProxyLoginConfig) signInAuditor() signInAuditor {
	return signInAuditor{
		service:        cfg.AuditService,
		licenseChecker: cfg.LicenseChecker,
		method:         "trusted_proxy",
		// The proxy vouches for the identity; the request carries no
		// credential of its own.
		credentialType: "none",
	}
}

// succeeded records a sign-in that started a session for user.
func (a signInAuditor) succeeded(ctx context.Context, user *authmodel.User, newUser bool) {
	entry := audit.NewEntry(audit.CategoryUser, "login", user.ID, user.Username)
	a.write(ctx, entry, signInAuditDetails{Method: a.method, NewUser: newUser})
}

// failed records a sign-in refused for reason. username is the identity the
// attempt presented, or empty when it presented none.
func (a signInAuditor) failed(ctx context.Context, username, reason string) {
	entry := audit.NewEntry(audit.CategoryUser, "login_failed", "", username)
	entry.Result = "failed"
	a.write(ctx, entry, signInAuditDetails{Method: a.method, Reason: reason})
}

func (a signInAuditor) write(ctx context.Context, entry *audit.Entry, details signInAuditDetails) {
	if a.service == nil || (a.licenseChecker != nil && !a.licenseChecker.IsFeatureEnabled(license.FeatureAudit)) {
		return
	}

	data, _ := json.Marshal(details)
	clientIP, _ := authmodel.ClientIPFromContext(ctx)
	entry.WithDetails(string(data)).WithIPAddress(clientIP)
	entry.CredentialType = a.credentialType
	if err := a.service.Log(ctx, entry); err != nil {
		logger.Warn(ctx, "Failed to write audit log",
			tag.Error(err),
			slog.String("action", entry.Action),
			slog.String("category", string(entry.Category)),
		)
	}
}
