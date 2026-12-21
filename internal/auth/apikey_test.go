// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewAPIKey(t *testing.T) {
	before := time.Now().UTC()
	key, err := NewAPIKey("test-key", "Test description", RoleManager, "hash123", "dagu_tes", "creator-id")
	after := time.Now().UTC()

	require.NoError(t, err)
	assert.NotEmpty(t, key.ID, "ID should be generated")
	assert.Equal(t, "test-key", key.Name)
	assert.Equal(t, "Test description", key.Description)
	assert.Equal(t, RoleManager, key.Role)
	assert.Equal(t, "hash123", key.KeyHash)
	assert.Equal(t, "dagu_tes", key.KeyPrefix)
	assert.Equal(t, "creator-id", key.CreatedBy)
	assert.Nil(t, key.LastUsedAt)

	// CreatedAt and UpdatedAt should be set to approximately now
	assert.True(t, !key.CreatedAt.Before(before), "CreatedAt should be >= before")
	assert.True(t, !key.CreatedAt.After(after), "CreatedAt should be <= after")
	assert.Equal(t, key.CreatedAt, key.UpdatedAt, "CreatedAt and UpdatedAt should be equal initially")
}

func TestNewAPIKey_Validation(t *testing.T) {
	tests := []struct {
		name        string
		keyName     string
		description string
		role        Role
		keyHash     string
		keyPrefix   string
		createdBy   string
		wantErr     error
	}{
		{
			name:        "empty name returns error",
			keyName:     "",
			description: "desc",
			role:        RoleViewer,
			keyHash:     "hash",
			keyPrefix:   "prefix",
			createdBy:   "creator",
			wantErr:     ErrInvalidAPIKeyName,
		},
		{
			name:        "empty key hash returns error",
			keyName:     "test-key",
			description: "desc",
			role:        RoleViewer,
			keyHash:     "",
			keyPrefix:   "prefix",
			createdBy:   "creator",
			wantErr:     ErrInvalidAPIKeyHash,
		},
		{
			name:        "invalid role returns error",
			keyName:     "test-key",
			description: "desc",
			role:        Role("invalid"),
			keyHash:     "hash",
			keyPrefix:   "prefix",
			createdBy:   "creator",
			wantErr:     ErrInvalidRole,
		},
		{
			name:        "valid input returns no error",
			keyName:     "test-key",
			description: "desc",
			role:        RoleViewer,
			keyHash:     "hash",
			keyPrefix:   "prefix",
			createdBy:   "creator",
			wantErr:     nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, err := NewAPIKey(tt.keyName, tt.description, tt.role, tt.keyHash, tt.keyPrefix, tt.createdBy)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, key)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, key)
			}
		})
	}
}

func TestAPIKey_ToStorage(t *testing.T) {
	now := time.Now().UTC()
	lastUsed := now.Add(-time.Hour)
	key := &APIKey{
		ID:          "key-id",
		Name:        "test-key",
		Description: "Test description",
		Role:        RoleAdmin,
		KeyHash:     "hash123",
		KeyDigest:   "sha256:v1:digest123",
		KeyPrefix:   "dagu_tes",
		CreatedAt:   now,
		UpdatedAt:   now,
		CreatedBy:   "creator-id",
		LastUsedAt:  &lastUsed,
	}

	storage := key.ToStorage()

	assert.Equal(t, key.ID, storage.ID)
	assert.Equal(t, key.Name, storage.Name)
	assert.Equal(t, key.Description, storage.Description)
	assert.Equal(t, key.Role, storage.Role)
	assert.Equal(t, key.KeyHash, storage.KeyHash)
	assert.Equal(t, key.KeyDigest, storage.KeyDigest)
	assert.Equal(t, key.KeyPrefix, storage.KeyPrefix)
	assert.Equal(t, key.CreatedAt, storage.CreatedAt)
	assert.Equal(t, key.UpdatedAt, storage.UpdatedAt)
	assert.Equal(t, key.CreatedBy, storage.CreatedBy)
	require.NotNil(t, storage.LastUsedAt)
	assert.Equal(t, *key.LastUsedAt, *storage.LastUsedAt)
}

func TestAPIKeyForStorage_ToAPIKey(t *testing.T) {
	now := time.Now().UTC()
	lastUsed := now.Add(-time.Hour)
	storage := &APIKeyForStorage{
		ID:          "key-id",
		Name:        "test-key",
		Description: "Test description",
		Role:        RoleViewer,
		KeyHash:     "hash456",
		KeyDigest:   "sha256:v1:digest456",
		KeyPrefix:   "dagu_xyz",
		CreatedAt:   now,
		UpdatedAt:   now,
		CreatedBy:   "admin-user",
		LastUsedAt:  &lastUsed,
	}

	key := storage.ToAPIKey()

	assert.Equal(t, storage.ID, key.ID)
	assert.Equal(t, storage.Name, key.Name)
	assert.Equal(t, storage.Description, key.Description)
	assert.Equal(t, storage.Role, key.Role)
	assert.Equal(t, storage.KeyHash, key.KeyHash)
	assert.Equal(t, storage.KeyDigest, key.KeyDigest)
	assert.Equal(t, storage.KeyPrefix, key.KeyPrefix)
	assert.Equal(t, storage.CreatedAt, key.CreatedAt)
	assert.Equal(t, storage.UpdatedAt, key.UpdatedAt)
	assert.Equal(t, storage.CreatedBy, key.CreatedBy)
	require.NotNil(t, key.LastUsedAt)
	assert.Equal(t, *storage.LastUsedAt, *key.LastUsedAt)
}

func TestAPIKeyForStorage_ToAPIKey_MigratesLegacyAuditMetadata(t *testing.T) {
	storage := &APIKeyForStorage{
		ID:        "key-id",
		Name:      "legacy-ci",
		Role:      RoleViewer,
		KeyHash:   "hash",
		KeyPrefix: "dagu_leg",
		CreatedBy: "admin-user",
	}

	key := storage.ToAPIKey()

	assert.Equal(t, APIKeyAttributionServiceAccount, key.AttributionClass)
	assert.Equal(t, "api_key:key-id", key.ServiceAccountID)
	assert.Equal(t, "legacy-ci", key.ServiceAccountName)
	assert.True(t, key.MigratedAsServiceAccount)
	assert.ElementsMatch(t, []APIKeySurface{APIKeySurfaceREST, APIKeySurfaceMCP}, key.AllowedSurfaces)
	assert.True(t, HasAPIKeySurface(key.AllowedSurfaces, APIKeySurfaceREST))
	assert.True(t, HasAPIKeySurface(key.AllowedSurfaces, APIKeySurfaceMCP))
}

func TestAPIKeySurfaceNormalization_DoesNotDefaultInvalidStoredValues(t *testing.T) {
	key := NormalizeAPIKeyMetadata(&APIKey{
		ID:              "key-id",
		Name:            "corrupt-key",
		AllowedSurfaces: []APIKeySurface{APIKeySurface("unknown_surface")},
	})

	assert.Equal(t, []APIKeySurface{APIKeySurface("unknown_surface")}, key.AllowedSurfaces)
	assert.False(t, HasAPIKeySurface(key.AllowedSurfaces, APIKeySurfaceREST))
	assert.False(t, HasAPIKeySurface(key.AllowedSurfaces, APIKeySurfaceMCP))
}

func TestAPIKeySurfaceNormalization_KeepsValidSurfacesWhenMixedWithInvalid(t *testing.T) {
	key := NormalizeAPIKeyMetadata(&APIKey{
		ID: "key-id",
		AllowedSurfaces: []APIKeySurface{
			APIKeySurfaceMCP,
			APIKeySurface("unknown_surface"),
			APIKeySurfaceMCP,
		},
	})

	assert.Equal(t, []APIKeySurface{APIKeySurfaceMCP, APIKeySurface("unknown_surface")}, key.AllowedSurfaces)
	assert.False(t, HasAPIKeySurface(key.AllowedSurfaces, APIKeySurfaceREST))
	assert.True(t, HasAPIKeySurface(key.AllowedSurfaces, APIKeySurfaceMCP))
}

func TestUserForAPIKeyAttribution(t *testing.T) {
	workspaceAccess := &WorkspaceAccess{
		All: false,
		Grants: []WorkspaceGrant{{
			Workspace: "prod",
			Role:      RoleOperator,
		}},
	}
	namespaceGrants := []NamespaceGrant{{NamespaceID: "namespace-a", Role: RoleManager}}
	apiKey := &APIKey{
		ID:                 "key-id",
		Name:               "deploy-key",
		Role:               RoleDeveloper,
		WorkspaceAccess:    workspaceAccess,
		NamespaceGrants:    namespaceGrants,
		AttributionClass:   APIKeyAttributionServiceAccount,
		ServiceAccountID:   "svc-id",
		ServiceAccountName: "deploy",
	}

	user, ok := UserForAPIKeyAttribution(apiKey)

	require.True(t, ok)
	assert.Equal(t, "svc-id", user.ID)
	assert.Equal(t, "deploy", user.Username)
	assert.Equal(t, RoleDeveloper, user.Role)
	assert.Equal(t, workspaceAccess, user.WorkspaceAccess)
	require.NotSame(t, workspaceAccess, user.WorkspaceAccess)
	assert.Equal(t, namespaceGrants, user.NamespaceGrants)
}

func TestAPIKey_ToStorage_ToAPIKey_Roundtrip(t *testing.T) {
	now := time.Now().UTC()
	original := &APIKey{
		ID:          "key-id",
		Name:        "roundtrip-key",
		Description: "Roundtrip test",
		Role:        RoleOperator,
		KeyHash:     "secret-hash",
		KeyDigest:   "sha256:v1:roundtrip",
		KeyPrefix:   "dagu_rnd",
		CreatedAt:   now,
		UpdatedAt:   now,
		CreatedBy:   "creator",
		AllowedSurfaces: []APIKeySurface{
			APIKeySurfaceMCP,
		},
		AttributionClass: APIKeyAttributionUserOwned,
		OwnerUserID:      "owner-id",
		OwnerUsername:    "alice",
		NamespaceGrants:  []NamespaceGrant{{NamespaceID: "namespace-a", Role: RoleOperator}},
	}

	// Convert to storage and back
	storage := original.ToStorage()
	recovered := storage.ToAPIKey()

	assert.Equal(t, original.ID, recovered.ID)
	assert.Equal(t, original.Name, recovered.Name)
	assert.Equal(t, original.Description, recovered.Description)
	assert.Equal(t, original.Role, recovered.Role)
	assert.Equal(t, original.KeyHash, recovered.KeyHash)
	assert.Equal(t, original.KeyDigest, recovered.KeyDigest)
	assert.Equal(t, original.KeyPrefix, recovered.KeyPrefix)
	assert.Equal(t, original.CreatedAt, recovered.CreatedAt)
	assert.Equal(t, original.UpdatedAt, recovered.UpdatedAt)
	assert.Equal(t, original.CreatedBy, recovered.CreatedBy)
	assert.Equal(t, original.LastUsedAt, recovered.LastUsedAt)
	assert.Equal(t, original.AttributionClass, recovered.AttributionClass)
	assert.Equal(t, original.OwnerUserID, recovered.OwnerUserID)
	assert.Equal(t, original.OwnerUsername, recovered.OwnerUsername)
	assert.ElementsMatch(t, original.AllowedSurfaces, recovered.AllowedSurfaces)
	assert.Equal(t, original.NamespaceGrants, recovered.NamespaceGrants)
}

func TestAPIKey_JSONSerialization(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second) // Truncate for JSON round-trip
	key := &APIKey{
		ID:          "key-id",
		Name:        "json-key",
		Description: "JSON test",
		Role:        RoleAdmin,
		KeyHash:     "should-be-excluded",
		KeyDigest:   "sha256:v1:should-also-be-excluded",
		KeyPrefix:   "dagu_jsn",
		CreatedAt:   now,
		UpdatedAt:   now,
		CreatedBy:   "creator",
	}

	// Serialize to JSON
	data, err := json.Marshal(key)
	require.NoError(t, err)

	// KeyHash should NOT be in the JSON (json:"-" tag)
	jsonStr := string(data)
	assert.NotContains(t, jsonStr, "should-be-excluded")
	assert.NotContains(t, jsonStr, "key_hash")

	// Deserialize back
	var recovered APIKey
	err = json.Unmarshal(data, &recovered)
	require.NoError(t, err)

	assert.Equal(t, key.ID, recovered.ID)
	assert.Equal(t, key.Name, recovered.Name)
	assert.Equal(t, key.Description, recovered.Description)
	assert.Equal(t, key.Role, recovered.Role)
	assert.Equal(t, key.KeyPrefix, recovered.KeyPrefix)
	assert.Empty(t, recovered.KeyHash, "KeyHash should not be deserialized")
}

func TestAPIKeyForStorage_JSONSerialization(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second) // Truncate for JSON round-trip
	storage := &APIKeyForStorage{
		ID:          "key-id",
		Name:        "storage-key",
		Description: "Storage test",
		Role:        RoleManager,
		KeyHash:     "included-hash",
		KeyDigest:   "sha256:v1:included-digest",
		KeyPrefix:   "dagu_str",
		CreatedAt:   now,
		UpdatedAt:   now,
		CreatedBy:   "admin",
	}

	// Serialize to JSON
	data, err := json.Marshal(storage)
	require.NoError(t, err)

	// KeyHash SHOULD be in the JSON for storage
	jsonStr := string(data)
	assert.Contains(t, jsonStr, "included-hash")
	assert.Contains(t, jsonStr, "key_hash")
	assert.Contains(t, jsonStr, "sha256:v1:included-digest")
	assert.Contains(t, jsonStr, "key_digest")

	// Deserialize back
	var recovered APIKeyForStorage
	err = json.Unmarshal(data, &recovered)
	require.NoError(t, err)

	assert.Equal(t, storage.ID, recovered.ID)
	assert.Equal(t, storage.Name, recovered.Name)
	assert.Equal(t, storage.Role, recovered.Role)
	assert.Equal(t, storage.KeyHash, recovered.KeyHash)
	assert.Equal(t, storage.KeyDigest, recovered.KeyDigest)
}

// An API key without namespace grants is stored as before namespaces existed.
func TestAPIKeyForStorage_OmitsEmptyNamespaceGrants(t *testing.T) {
	key, err := NewAPIKey("key", "", RoleViewer, "hash", "dagu_abc", "creator")
	require.NoError(t, err)
	data, err := json.Marshal(key.ToStorage())
	require.NoError(t, err)
	assert.NotContains(t, string(data), "namespace_grants")
}
func TestAPIKey_NilLastUsedAt(t *testing.T) {
	key := &APIKey{
		ID:        "key-id",
		Name:      "nil-lastused",
		Role:      RoleViewer,
		KeyHash:   "hash",
		KeyPrefix: "dagu_nil",
		CreatedBy: "creator",
	}

	// LastUsedAt is nil by default
	assert.Nil(t, key.LastUsedAt)

	// Convert to storage and back
	storage := key.ToStorage()
	assert.Nil(t, storage.LastUsedAt)

	recovered := storage.ToAPIKey()
	assert.Nil(t, recovered.LastUsedAt)
}

func TestNewAPIKey_GeneratesUniqueIDs(t *testing.T) {
	ids := make(map[string]bool)
	for range 100 {
		key, err := NewAPIKey("test", "", RoleViewer, "hash", "prefix", "creator")
		require.NoError(t, err)
		assert.False(t, ids[key.ID], "ID should be unique")
		ids[key.ID] = true
	}
}

func TestAPIKeySurfaceA2A_IsOptInOnly(t *testing.T) {
	assert.True(t, ValidAPIKeySurface(APIKeySurfaceA2A))
	assert.False(t, HasAPIKeySurface(nil, APIKeySurfaceA2A))
	assert.False(t, HasAPIKeySurface(DefaultAPIKeySurfaces(), APIKeySurfaceA2A))
	assert.True(t, HasAPIKeySurface([]APIKeySurface{APIKeySurfaceA2A}, APIKeySurfaceA2A))
	assert.False(t, HasAPIKeySurface([]APIKeySurface{APIKeySurfaceA2A}, APIKeySurfaceREST))
}
