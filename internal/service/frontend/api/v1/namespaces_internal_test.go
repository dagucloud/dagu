// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deleteResult is what one call of stubDeleteLifecycle.Delete returns.
type deleteResult struct {
	accounts []auth.ServiceAccount
	err      error
}

// stubDeleteLifecycle answers each Delete with the next of its results.
type stubDeleteLifecycle struct {
	NamespaceLifecycle
	results []deleteResult
}

func (l *stubDeleteLifecycle) Delete(context.Context, string, sync.Locker) (namespace.Namespace, []auth.ServiceAccount, error) {
	next := l.results[0]
	l.results = l.results[1:]
	return namespace.Namespace{ID: "p1", Name: "payments"}, next.accounts, next.err
}

// A namespace delete that fails after it deleted an account audits that
// account, and the delete run again audits the account it deletes then, so
// each deleted account has one entry.
func TestDeleteNamespaceAuditsAccountsOfFailedDelete(t *testing.T) {
	t.Parallel()
	first := auth.ServiceAccount{ID: "sa-first", Name: "first-bot"}
	second := auth.ServiceAccount{ID: "sa-second", Name: "second-bot"}
	store := &restAuditStore{}
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	a := &API{
		auditService:    audit.New(store),
		config:          cfg,
		namespaceAccess: &namespaceaccess.Checker{},
		namespaceLifecycle: &stubDeleteLifecycle{results: []deleteResult{
			{accounts: []auth.ServiceAccount{first}, err: errors.New("keys not deleted")},
			{accounts: []auth.ServiceAccount{second}},
		}},
	}
	request := api.DeleteNamespaceRequestObject{NamespaceName: "payments"}
	ctx := context.Background()

	_, err := a.DeleteNamespace(ctx, request)
	require.Error(t, err)
	require.Len(t, store.entries, 1)
	assert.Equal(t, "service_account_delete", store.entries[0].Action)
	assert.Contains(t, store.entries[0].Details, first.ID)

	_, err = a.DeleteNamespace(ctx, request)
	require.NoError(t, err)
	var actions, details []string
	for _, entry := range store.entries {
		actions = append(actions, entry.Action)
		details = append(details, entry.Details)
	}
	assert.Equal(t, []string{"service_account_delete", "service_account_delete", "namespace_delete"}, actions)
	assert.Contains(t, details[1], second.ID)
}
