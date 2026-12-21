// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package secret

import (
	"context"
	"testing"
	"time"

	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReferenceResolver_ResolvesDaguManagedValue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	sec, err := New(CreateInput{
		Workspace:    "payments",
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, sec, &WriteValueInput{
		Value:     "managed-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "payments")
	value, err := resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.NoError(t, err)
	assert.Equal(t, "managed-secret", value)
}

func TestReferenceResolver_DoesNotResolveAcrossWorkspaces(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	sec, err := New(CreateInput{
		Workspace:    "ops",
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, sec, &WriteValueInput{
		Value:     "managed-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "payments")
	_, err = resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestReferenceResolver_ResolvesGlobalFallbackForNamedWorkspace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	sec, err := New(CreateInput{
		Workspace:    GlobalWorkspace,
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, sec, &WriteValueInput{
		Value:     "global-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "payments")
	value, err := resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.NoError(t, err)
	assert.Equal(t, "global-secret", value)
}

func TestReferenceResolver_WorkspaceSecretOverridesGlobalSecret(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)

	globalSec, err := New(CreateInput{
		Workspace:    GlobalWorkspace,
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, globalSec, &WriteValueInput{
		Value:     "global-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	workspaceSec, err := New(CreateInput{
		Workspace:    "payments",
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, workspaceSec, &WriteValueInput{
		Value:     "workspace-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "payments")
	value, err := resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.NoError(t, err)
	assert.Equal(t, "workspace-secret", value)
}

// A namespace's resolver reads the namespace's own secret of a ref and never
// one a workspace holds.
func TestNamespaceReferenceResolver_SkipsWorkspaces(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	create := func(workspace, ref, value string) {
		t.Helper()
		sec, err := New(CreateInput{Workspace: workspace, Ref: ref, ProviderType: ProviderDaguManaged, CreatedBy: "alice"}, now)
		require.NoError(t, err)
		require.NoError(t, store.Create(ctx, sec, &WriteValueInput{Value: value, CreatedBy: "alice", CreatedAt: now}))
	}
	create(GlobalWorkspace, "prod/db-password", "namespace-secret")
	create("payments", "prod/db-password", "workspace-secret")
	create("payments", "prod/api-token", "workspace-token")

	resolver := NewNamespaceReferenceResolver(store)
	value, err := resolver.ResolveReference(ctx, secretref.Ref{Name: "DB_PASSWORD", Ref: "prod/db-password"})
	require.NoError(t, err)
	assert.Equal(t, "namespace-secret", value)
	_, err = resolver.ResolveReference(ctx, secretref.Ref{Name: "API_TOKEN", Ref: "prod/api-token"})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestReferenceResolver_UnlabelledDAGUsesGlobalScope(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	sec, err := New(CreateInput{
		Workspace:    GlobalWorkspace,
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, sec, &WriteValueInput{
		Value:     "global-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "")
	value, err := resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.NoError(t, err)
	assert.Equal(t, "global-secret", value)
}

func TestReferenceResolver_DisabledWorkspaceSecretBlocksGlobalFallback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)

	globalSec, err := New(CreateInput{
		Workspace:    GlobalWorkspace,
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, store.Create(ctx, globalSec, &WriteValueInput{
		Value:     "global-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	workspaceSec, err := New(CreateInput{
		Workspace:    "payments",
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	workspaceSec.Status = StatusDisabled
	require.NoError(t, store.Create(ctx, workspaceSec, &WriteValueInput{
		Value:     "workspace-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "payments")
	_, err = resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.ErrorIs(t, err, ErrDisabled)
}

func TestReferenceResolver_FailsClosedForDisabledSecret(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	sec, err := New(CreateInput{
		Workspace:    "payments",
		Ref:          "prod/db-password",
		ProviderType: ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	sec.Status = StatusDisabled
	require.NoError(t, store.Create(ctx, sec, &WriteValueInput{
		Value:     "managed-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))

	resolver := NewReferenceResolver(store, "payments")
	_, err = resolver.ResolveReference(ctx, secretref.Ref{
		Name: "DB_PASSWORD",
		Ref:  "prod/db-password",
	})
	require.ErrorIs(t, err, ErrDisabled)
}

// A ref that starts with "ai/" resolves as any other ref, from the
// workspace scope and through the global fallback.
func TestReferenceResolver_ResolvesAIRefs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemoryStoreForTest()
	now := time.Date(2026, 5, 14, 1, 2, 3, 0, time.UTC)
	stored := []struct{ workspace, ref string }{
		{GlobalWorkspace, "ai/endpoint/anthropic"},
		{"payments", "ai/endpoint/local"},
	}
	for _, s := range stored {
		sec, err := New(CreateInput{
			Workspace:    s.workspace,
			Ref:          s.ref,
			ProviderType: ProviderDaguManaged,
			CreatedBy:    "admin",
		}, now)
		require.NoError(t, err)
		require.NoError(t, store.Create(ctx, sec, &WriteValueInput{
			Value:     "provider-key",
			CreatedBy: "admin",
			CreatedAt: now,
		}))
	}

	resolver := NewReferenceResolver(store, "payments")
	for _, s := range stored {
		r := secretref.Ref{Name: "K", Ref: s.ref}

		value, err := resolver.ResolveReference(ctx, r)
		require.NoError(t, err, s.ref)
		assert.Equal(t, "provider-key", value)

		_, value, err = resolver.ReadReference(ctx, r)
		require.NoError(t, err, s.ref)
		assert.Equal(t, "provider-key", value)

		require.NoError(t, resolver.CheckReferenceAccessibility(ctx, r), s.ref)
	}
}
