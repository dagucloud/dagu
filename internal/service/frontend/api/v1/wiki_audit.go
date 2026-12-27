// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// logWikiAudit logs an audit entry for a change to a wiki page.
func (a *API) logWikiAudit(ctx context.Context, action string, details any) {
	a.logAudit(a.wikiAuditContext(ctx), audit.CategoryWiki, action, details)
}

// wikiAuditContext returns ctx with the namespace whose wiki the wiki
// handlers address, the default namespace, as the namespace of the audit
// entries logged with it. It returns ctx as it is while the API surface of
// namespaces is off, while audit logging is off, and when ctx already names
// a namespace.
func (a *API) wikiAuditContext(ctx context.Context) context.Context {
	if a.namespaceAccess == nil || !a.isAuditLicensed() {
		return ctx
	}
	if source, ok := audit.SourceContextFromContext(ctx); ok && source.NamespaceID != "" {
		return ctx
	}
	// The registry is read as a caller to which roles do not apply: the
	// handler has already checked the user's access.
	access, err := a.namespaceAccess.Get(ctx, &auth.User{Role: auth.RoleAdmin}, namespace.DefaultName)
	if err != nil {
		logger.Warn(ctx, "Failed to read the default namespace for an audit entry", tag.Error(err))
		return ctx
	}
	return withAuditNamespace(ctx, access.Namespace)
}

// withAuditNamespace returns ctx with p as the namespace of the audit entries
// logged with it.
func withAuditNamespace(ctx context.Context, p namespace.Namespace) context.Context {
	source, ok := audit.SourceContextFromContext(ctx)
	if !ok {
		source = &audit.SourceContext{}
	}
	source.NamespaceID, source.NamespaceName = p.ID, p.Name
	return audit.WithSourceContext(ctx, source)
}
