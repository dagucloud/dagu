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
// whose wiki it changed, and none on an API built without namespace access.
func TestWikiAuditRecordsNamespace(t *testing.T) {
	t.Parallel()

	registry := namespaceregistry.New(t.TempDir())
	defaultNamespace, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)

	for _, tc := range []struct {
		name          string
		namespacesOn  bool
		wantID        string
		wantNamespace string
	}{
		{name: "with namespaces", namespacesOn: true, wantID: defaultNamespace.ID, wantNamespace: "default"},
		{name: "without namespaces"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			auditStore := &recordingAuditStore{}
			options := []apiv1.APIOption{apiv1.WithAuditService(audit.New(auditStore))}
			if tc.namespacesOn {
				options = append(options, apiv1.WithNamespaceAccess(namespaceaccess.New(registry)))
			}
			setup := newWikiPageTestSetupWithStoreOptions(t, &mockWikiStore{pages: map[string]*wiki.Page{}}, nil, options...)

			_, err := setup.api.CreateWikiPage(adminCtx(), apigen.CreateWikiPageRequestObject{
				Body: &apigen.CreateWikiPageJSONRequestBody{Id: "a", Content: "x"},
			})
			require.NoError(t, err)
			_, err = setup.api.DeleteWikiPageBatch(adminCtx(), apigen.DeleteWikiPageBatchRequestObject{
				Body: &apigen.DeleteWikiPageBatchJSONRequestBody{Paths: []string{"a"}},
			})
			require.NoError(t, err)

			require.Len(t, auditStore.entries, 2)
			for _, entry := range auditStore.entries {
				assert.Equal(t, tc.wantID, entry.NamespaceID, entry.Action)
				assert.Equal(t, tc.wantNamespace, entry.Namespace, entry.Action)
			}
		})
	}
}
