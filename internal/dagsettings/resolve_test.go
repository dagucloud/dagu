// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagsettings_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveProfile(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	prof, err := profile.New(profile.CreateInput{Name: "prod"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prof))
	settings, err := dagsettings.New(dagsettings.UpdateInput{
		DAGName: "example",
		Profile: "prod",
	}, time.Now())
	require.NoError(t, err)
	require.NoError(t, settingsStore.Upsert(ctx, settings))

	resolved, err := dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.NoError(t, err)
	assert.Equal(t, "prod", resolved)
}

func TestResolveProfileMissingSettingsReturnsEmpty(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	resolved, err := dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.NoError(t, err)
	assert.Empty(t, resolved)
}

func TestResolveProfileNamespaceDefaultWithoutProfileStoreReturnsEmpty(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)

	resolved, err := dagsettings.ResolveProfile(ctx, settingsStore, nil, "example")
	require.NoError(t, err)
	assert.Empty(t, resolved)
}

func TestResolveProfileDAGDefaultWithoutProfileStoreReturnsUnavailable(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)

	settings, err := dagsettings.New(dagsettings.UpdateInput{
		DAGName: "example",
		Profile: "prod",
	}, time.Now())
	require.NoError(t, err)
	require.NoError(t, settingsStore.Upsert(ctx, settings))

	_, err = dagsettings.ResolveProfile(ctx, settingsStore, nil, "example")
	require.ErrorIs(t, err, dagsettings.ErrProfileStoreUnavailable)
}

func TestResolveProfileReturnsDisabledProfileError(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	prof, err := profile.New(profile.CreateInput{Name: "prod"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, prof.SetStatus(profile.StatusDisabled, "test", time.Now()))
	require.NoError(t, profileStore.Create(ctx, prof))
	settings, err := dagsettings.New(dagsettings.UpdateInput{
		DAGName: "example",
		Profile: "prod",
	}, time.Now())
	require.NoError(t, err)
	require.NoError(t, settingsStore.Upsert(ctx, settings))

	_, err = dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.ErrorIs(t, err, profile.ErrDisabled)
}

func TestResolveProfileDAGDefaultWinsOverNamespaceDefault(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	local, err := profile.New(profile.CreateInput{Name: "local"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, local))
	prod, err := profile.New(profile.CreateInput{Name: "prod"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prod))

	settings, err := dagsettings.New(dagsettings.UpdateInput{
		DAGName: "example",
		Profile: "local",
	}, time.Now())
	require.NoError(t, err)
	require.NoError(t, settingsStore.Upsert(ctx, settings))

	defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Now())
	require.NoError(t, err)
	defaults.DefaultProfile = "prod"
	require.NoError(t, profileStore.Create(ctx, defaults))

	resolved, err := dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.NoError(t, err)
	assert.Equal(t, "local", resolved)
}

func TestResolveProfileUsesNamespaceDefault(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	prod, err := profile.New(profile.CreateInput{Name: "prod"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prod))
	defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Now())
	require.NoError(t, err)
	defaults.DefaultProfile = "prod"
	require.NoError(t, profileStore.Create(ctx, defaults))

	resolved, err := dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.NoError(t, err)
	assert.Equal(t, "prod", resolved)
}

func TestResolveProfileEmptyNamespaceDefaultReturnsEmpty(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, defaults))

	resolved, err := dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.NoError(t, err)
	assert.Empty(t, resolved)
}

func TestResolveProfileReturnsStaleNamespaceDefaultProfileError(t *testing.T) {
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	settingsStore, err := store.NewDAGSettingsStore(backend.Collection("dag-settings"))
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Now())
	require.NoError(t, err)
	defaults.DefaultProfile = "prod"
	require.NoError(t, profileStore.Create(ctx, defaults))

	_, err = dagsettings.ResolveProfile(ctx, settingsStore, profileStore, "example")
	require.ErrorIs(t, err, profile.ErrNotFound)

	var refErr *dagsettings.ProfileReferenceError
	require.True(t, errors.As(err, &refErr))
	assert.Equal(t, "prod", refErr.Name)
}
