// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"testing"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWikiAuditRecordsNamespace proves that a wiki change records the namespace
// whose wiki it changed.
func TestWikiAuditRecordsNamespace(t *testing.T) {
	t.Parallel()

	registry := namespaceregistry.New(t.TempDir())
	defaultNamespace, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)

	auditStore := &recordingAuditStore{}
	setup := newWikiPageTestSetupWithStoreOptions(t, &mockWikiStore{pages: map[string]*wiki.Page{}}, nil,
		apiv1.WithAuditService(audit.New(auditStore)),
		apiv1.WithNamespaceAccess(namespaceaccess.New(registry)))

	_, err = setup.api.CreateWikiPage(adminCtx(), apigen.CreateWikiPageRequestObject{
		Body: &apigen.CreateWikiPageJSONRequestBody{Id: "a", Content: "x"},
	})
	require.NoError(t, err)
	_, err = setup.api.DeleteWikiPageBatch(adminCtx(), apigen.DeleteWikiPageBatchRequestObject{
		Body: &apigen.DeleteWikiPageBatchJSONRequestBody{Paths: []string{"a"}},
	})
	require.NoError(t, err)

	require.Len(t, auditStore.entries, 2)
	for _, entry := range auditStore.entries {
		assert.Equal(t, defaultNamespace.ID, entry.NamespaceID, entry.Action)
		assert.Equal(t, "default", entry.Namespace, entry.Action)
	}
}
