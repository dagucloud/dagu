// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

// newServiceAccountStores opens n stores over one backend, as n processes
// sharing the data directory do.
func newServiceAccountStores(n int) []*store.ServiceAccountStore {
	backend := testutil.NewMemoryBackend()
	stores := make([]*store.ServiceAccountStore, n)
	for i := range stores {
		stores[i] = store.NewServiceAccountStore(
			backend.Collection(persis.CollectionServiceAccounts),
			backend.Lock(persis.CollectionServiceAccounts),
		)
	}
	return stores
}

func newServiceAccountStore() *store.ServiceAccountStore {
	return newServiceAccountStores(1)[0]
}

func newServiceAccount(name string) *auth.ServiceAccount {
	now := time.Now().UTC().Truncate(time.Second)
	return &auth.ServiceAccount{
		ID:        "id-" + name,
		Name:      name,
		Role:      auth.RoleOperator,
		CreatedAt: now,
		CreatedBy: "admin",
		UpdatedAt: now,
	}
}

func TestServiceAccountCreate(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	account := newServiceAccount("ci-bot")
	account.Name = "  ci-bot  "
	account.Description = "deploys"
	account.WorkspaceAccess = auth.AllWorkspaceAccess()
	account.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p1", Role: auth.RoleDeveloper}}

	require.NoError(t, s.Create(ctx, account))

	got, err := s.GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, "ci-bot", got.Name)
	assert.Equal(t, account, got)
}

func TestServiceAccountCreateInvalid(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*auth.ServiceAccount)
		want   error
	}{
		{"BlankName", func(a *auth.ServiceAccount) { a.Name = "   " }, auth.ErrInvalidServiceAccountName},
		{"LongName", func(a *auth.ServiceAccount) { a.Name = strings.Repeat("é", 65) }, auth.ErrInvalidServiceAccountName},
		{"LongDescription", func(a *auth.ServiceAccount) {
			a.Description = strings.Repeat("é", 501)
		}, auth.ErrInvalidServiceAccountDescription},
		{"AdminGrant", func(a *auth.ServiceAccount) {
			a.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p1", Role: auth.RoleAdmin}}
		}, auth.ErrInvalidNamespaceGrant},
		{"NoRole", func(a *auth.ServiceAccount) { a.Role = "" }, auth.ErrInvalidWorkspaceAccess},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := newServiceAccount("ci")
			tt.mutate(account)
			assert.ErrorIs(t, newServiceAccountStore().Create(context.Background(), account), tt.want)
		})
	}
}

// Two processes that create the same account learn which one stored it:
// the other is refused for the ID, even though the name matches too.
func TestServiceAccountCreateIDTaken(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	require.NoError(t, stores[0].Create(ctx, newServiceAccount("ci")))

	assert.ErrorIs(t, stores[1].Create(ctx, newServiceAccount("ci")), auth.ErrServiceAccountIDTaken)
}

// The ID is checked before the name, also when another account has the name.
func TestServiceAccountCreateIDTakenBeforeName(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	require.NoError(t, s.Create(ctx, newServiceAccount("ci")))
	require.NoError(t, s.Create(ctx, newServiceAccount("build")))

	account := newServiceAccount("ci")
	account.Name = "build"
	assert.ErrorIs(t, s.Create(ctx, account), auth.ErrServiceAccountIDTaken)
}

// A name stored by one process is taken for another, ignoring case.
func TestServiceAccountCreateNameTaken(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	require.NoError(t, stores[0].Create(ctx, newServiceAccount("ci-bot")))

	dupe := newServiceAccount("CI-Bot")
	assert.ErrorIs(t, stores[1].Create(ctx, dupe), auth.ErrServiceAccountNameTaken)
}

// An account whose record file cannot be read may hold the name, so a create
// is refused rather than risk a duplicate. The file backend's listing skips
// such a file, which a check over that listing would miss.
func TestServiceAccountCreateUnreadableAccount(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	backend := file.NewBackend(config.PathsConfig{DataDir: dataDir})
	s := store.NewServiceAccountStore(
		backend.Collection(persis.CollectionServiceAccounts),
		backend.Lock(persis.CollectionServiceAccounts),
	)
	require.NoError(t, s.Create(ctx, newServiceAccount("ci")))
	corruptPath := filepath.Join(dataDir, "service-accounts", "id-ci.json")
	require.NoError(t, os.WriteFile(corruptPath, []byte("{"), 0o600))

	dupe := newServiceAccount("ci")
	dupe.ID = "id-dupe"
	require.ErrorIs(t, s.Create(ctx, dupe), persis.ErrCorrupt)
	_, err := s.GetByID(ctx, dupe.ID)
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}

// CreateMissing skips an account whose ID is stored, and numbers a name that
// a stored or earlier account has, ignoring case, within 64 characters.
func TestServiceAccountCreateMissing(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	require.NoError(t, s.Create(ctx, newServiceAccount("ci")))
	long := strings.Repeat("é", 64)
	require.NoError(t, s.Create(ctx, newServiceAccount(long)))

	stored := newServiceAccount("ci")
	stored.Name = "other"
	second := newServiceAccount("CI")
	second.ID = "id-second"
	third := newServiceAccount("ci")
	third.ID = "id-third"
	cut := newServiceAccount(long)
	cut.ID = "id-cut"
	require.NoError(t, s.CreateMissing(ctx, []*auth.ServiceAccount{stored, second, third, cut}))

	names := map[string]string{}
	list, err := s.List(ctx)
	require.NoError(t, err)
	for _, account := range list {
		names[account.ID] = account.Name
	}
	assert.Equal(t, map[string]string{
		"id-ci":      "ci",
		"id-" + long: long,
		"id-second":  "CI-2",
		"id-third":   "ci-3",
		"id-cut":     strings.Repeat("é", 62) + "-2",
	}, names)
}

func TestServiceAccountGetByIDNotFound(t *testing.T) {
	_, err := newServiceAccountStore().GetByID(context.Background(), "missing")
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}

func TestServiceAccountList(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(t, s.Create(ctx, newServiceAccount(name)))
	}

	list, err := s.List(ctx)
	require.NoError(t, err)
	names := make([]string, 0, len(list))
	for _, account := range list {
		names = append(names, account.Name)
	}
	assert.ElementsMatch(t, []string{"a", "b", "c"}, names)
}

func TestServiceAccountUpdate(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	account := newServiceAccount("ci")
	require.NoError(t, s.Create(ctx, account))

	account.Description = "nightly"
	account.Disabled = true
	account.Role = auth.RoleViewer
	account.WorkspaceAccess = &auth.WorkspaceAccess{}
	account.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p1", Role: auth.RoleManager}}
	require.NoError(t, s.Update(ctx, account))

	got, err := s.GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, account, got)
}

func TestServiceAccountUpdateNotFound(t *testing.T) {
	err := newServiceAccountStore().Update(context.Background(), newServiceAccount("ci"))
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}

// Modify changes the account as stored when it writes: a write by another
// process after mutate read the account makes mutate run again on the
// newer account, and an error from mutate stores nothing.
func TestServiceAccountModify(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	account := newServiceAccount("ci")
	require.NoError(t, stores[0].Create(ctx, account))
	require.NoError(t, stores[0].Create(ctx, newServiceAccount("deploy")))

	var seen []auth.Role
	got, err := stores[0].Modify(ctx, account.ID, func(stored *auth.ServiceAccount) error {
		seen = append(seen, stored.Role)
		if len(seen) == 1 {
			other := *stored
			other.Role = auth.RoleAdmin
			require.NoError(t, stores[1].Update(ctx, &other))
		}
		stored.Description = "nightly"
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []auth.Role{auth.RoleOperator, auth.RoleAdmin}, seen)
	assert.Equal(t, auth.RoleAdmin, got.Role)
	stored, err := stores[0].GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, got, stored)
	assert.Equal(t, "nightly", stored.Description)

	refused := errors.New("refused")
	_, err = stores[0].Modify(ctx, account.ID, func(stored *auth.ServiceAccount) error {
		stored.Description = "changed"
		return refused
	})
	require.ErrorIs(t, err, refused)
	_, err = stores[0].Modify(ctx, account.ID, func(stored *auth.ServiceAccount) error {
		stored.Name = "DEPLOY"
		return nil
	})
	require.ErrorIs(t, err, auth.ErrServiceAccountNameTaken)
	after, err := stores[0].GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, stored, after)

	_, err = stores[0].Modify(ctx, "missing", func(*auth.ServiceAccount) error { return nil })
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}

func TestServiceAccountRename(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	account := newServiceAccount("ci")
	other := newServiceAccount("deploy")
	require.NoError(t, s.Create(ctx, account))
	require.NoError(t, s.Create(ctx, other))

	other.Name = "CI"
	require.ErrorIs(t, s.Update(ctx, other), auth.ErrServiceAccountNameTaken)

	// A change of case alone keeps the account's own name.
	account.Name = "CI"
	require.NoError(t, s.Update(ctx, account))

	account.Name = "build"
	require.NoError(t, s.Update(ctx, account))
	reuse := newServiceAccount("ci")
	reuse.ID = "id-reuse"
	assert.NoError(t, s.Create(ctx, reuse))
}

func TestServiceAccountDelete(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	account := newServiceAccount("ci")
	require.NoError(t, s.Create(ctx, account))

	require.NoError(t, s.Delete(ctx, account.ID, nil))

	_, err := s.GetByID(ctx, account.ID)
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
	assert.ErrorIs(t, s.Delete(ctx, account.ID, nil), auth.ErrServiceAccountNotFound)
	assert.NoError(t, s.Create(ctx, newServiceAccount("ci")))
}

// A key added to an account holds back another process's delete of the
// account until it is stored, so the delete then removes it too.
func TestServiceAccountAddKeyHoldsDelete(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	s, other := stores[0], stores[1]
	account := newServiceAccount("ci")
	require.NoError(t, s.Create(ctx, account))

	var deleteErr error
	require.NoError(t, s.AddKey(ctx, account.ID, func(ctx context.Context, got *auth.ServiceAccount, _ func() error) error {
		assert.Equal(t, account.Name, got.Name)
		waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		deleteErr = other.Delete(waitCtx, account.ID, nil)
		return nil
	}))
	require.ErrorIs(t, deleteErr, context.DeadlineExceeded, "the delete waits for the key")

	refused := errors.New("refused")
	assert.ErrorIs(t, s.AddKey(ctx, account.ID, func(context.Context, *auth.ServiceAccount, func() error) error { return refused }), refused)
	assert.ErrorIs(t, s.AddKey(ctx, "missing", func(context.Context, *auth.ServiceAccount, func() error) error { return nil }),
		auth.ErrServiceAccountNotFound)
}

// A key added after a Modify read the account makes the Modify read it
// again, so a check in mutate sees the key.
func TestServiceAccountAddKeyConflictsModify(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	account := newServiceAccount("ci")
	require.NoError(t, stores[0].Create(ctx, account))

	runs := 0
	_, err := stores[0].Modify(ctx, account.ID, func(stored *auth.ServiceAccount) error {
		if runs++; runs == 1 {
			require.NoError(t, stores[1].AddKey(ctx, account.ID,
				func(context.Context, *auth.ServiceAccount, func() error) error { return nil }))
		}
		stored.Description = "nightly"
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 2, runs)
}

// A key added while the clock is not ahead of the account's last write still
// changes the account, so a Modify that read it before the key conflicts.
func TestServiceAccountAddKeyAdvancesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	account := newServiceAccount("ci")
	account.UpdatedAt = time.Now().UTC().Add(time.Hour)
	require.NoError(t, s.Create(ctx, account))

	require.NoError(t, s.AddKey(ctx, account.ID,
		func(context.Context, *auth.ServiceAccount, func() error) error { return nil }))

	stored, err := s.GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.True(t, stored.UpdatedAt.After(account.UpdatedAt), "stored %s, before %s", stored.UpdatedAt, account.UpdatedAt)
}

// A delete keeps the account when its keys cannot be deleted, and holds back
// another process's key add from the deletion of the keys to the deletion of
// the account, so no key outlives its account.
func TestServiceAccountDeleteHoldsAddKey(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	s, other := stores[0], stores[1]
	account := newServiceAccount("ci")
	require.NoError(t, s.Create(ctx, account))

	failKeys := errors.New("keys not deleted")
	require.ErrorIs(t, s.Delete(ctx, account.ID, func(context.Context, string) error { return failKeys }), failKeys)
	_, err := s.GetByID(ctx, account.ID)
	require.NoError(t, err, "the account stays while its keys do")

	var addErr error
	added := false
	require.NoError(t, s.Delete(ctx, account.ID, func(ctx context.Context, id string) error {
		assert.Equal(t, account.ID, id)
		waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		addErr = other.AddKey(waitCtx, account.ID, func(context.Context, *auth.ServiceAccount, func() error) error {
			added = true
			return nil
		})
		return nil
	}))
	require.ErrorIs(t, addErr, context.DeadlineExceeded, "the key add waits for the delete")
	assert.False(t, added)
	assert.ErrorIs(t, other.AddKey(ctx, account.ID, func(context.Context, *auth.ServiceAccount, func() error) error { return nil }),
		auth.ErrServiceAccountNotFound)
}

// An account left with no role by the removal is deleted after its keys.
// When its keys cannot be deleted, it keeps its grant, so that the removal
// run again finds it.
func TestServiceAccountRemoveNamespaceGrants(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	both := newServiceAccount("both")
	both.NamespaceGrants = []auth.NamespaceGrant{
		{NamespaceID: "p1", Role: auth.RoleDeveloper},
		{NamespaceID: "p2", Role: auth.RoleViewer},
	}
	only := newServiceAccount("only")
	only.Role = auth.RoleViewer
	only.WorkspaceAccess = &auth.WorkspaceAccess{}
	only.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p1", Role: auth.RoleOperator}}
	require.NoError(t, s.Create(ctx, both))
	require.NoError(t, s.Create(ctx, only))

	failKeys := errors.New("keys not deleted")
	_, err := s.RemoveNamespaceGrants(ctx, "p1", func(context.Context, string) error { return failKeys })
	require.ErrorIs(t, err, failKeys)
	got, err := s.GetByID(ctx, only.ID)
	require.NoError(t, err)
	assert.Equal(t, only.NamespaceGrants, got.NamespaceGrants)

	var keysOf []string
	deleted, err := s.RemoveNamespaceGrants(ctx, "p1", func(_ context.Context, id string) error {
		keysOf = append(keysOf, id)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, deleted, 1)
	assert.Equal(t, only.ID, deleted[0].ID)

	got, err = s.GetByID(ctx, both.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.NamespaceGrant{{NamespaceID: "p2", Role: auth.RoleViewer}}, got.NamespaceGrants)
	_, err = s.GetByID(ctx, only.ID)
	require.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
	assert.Equal(t, []string{only.ID}, keysOf)
}

// A removal that fails after it deleted an account still returns that
// account, so the caller can record its deletion.
func TestServiceAccountRemoveNamespaceGrantsPartial(t *testing.T) {
	ctx := context.Background()
	s := newServiceAccountStore()
	for _, name := range []string{"first", "second"} {
		account := newServiceAccount(name)
		account.Role = auth.RoleViewer
		account.WorkspaceAccess = &auth.WorkspaceAccess{}
		account.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p1", Role: auth.RoleOperator}}
		require.NoError(t, s.Create(ctx, account))
	}

	failKeys := errors.New("keys not deleted")
	var keysOf []string
	deleted, err := s.RemoveNamespaceGrants(ctx, "p1", func(_ context.Context, id string) error {
		keysOf = append(keysOf, id)
		if len(keysOf) > 1 {
			return failKeys
		}
		return nil
	})
	require.ErrorIs(t, err, failKeys)
	require.Len(t, deleted, 1)
	assert.Equal(t, keysOf[0], deleted[0].ID)
	_, err = s.GetByID(ctx, keysOf[0])
	require.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}

// Another process's write of an account whose keys are being deleted, as
// one that would give it a role, waits until the account is gone, so an
// account never survives the deletion of its keys.
func TestServiceAccountRemoveNamespaceGrantsHoldsWrites(t *testing.T) {
	ctx := context.Background()
	stores := newServiceAccountStores(2)
	s, other := stores[0], stores[1]
	account := newServiceAccount("only")
	account.Role = auth.RoleViewer
	account.WorkspaceAccess = &auth.WorkspaceAccess{}
	account.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p1", Role: auth.RoleOperator}}
	require.NoError(t, s.Create(ctx, account))

	var updateErr, deleteErr error
	_, err := s.RemoveNamespaceGrants(ctx, "p1", func(ctx context.Context, _ string) error {
		granted := *account
		granted.NamespaceGrants = append(granted.NamespaceGrants, auth.NamespaceGrant{NamespaceID: "p2", Role: auth.RoleViewer})
		wait := func(write func(ctx context.Context) error) error {
			waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			return write(waitCtx)
		}
		updateErr = wait(func(ctx context.Context) error { return other.Update(ctx, &granted) })
		deleteErr = wait(func(ctx context.Context) error { return other.Delete(ctx, account.ID, nil) })
		return nil
	})
	require.NoError(t, err)

	require.ErrorIs(t, updateErr, context.DeadlineExceeded, "the update waits for the deletion")
	require.ErrorIs(t, deleteErr, context.DeadlineExceeded, "the delete waits for the deletion")
	_, err = s.GetByID(ctx, account.ID)
	require.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}
