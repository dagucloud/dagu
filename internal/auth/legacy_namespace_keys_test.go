// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Records that a release with projects wrote keep their grants, and a
// record that has both keys takes the current one.
func TestLegacyNamespaceKeys(t *testing.T) {
	oldGrant := `{"project_id":"p-old","role":"viewer"}`
	newGrant := `{"namespace_id":"p-new","role":"developer"}`
	old := []NamespaceGrant{{NamespaceID: "p-old", Role: RoleViewer}}
	current := []NamespaceGrant{{NamespaceID: "p-new", Role: RoleDeveloper}}

	t.Run("Grant", func(t *testing.T) {
		var grant NamespaceGrant
		require.NoError(t, json.Unmarshal([]byte(oldGrant), &grant))
		assert.Equal(t, old[0], grant)

		require.NoError(t, json.Unmarshal([]byte(`{"namespace_id":"p-new","project_id":"p-old","role":"developer","fallback":true}`), &grant))
		assert.Equal(t, NamespaceGrant{NamespaceID: "p-new", Role: RoleDeveloper, Fallback: true}, grant)
	})

	records := []struct {
		name   string
		decode func(data []byte) ([]NamespaceGrant, string, error)
	}{
		{"User", func(data []byte) ([]NamespaceGrant, string, error) {
			var user UserForStorage
			err := json.Unmarshal(data, &user)
			return user.NamespaceGrants, user.ID, err
		}},
		{"APIKey", func(data []byte) ([]NamespaceGrant, string, error) {
			var key APIKeyForStorage
			err := json.Unmarshal(data, &key)
			return key.NamespaceGrants, key.ID, err
		}},
		{"ServiceAccount", func(data []byte) ([]NamespaceGrant, string, error) {
			var account ServiceAccount
			err := json.Unmarshal(data, &account)
			return account.NamespaceGrants, account.ID, err
		}},
	}
	for _, record := range records {
		t.Run(record.name, func(t *testing.T) {
			grants, id, err := record.decode([]byte(`{"id":"r1","project_grants":[` + oldGrant + `]}`))
			require.NoError(t, err)
			assert.Equal(t, "r1", id)
			assert.Equal(t, old, grants)

			grants, _, err = record.decode([]byte(`{"id":"r1","project_grants":[` + oldGrant + `],"namespace_grants":[` + newGrant + `]}`))
			require.NoError(t, err)
			assert.Equal(t, current, grants)
		})
	}
}
