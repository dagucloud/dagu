// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	apigen "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/service/namespaceaccess"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockSyncService struct {
	publishFn        func(ctx context.Context, itemID string) (*gitsync.SyncResult, error)
	publishAllFn     func(ctx context.Context, message string, itemIDs, deleteIDs []string) (*gitsync.SyncResult, error)
	getStatusFn      func(context.Context) (*gitsync.OverallStatus, error)
	forgetFn         func(ctx context.Context, itemIDs []string) ([]string, error)
	cleanupFn        func(ctx context.Context) ([]string, error)
	deleteFn         func(ctx context.Context, itemID, message string, force bool) error
	deleteBatchFn    func(ctx context.Context, itemIDs []string, message string, force bool) ([]string, error)
	deleteAllMissing func(ctx context.Context, message string) ([]string, error)
	moveFn           func(ctx context.Context, oldID, newID, message string, force bool) error
	getSyncItemDiff  func(ctx context.Context, itemID string) (*gitsync.SyncItemDiff, error)
	publishChanges   func(ctx context.Context, changes gitsync.ChangeSet) (*gitsync.ChangeResult, error)
	discardErr       error
	planned          []gitsync.PlannedItem
}

func (m *mockSyncService) Items(context.Context, []gitsync.ItemSelector) ([]gitsync.ItemView, error) {
	return nil, nil
}

func (m *mockSyncService) PlanChanges(context.Context, gitsync.ChangeSet) (*gitsync.ChangePlan, error) {
	return &gitsync.ChangePlan{Items: m.planned}, nil
}

func (m *mockSyncService) PublishChanges(ctx context.Context, changes gitsync.ChangeSet) (*gitsync.ChangeResult, error) {
	if m.publishChanges != nil {
		return m.publishChanges(ctx, changes)
	}
	return &gitsync.ChangeResult{}, nil
}

func (m *mockSyncService) DiscardItems(context.Context, []gitsync.ItemRevision, bool) ([]gitsync.PlannedItem, error) {
	return m.planned, nil
}

func (m *mockSyncService) PreviewPull(context.Context) (*gitsync.PullPreview, error) {
	return &gitsync.PullPreview{}, nil
}

func (m *mockSyncService) Pull(_ context.Context) (*gitsync.SyncResult, error) {
	return &gitsync.SyncResult{Success: true}, nil
}

func (m *mockSyncService) Publish(ctx context.Context, itemID string, _ string, _ bool) (*gitsync.SyncResult, error) {
	if m.publishFn != nil {
		return m.publishFn(ctx, itemID)
	}
	return nil, nil
}

func (m *mockSyncService) PublishAll(ctx context.Context, message string, itemIDs, deleteIDs []string) (*gitsync.SyncResult, error) {
	if m.publishAllFn == nil {
		return nil, nil
	}
	return m.publishAllFn(ctx, message, itemIDs, deleteIDs)
}

func (m *mockSyncService) Discard(context.Context, string) error { return m.discardErr }

func (m *mockSyncService) Forget(ctx context.Context, itemIDs []string) ([]string, error) {
	if m.forgetFn != nil {
		return m.forgetFn(ctx, itemIDs)
	}
	return nil, nil
}

func (m *mockSyncService) Cleanup(ctx context.Context) ([]string, error) {
	if m.cleanupFn != nil {
		return m.cleanupFn(ctx)
	}
	return nil, nil
}

func (m *mockSyncService) Delete(ctx context.Context, itemID, message string, force bool) error {
	if m.deleteFn != nil {
		return m.deleteFn(ctx, itemID, message, force)
	}
	return nil
}

func (m *mockSyncService) DeleteBatch(ctx context.Context, itemIDs []string, message string, force bool) ([]string, error) {
	if m.deleteBatchFn != nil {
		return m.deleteBatchFn(ctx, itemIDs, message, force)
	}
	return nil, nil
}

func (m *mockSyncService) DeleteAllMissing(ctx context.Context, message string) ([]string, error) {
	if m.deleteAllMissing != nil {
		return m.deleteAllMissing(ctx, message)
	}
	return nil, nil
}

func (m *mockSyncService) Move(ctx context.Context, oldID, newID, message string, force bool) (*gitsync.SyncResult, error) {
	if m.moveFn != nil {
		if err := m.moveFn(ctx, oldID, newID, message, force); err != nil {
			return nil, err
		}
	}
	return &gitsync.SyncResult{Message: "moved " + oldID}, nil
}

func (m *mockSyncService) GetStatus(ctx context.Context) (*gitsync.OverallStatus, error) {
	if m.getStatusFn != nil {
		return m.getStatusFn(ctx)
	}
	return nil, nil
}

func (m *mockSyncService) GetSyncItemStatus(_ context.Context, _ string) (*gitsync.SyncItemState, error) {
	return nil, nil
}

func (m *mockSyncService) GetSyncItemDiff(ctx context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
	if m.getSyncItemDiff != nil {
		return m.getSyncItemDiff(ctx, itemID)
	}
	return nil, nil
}

func (m *mockSyncService) GetConfig(_ context.Context) (*gitsync.Config, error) { return nil, nil }

func (m *mockSyncService) UpdateConfig(_ context.Context, update func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	cfg := &gitsync.Config{}
	if err := update(cfg); err != nil {
		return nil, nil, err
	}
	return cfg, nil, nil
}

func (m *mockSyncService) TestConnection(_ context.Context) (*gitsync.ConnectionResult, error) {
	return nil, nil
}

func (m *mockSyncService) FileRules(_ context.Context) (*dagfiles.Rules, error) {
	return nil, gitsync.ErrNotEnabled
}

func (m *mockSyncService) FilesChanged(context.Context) {}

type syncAuthService struct{ AuthService }

func newSyncAPIForTest(syncSvc SyncService) *API {
	return &API{
		config: &config.Config{
			Server: config.Server{
				Permissions: map[config.Permission]bool{
					config.PermissionWriteDAGs: true,
				},
			},
		},
		syncService: syncSvc,
	}
}

func TestSyncAuthorizationPolicy(t *testing.T) {
	t.Parallel()

	a := newSyncAPIForTest(&mockSyncService{})
	a.authService = syncAuthService{}
	tests := []struct {
		name      string
		user      *auth.User
		read      bool
		write     bool
		admin     bool
		unauthErr error
	}{
		{name: "admin", user: &auth.User{Role: auth.RoleAdmin, WorkspaceAccess: auth.AllWorkspaceAccess()}, read: true, write: true, admin: true},
		{name: "manager", user: &auth.User{Role: auth.RoleManager, WorkspaceAccess: auth.AllWorkspaceAccess()}, read: true, write: true},
		{name: "developer", user: &auth.User{Role: auth.RoleDeveloper, WorkspaceAccess: auth.AllWorkspaceAccess()}, read: true, write: true},
		{name: "operator", user: &auth.User{Role: auth.RoleOperator, WorkspaceAccess: auth.AllWorkspaceAccess()}, read: true},
		{name: "viewer", user: &auth.User{Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess()}, read: true},
		{
			name: "scoped developer",
			user: &auth.User{
				Role: auth.RoleViewer,
				WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
					{Workspace: "ops", Role: auth.RoleDeveloper},
				}},
			},
		},
		{name: "unauthenticated", unauthErr: errAuthRequired},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			if test.user != nil {
				ctx = auth.WithUser(ctx, test.user)
			}

			assertSyncPermission(t, a.requireSyncRead(ctx), test.read, test.unauthErr)
			assertSyncPermission(t, a.requireSyncWrite(ctx), test.write, test.unauthErr)
			assertSyncPermission(t, a.requireAdmin(ctx), test.admin, test.unauthErr)
		})
	}
}

// Read-only mode refuses publishing but not a pull, which is how the DAGs
// change in that mode. A pull still needs a role that may edit DAGs.
func TestSyncPullInReadOnlyMode(t *testing.T) {
	t.Parallel()

	a := newSyncAPIForTest(&mockSyncService{})
	a.authService = syncAuthService{}
	a.SetGitSyncMode(true, false)
	developer := auth.WithUser(t.Context(), &auth.User{Role: auth.RoleDeveloper, WorkspaceAccess: auth.AllWorkspaceAccess()})
	operator := auth.WithUser(t.Context(), &auth.User{Role: auth.RoleOperator, WorkspaceAccess: auth.AllWorkspaceAccess()})

	_, err := a.SyncPull(developer, apigen.SyncPullRequestObject{})
	require.NoError(t, err)
	_, err = a.SyncPull(operator, apigen.SyncPullRequestObject{})
	require.ErrorIs(t, err, errInsufficientPermissions)
	_, err = a.SyncPublishAll(developer, apigen.SyncPublishAllRequestObject{})
	require.ErrorIs(t, err, errDAGWritesDisabled)
}

func assertSyncPermission(t *testing.T, err error, allowed bool, unauthErr error) {
	t.Helper()
	if allowed {
		require.NoError(t, err)
		return
	}
	if unauthErr != nil {
		require.ErrorIs(t, err, unauthErr)
		return
	}
	require.ErrorIs(t, err, errInsufficientPermissions)
}

func TestSyncHandlerAuthorization(t *testing.T) {
	t.Parallel()

	a := newSyncAPIForTest(&mockSyncService{})
	a.authService = syncAuthService{}
	allWorkspaceOperator := auth.WithUser(t.Context(), &auth.User{
		Role:            auth.RoleOperator,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
	})
	allWorkspaceDeveloper := auth.WithUser(t.Context(), &auth.User{
		Role:            auth.RoleDeveloper,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
	})
	scopedViewer := auth.WithUser(t.Context(), &auth.User{
		Role: auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
			{Workspace: "ops", Role: auth.RoleViewer},
		}},
	})

	tests := map[string]struct {
		ctx  context.Context
		call func(context.Context) error
	}{
		"get status": {ctx: scopedViewer, call: func(ctx context.Context) error {
			_, err := a.GetSyncStatus(ctx, apigen.GetSyncStatusRequestObject{})
			return err
		}},
		"get config": {ctx: scopedViewer, call: func(ctx context.Context) error {
			_, err := a.GetSyncConfig(ctx, apigen.GetSyncConfigRequestObject{})
			return err
		}},
		"get diff": {ctx: scopedViewer, call: func(ctx context.Context) error {
			_, err := a.GetSyncItemDiff(ctx, apigen.GetSyncItemDiffRequestObject{ItemId: "task"})
			return err
		}},
		"test connection": {ctx: allWorkspaceDeveloper, call: func(ctx context.Context) error {
			_, err := a.SyncTestConnection(ctx, apigen.SyncTestConnectionRequestObject{})
			return err
		}},
		"update config": {ctx: allWorkspaceDeveloper, call: func(ctx context.Context) error {
			_, err := a.UpdateSyncConfig(ctx, apigen.UpdateSyncConfigRequestObject{})
			return err
		}},
		"pull": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.SyncPull(ctx, apigen.SyncPullRequestObject{})
			return err
		}},
		"publish all": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.SyncPublishAll(ctx, apigen.SyncPublishAllRequestObject{})
			return err
		}},
		"publish item": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.PublishSyncItem(ctx, apigen.PublishSyncItemRequestObject{ItemId: "task"})
			return err
		}},
		"discard item": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.DiscardSyncItemChanges(ctx, apigen.DiscardSyncItemChangesRequestObject{ItemId: "task"})
			return err
		}},
		"forget item": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.ForgetSyncItem(ctx, apigen.ForgetSyncItemRequestObject{ItemId: "task"})
			return err
		}},
		"cleanup": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.SyncCleanup(ctx, apigen.SyncCleanupRequestObject{})
			return err
		}},
		"delete item": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.DeleteSyncItem(ctx, apigen.DeleteSyncItemRequestObject{ItemId: "task"})
			return err
		}},
		"delete missing": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.SyncDeleteMissing(ctx, apigen.SyncDeleteMissingRequestObject{})
			return err
		}},
		"delete batch": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.SyncDeleteBatch(ctx, apigen.SyncDeleteBatchRequestObject{})
			return err
		}},
		"move item": {ctx: allWorkspaceOperator, call: func(ctx context.Context) error {
			_, err := a.MoveSyncItem(ctx, apigen.MoveSyncItemRequestObject{ItemId: "task"})
			return err
		}},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, test.call(test.ctx), errInsufficientPermissions)
		})
	}
}

func TestSyncPublishAll_Validation(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for nil request body", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{})
		_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{})
		require.Error(t, err)

		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	})

	t.Run("returns 400 for empty itemIds", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{})
		_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{
				ItemIds: ptrOf([]string{}),
			},
		})
		require.Error(t, err)

		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
		assert.Contains(t, apiErr.Message, "No modified or untracked")
	})

	// A deletion is published only when named, since a disk that is not
	// mounted looks the same.
	t.Run("defaults missing item IDs to publishable items from status", func(t *testing.T) {
		t.Parallel()

		var gotIDs []string
		a := newSyncAPIForTest(&mockSyncService{
			getStatusFn: func(_ context.Context) (*gitsync.OverallStatus, error) {
				now := time.Now()
				return &gitsync.OverallStatus{
					Items: map[string]*gitsync.SyncItemState{
						"zeta":    {Status: gitsync.StatusModified, ModifiedAt: &now},
						"alpha":   {Status: gitsync.StatusUntracked, ModifiedAt: &now},
						"ignored": {Status: gitsync.StatusSynced, LastSyncedAt: &now},
						"deleted": {Status: gitsync.StatusMissing, MissingAt: &now},
					},
				}, nil
			},
			publishAllFn: func(_ context.Context, _ string, itemIDs, _ []string) (*gitsync.SyncResult, error) {
				gotIDs = itemIDs
				return &gitsync.SyncResult{
					Success:   true,
					Synced:    itemIDs,
					Timestamp: time.Now(),
				}, nil
			},
		})

		resp, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{
				Message: ptrOf("publish all publishable"),
			},
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.SyncPublishAll200JSONResponse)
		require.True(t, ok)
		assert.Equal(t, []string{"alpha", "zeta"}, gotIDs)
	})

	t.Run("missing item IDs with no publishable items", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name    string
			status  *gitsync.OverallStatus
			code    int
			message string
		}{
			{
				name: "status not read",
				status: &gitsync.OverallStatus{
					Summary:   gitsync.SummaryError,
					LastError: ptrOf("cannot read wiki directory"),
				},
				code:    http.StatusInternalServerError,
				message: "cannot read wiki directory",
			},
			{
				name: "status read with a saved error",
				status: &gitsync.OverallStatus{
					Summary:   gitsync.SummaryError,
					LastError: ptrOf("last pull failed"),
					Items:     map[string]*gitsync.SyncItemState{},
				},
				code:    http.StatusBadRequest,
				message: "No modified or untracked",
			},
		} {
			a := newSyncAPIForTest(&mockSyncService{
				getStatusFn: func(context.Context) (*gitsync.OverallStatus, error) {
					return tc.status, nil
				},
			})

			_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
				Body: &apigen.SyncPublishAllRequest{},
			})

			var apiErr *Error
			require.ErrorAs(t, err, &apiErr, tc.name)
			assert.Equal(t, tc.code, apiErr.HTTPStatus, tc.name)
			assert.Contains(t, apiErr.Message, tc.message, tc.name)
		}
	})

	t.Run("maps validation error from service to 400", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			publishAllFn: func(_ context.Context, _ string, _, _ []string) (*gitsync.SyncResult, error) {
				return nil, &gitsync.ValidationError{
					Field:   "itemIds",
					Message: "DAG \"missing\" is not tracked by git sync",
				}
			},
		})

		_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{
				ItemIds: ptrOf([]string{"missing"}),
			},
		})
		require.Error(t, err)

		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
		assert.Contains(t, apiErr.Message, "not tracked")
	})

	// A namespace's git sync that is off answers with its own message, and is
	// also gitsync.ErrNotEnabled.
	t.Run("keeps a namespace's answer for its git sync being off", func(t *testing.T) {
		t.Parallel()

		off := &Error{Code: apigen.ErrorCodeInternalError, Message: "git sync is off for namespace ops", HTTPStatus: http.StatusServiceUnavailable}
		a := newSyncAPIForTest(&mockSyncService{
			publishAllFn: func(_ context.Context, _ string, _, _ []string) (*gitsync.SyncResult, error) {
				return nil, errors.Join(off, gitsync.ErrNotEnabled)
			},
		})

		_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{ItemIds: ptrOf([]string{"etl"})},
		})

		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, off, apiErr)
	})

	t.Run("maps invalid DAG ID error from service to 400", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			publishAllFn: func(_ context.Context, _ string, _, _ []string) (*gitsync.SyncResult, error) {
				return nil, &gitsync.InvalidDAGIDError{
					DAGID:  "../etc/passwd",
					Reason: "path traversal is not allowed",
				}
			},
		})

		_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{
				ItemIds: ptrOf([]string{"../etc/passwd"}),
			},
		})
		require.Error(t, err)

		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
		assert.Contains(t, apiErr.Message, "invalid sync item ID")
	})

	t.Run("passes dag IDs to service and returns 200", func(t *testing.T) {
		t.Parallel()

		var gotMessage string
		var gotIDs, gotDeletes []string
		a := newSyncAPIForTest(&mockSyncService{
			publishAllFn: func(_ context.Context, message string, itemIDs, deleteIDs []string) (*gitsync.SyncResult, error) {
				gotMessage = message
				gotIDs = itemIDs
				gotDeletes = deleteIDs
				return &gitsync.SyncResult{
					Success:   true,
					Synced:    []string{"a"},
					Timestamp: time.Now(),
				}, nil
			},
		})

		resp, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{
				Message:       ptrOf("publish selected"),
				ItemIds:       ptrOf([]string{"b", "a"}),
				DeleteItemIds: ptrOf([]string{"c"}),
			},
		})
		require.NoError(t, err)

		_, ok := resp.(apigen.SyncPublishAll200JSONResponse)
		require.True(t, ok)
		assert.Equal(t, "publish selected", gotMessage)
		assert.Equal(t, []string{"a", "b"}, gotIDs)
		assert.Equal(t, []string{"c"}, gotDeletes)
	})

	// The items to publish default only when the request names no deletion
	// either.
	t.Run("publishes only the deletions of a request with deleteItemIds alone", func(t *testing.T) {
		t.Parallel()

		var gotIDs, gotDeletes []string
		a := newSyncAPIForTest(&mockSyncService{
			getStatusFn: func(context.Context) (*gitsync.OverallStatus, error) {
				now := time.Now()
				return &gitsync.OverallStatus{Items: map[string]*gitsync.SyncItemState{
					"edited": {Status: gitsync.StatusModified, ModifiedAt: &now},
				}}, nil
			},
			publishAllFn: func(_ context.Context, _ string, itemIDs, deleteIDs []string) (*gitsync.SyncResult, error) {
				gotIDs, gotDeletes = itemIDs, deleteIDs
				return &gitsync.SyncResult{Success: true, Deleted: deleteIDs, Timestamp: time.Now()}, nil
			},
		})

		_, err := a.SyncPublishAll(context.Background(), apigen.SyncPublishAllRequestObject{
			Body: &apigen.SyncPublishAllRequest{DeleteItemIds: ptrOf([]string{"gone"})},
		})
		require.NoError(t, err)
		assert.Empty(t, gotIDs)
		assert.Equal(t, []string{"gone"}, gotDeletes)
	})
}

func TestForgetSyncItem(t *testing.T) {
	t.Parallel()

	t.Run("returns 404 when item not found", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			forgetFn: func(_ context.Context, _ []string) ([]string, error) {
				return nil, &gitsync.DAGNotFoundError{DAGID: "missing-dag"}
			},
		})

		resp, err := a.ForgetSyncItem(context.Background(), apigen.ForgetSyncItemRequestObject{
			ItemId: "missing-dag",
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.ForgetSyncItem404JSONResponse)
		assert.True(t, ok)
	})

	t.Run("returns 400 when item cannot be forgotten", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			forgetFn: func(_ context.Context, _ []string) ([]string, error) {
				return nil, gitsync.ErrCannotForget
			},
		})

		resp, err := a.ForgetSyncItem(context.Background(), apigen.ForgetSyncItemRequestObject{
			ItemId: "synced-dag",
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.ForgetSyncItem400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "cannot be forgotten")
	})

	t.Run("returns 200 on success", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			forgetFn: func(_ context.Context, itemIDs []string) ([]string, error) {
				return itemIDs, nil
			},
		})

		resp, err := a.ForgetSyncItem(context.Background(), apigen.ForgetSyncItemRequestObject{
			ItemId: "my-dag",
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.ForgetSyncItem200JSONResponse)
		assert.True(t, ok)
	})
}

func TestSyncCleanup(t *testing.T) {
	t.Parallel()

	t.Run("returns 200 with forgotten list", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			cleanupFn: func(_ context.Context) ([]string, error) {
				return []string{"dag-a", "dag-b"}, nil
			},
		})

		resp, err := a.SyncCleanup(context.Background(), apigen.SyncCleanupRequestObject{})
		require.NoError(t, err)
		r, ok := resp.(apigen.SyncCleanup200JSONResponse)
		require.True(t, ok)
		assert.Equal(t, []string{"dag-a", "dag-b"}, r.Forgotten)
		assert.Contains(t, r.Message, "2")
	})
}

func TestDeleteSyncItem(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 when push disabled", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteFn: func(_ context.Context, _, _ string, _ bool) error {
				return gitsync.ErrPushDisabled
			},
		})

		resp, err := a.DeleteSyncItem(context.Background(), apigen.DeleteSyncItemRequestObject{
			ItemId: "my-dag",
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.DeleteSyncItem400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "push")
	})

	t.Run("returns 400 when item is untracked", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteFn: func(_ context.Context, _, _ string, _ bool) error {
				return gitsync.ErrCannotDeleteUntracked
			},
		})

		resp, err := a.DeleteSyncItem(context.Background(), apigen.DeleteSyncItemRequestObject{
			ItemId: "my-dag",
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.DeleteSyncItem400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "untracked")
	})

	t.Run("returns 404 when item not found", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteFn: func(_ context.Context, _, _ string, _ bool) error {
				return &gitsync.DAGNotFoundError{DAGID: "missing"}
			},
		})

		resp, err := a.DeleteSyncItem(context.Background(), apigen.DeleteSyncItemRequestObject{
			ItemId: "missing",
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.DeleteSyncItem404JSONResponse)
		assert.True(t, ok)
	})

	t.Run("returns 200 on success", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteFn: func(_ context.Context, _, _ string, _ bool) error {
				return nil
			},
		})

		resp, err := a.DeleteSyncItem(context.Background(), apigen.DeleteSyncItemRequestObject{
			ItemId: "my-dag",
			Body: &apigen.DeleteSyncItemJSONRequestBody{
				Message: ptrOf("remove old dag"),
				Force:   ptrOf(true),
			},
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.DeleteSyncItem200JSONResponse)
		assert.True(t, ok)
	})
}

func TestSyncDeleteMissing(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 when push disabled", func(t *testing.T) {
		t.Parallel()

		var called bool
		a := newSyncAPIForTest(&mockSyncService{
			deleteAllMissing: func(_ context.Context, _ string) ([]string, error) {
				called = true
				return nil, gitsync.ErrPushDisabled
			},
		})

		resp, err := a.SyncDeleteMissing(context.Background(), apigen.SyncDeleteMissingRequestObject{})
		require.NoError(t, err)
		assert.True(t, called, "deleteAllMissing should have been invoked")
		errResp, ok := resp.(apigen.SyncDeleteMissing400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "push")
	})

	t.Run("returns 200 with deleted list", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteAllMissing: func(_ context.Context, _ string) ([]string, error) {
				return []string{"dag-x", "dag-y"}, nil
			},
		})

		resp, err := a.SyncDeleteMissing(context.Background(), apigen.SyncDeleteMissingRequestObject{
			Body: &apigen.SyncDeleteMissingJSONRequestBody{
				Message: ptrOf("clean up"),
			},
		})
		require.NoError(t, err)
		r, ok := resp.(apigen.SyncDeleteMissing200JSONResponse)
		require.True(t, ok)
		assert.Equal(t, []string{"dag-x", "dag-y"}, r.Deleted)
		assert.Contains(t, r.Message, "2")
	})
}

func TestSyncDeleteBatch(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for nil body", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{})
		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.SyncDeleteBatch400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "itemIds")
	})

	t.Run("returns 400 for empty itemIds", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{})
		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{
			Body: &apigen.SyncDeleteBatchJSONRequestBody{
				ItemIds: []string{},
			},
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.SyncDeleteBatch400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "itemIds")
	})

	t.Run("returns 400 when push disabled", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteBatchFn: func(_ context.Context, _ []string, _ string, _ bool) ([]string, error) {
				return nil, gitsync.ErrPushDisabled
			},
		})

		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{
			Body: &apigen.SyncDeleteBatchJSONRequestBody{
				ItemIds: []string{"dag-a"},
			},
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.SyncDeleteBatch400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "push")
	})

	t.Run("returns 400 when item is untracked", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteBatchFn: func(_ context.Context, _ []string, _ string, _ bool) ([]string, error) {
				return nil, gitsync.ErrCannotDeleteUntracked
			},
		})

		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{
			Body: &apigen.SyncDeleteBatchJSONRequestBody{
				ItemIds: []string{"untracked-dag"},
			},
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.SyncDeleteBatch400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "untracked")
	})

	t.Run("returns 404 when item not found", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteBatchFn: func(_ context.Context, _ []string, _ string, _ bool) ([]string, error) {
				return nil, &gitsync.DAGNotFoundError{DAGID: "missing"}
			},
		})

		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{
			Body: &apigen.SyncDeleteBatchJSONRequestBody{
				ItemIds: []string{"missing"},
			},
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.SyncDeleteBatch404JSONResponse)
		assert.True(t, ok)
	})

	t.Run("returns 400 for validation error", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			deleteBatchFn: func(_ context.Context, _ []string, _ string, _ bool) ([]string, error) {
				return nil, &gitsync.ValidationError{
					Field:   "modified-dag",
					Message: "item has local modifications — use force to delete anyway",
				}
			},
		})

		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{
			Body: &apigen.SyncDeleteBatchJSONRequestBody{
				ItemIds: []string{"modified-dag"},
			},
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.SyncDeleteBatch400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "local modifications")
	})

	t.Run("returns 200 on success", func(t *testing.T) {
		t.Parallel()

		var gotIDs []string
		var gotMsg string
		var gotForce bool
		a := newSyncAPIForTest(&mockSyncService{
			deleteBatchFn: func(_ context.Context, itemIDs []string, message string, force bool) ([]string, error) {
				gotIDs = itemIDs
				gotMsg = message
				gotForce = force
				return []string{"dag-a", "dag-b"}, nil
			},
		})

		resp, err := a.SyncDeleteBatch(context.Background(), apigen.SyncDeleteBatchRequestObject{
			Body: &apigen.SyncDeleteBatchJSONRequestBody{
				ItemIds: []string{"dag-b", "dag-a"},
				Message: ptrOf("bulk delete"),
				Force:   ptrOf(true),
			},
		})
		require.NoError(t, err)
		r, ok := resp.(apigen.SyncDeleteBatch200JSONResponse)
		require.True(t, ok)
		assert.Equal(t, []string{"dag-a", "dag-b"}, r.Deleted)
		assert.Contains(t, r.Message, "2")
		assert.Equal(t, []string{"dag-b", "dag-a"}, gotIDs)
		assert.Equal(t, "bulk delete", gotMsg)
		assert.True(t, gotForce)
	})
}

func TestMoveSyncItem(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for nil request body", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{})
		_, err := a.MoveSyncItem(context.Background(), apigen.MoveSyncItemRequestObject{
			ItemId: "old-dag",
		})
		require.Error(t, err)
		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	})

	t.Run("returns 400 when push disabled", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			moveFn: func(_ context.Context, _, _, _ string, _ bool) error {
				return gitsync.ErrPushDisabled
			},
		})

		resp, err := a.MoveSyncItem(context.Background(), apigen.MoveSyncItemRequestObject{
			ItemId: "old-dag",
			Body: &apigen.MoveSyncItemJSONRequestBody{
				NewItemId: "new-dag",
			},
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.MoveSyncItem400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "push")
	})

	t.Run("returns 400 for validation error", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			moveFn: func(_ context.Context, _, _, _ string, _ bool) error {
				return &gitsync.ValidationError{
					Field:   "newItemId",
					Message: "cannot move across kinds",
				}
			},
		})

		resp, err := a.MoveSyncItem(context.Background(), apigen.MoveSyncItemRequestObject{
			ItemId: "old-dag",
			Body: &apigen.MoveSyncItemJSONRequestBody{
				NewItemId: "memory/new",
			},
		})
		require.NoError(t, err)
		errResp, ok := resp.(apigen.MoveSyncItem400JSONResponse)
		assert.True(t, ok)
		assert.Contains(t, errResp.Message, "cannot move across kinds")
	})

	t.Run("returns 404 when source not found", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			moveFn: func(_ context.Context, _, _, _ string, _ bool) error {
				return &gitsync.DAGNotFoundError{DAGID: "missing"}
			},
		})

		resp, err := a.MoveSyncItem(context.Background(), apigen.MoveSyncItemRequestObject{
			ItemId: "missing",
			Body: &apigen.MoveSyncItemJSONRequestBody{
				NewItemId: "new-dag",
			},
		})
		require.NoError(t, err)
		_, ok := resp.(apigen.MoveSyncItem404JSONResponse)
		assert.True(t, ok)
	})

	t.Run("returns 409 for conflict error", func(t *testing.T) {
		t.Parallel()

		a := newSyncAPIForTest(&mockSyncService{
			moveFn: func(_ context.Context, _, _, _ string, _ bool) error {
				return &gitsync.ConflictError{
					DAGID:         "old-dag",
					RemoteCommit:  "abc123",
					RemoteAuthor:  "alice",
					RemoteMessage: "conflicting change",
				}
			},
		})

		resp, err := a.MoveSyncItem(context.Background(), apigen.MoveSyncItemRequestObject{
			ItemId: "old-dag",
			Body: &apigen.MoveSyncItemJSONRequestBody{
				NewItemId: "new-dag",
			},
		})
		require.NoError(t, err)
		conflictResp, ok := resp.(apigen.MoveSyncItem409JSONResponse)
		assert.True(t, ok)
		assert.Equal(t, "old-dag", conflictResp.ItemId)
	})

	t.Run("returns 200 on success", func(t *testing.T) {
		t.Parallel()

		var gotOld, gotNew, gotMsg string
		var gotForce bool
		a := newSyncAPIForTest(&mockSyncService{
			moveFn: func(_ context.Context, oldID, newID, message string, force bool) error {
				gotOld = oldID
				gotNew = newID
				gotMsg = message
				gotForce = force
				return nil
			},
		})

		resp, err := a.MoveSyncItem(context.Background(), apigen.MoveSyncItemRequestObject{
			ItemId: "old-dag",
			Body: &apigen.MoveSyncItemJSONRequestBody{
				NewItemId: "new-dag",
				Message:   ptrOf("rename workflow"),
				Force:     ptrOf(true),
			},
		})
		require.NoError(t, err)
		assert.Equal(t, apigen.MoveSyncItem200JSONResponse{Message: "moved old-dag"}, resp)
		assert.Equal(t, "old-dag", gotOld)
		assert.Equal(t, "new-dag", gotNew)
		assert.Equal(t, "rename workflow", gotMsg)
		assert.True(t, gotForce)
	})
}

func TestToAPISyncItems_IncludesPath(t *testing.T) {
	t.Parallel()

	now := time.Now()
	states := map[string]*gitsync.SyncItemState{
		"alpha": {
			Status:        gitsync.StatusModified,
			FileExtension: ".yml",
			ModifiedAt:    &now,
		},
		"reports/monthly": {
			Status:     gitsync.StatusUntracked,
			ModifiedAt: &now,
		},
		"docs/operations/deploy": {
			Status:        gitsync.StatusSynced,
			Kind:          gitsync.SyncItemKindWikiPage,
			FileExtension: ".MD",
			ModifiedAt:    &now,
		},
		"docs/.attachments/guides/deploy/logo.png": {
			Status:     gitsync.StatusSynced,
			Kind:       gitsync.SyncItemKindWikiPageAsset,
			ModifiedAt: &now,
		},
		"scripts/run.sh": {
			Status:     gitsync.StatusSynced,
			Kind:       gitsync.SyncItemKindFile,
			ModifiedAt: &now,
		},
		"calendars/jp": {
			Status:        gitsync.StatusSynced,
			Kind:          gitsync.SyncItemKindCalendar,
			FileExtension: ".yaml",
			ModifiedAt:    &now,
		},
	}

	apiItems := toAPISyncItems(states)
	require.Len(t, apiItems, 6)

	assert.Equal(t, "alpha", apiItems[0].ItemId)
	assert.Equal(t, "alpha.yml", apiItems[0].FilePath)
	assert.Equal(t, "alpha.yml", apiItems[0].DisplayName)

	assert.Equal(t, "calendars/jp", apiItems[1].ItemId)
	assert.Equal(t, "calendars/jp.yaml", apiItems[1].FilePath)
	assert.Equal(t, apigen.SyncItemKindCalendar, apiItems[1].Kind)

	// Asset IDs already carry their extension; the path passes through.
	assert.Equal(t, "docs/.attachments/guides/deploy/logo.png", apiItems[2].ItemId)
	assert.Equal(t, "docs/.attachments/guides/deploy/logo.png", apiItems[2].FilePath)
	assert.Equal(t, apigen.SyncItemKindDocAsset, apiItems[2].Kind)

	assert.Equal(t, "docs/operations/deploy", apiItems[3].ItemId)
	assert.Equal(t, "docs/operations/deploy.MD", apiItems[3].FilePath)
	assert.Equal(t, apigen.SyncItemKindDoc, apiItems[3].Kind)

	assert.Equal(t, "reports/monthly", apiItems[4].ItemId)
	assert.Equal(t, "reports/monthly.yaml", apiItems[4].FilePath)
	assert.Equal(t, apigen.SyncItemKindDag, apiItems[4].Kind)

	assert.Equal(t, "scripts/run.sh", apiItems[5].ItemId)
	assert.Equal(t, "scripts/run.sh", apiItems[5].FilePath)
	assert.Equal(t, apigen.SyncItemKindFile, apiItems[5].Kind)
}

func TestGetSyncItemDiffPreservesBinarySizeAvailability(t *testing.T) {
	t.Parallel()

	zero := int64(0)
	localExecutable := true
	remoteExecutable := false
	a := newSyncAPIForTest(&mockSyncService{
		getSyncItemDiff: func(_ context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
			return &gitsync.SyncItemDiff{
				ItemID:           itemID,
				Kind:             gitsync.SyncItemKindWikiPageAsset,
				Status:           gitsync.StatusModified,
				Binary:           true,
				LocalSize:        &zero,
				RemoteDeleted:    true,
				LocalExecutable:  &localExecutable,
				RemoteExecutable: &remoteExecutable,
			}, nil
		},
	})

	resp, err := a.GetSyncItemDiff(context.Background(), apigen.GetSyncItemDiffRequestObject{
		ItemId: "docs/.attachments/guide/empty.bin",
	})
	require.NoError(t, err)
	diff, ok := resp.(apigen.GetSyncItemDiff200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, diff.LocalSize)
	assert.Zero(t, *diff.LocalSize)
	assert.Nil(t, diff.RemoteSize)
	require.NotNil(t, diff.RemoteDeleted)
	assert.True(t, *diff.RemoteDeleted)
	assert.Equal(t, &localExecutable, diff.LocalExecutable)
	assert.Equal(t, &remoteExecutable, diff.RemoteExecutable)
}

// Everyone with a role in a namespace reads the diffs of its git sync, but
// the content of its base config only with the role that the base config
// itself needs.
func TestSyncItemDiffOfBaseConfig(t *testing.T) {
	t.Parallel()

	a := newSyncAPIForTest(&mockSyncService{
		getSyncItemDiff: func(_ context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
			return &gitsync.SyncItemDiff{ItemID: itemID, Kind: gitsync.SyncItemKindForID(itemID)}, nil
		},
	})
	a.authService = syncAuthService{}

	for _, err := range syncItemDiffErrors(t, a, auth.RoleViewer, "etl") {
		require.NoError(t, err)
	}
	for _, err := range syncItemDiffErrors(t, a, auth.RoleViewer, "base") {
		require.ErrorIs(t, err, errInsufficientPermissions)
	}
	for _, err := range syncItemDiffErrors(t, a, auth.RoleDeveloper, "base") {
		require.NoError(t, err)
	}
}

// The folder that the default namespace syncs holds the files of the
// namespaces that migration made, so the viewer role that migration gave there
// to a user of one workspace does not open git sync, as in v2.
func TestSyncReadWithFallbackGrant(t *testing.T) {
	t.Parallel()

	a := newSyncAPIForTest(&mockSyncService{})
	a.authService = syncAuthService{}
	def := namespace.Namespace{ID: "default-id", Name: namespace.DefaultName}
	scope := withNamespaceScope(t.Context(), namespaceaccess.Access{Namespace: def, Role: auth.RoleViewer})
	user := func(grants ...auth.NamespaceGrant) *auth.User {
		return &auth.User{Role: auth.RoleViewer, WorkspaceAccess: &auth.WorkspaceAccess{}, NamespaceGrants: grants}
	}

	fallback := auth.NamespaceGrant{NamespaceID: def.ID, Role: auth.RoleViewer, Fallback: true}
	_, err := a.GetSyncStatus(auth.WithUser(scope, user(fallback)), apigen.GetSyncStatusRequestObject{})
	require.ErrorIs(t, err, errInsufficientPermissions)
	_, err = a.GetSyncItemDiff(auth.WithUser(scope, user(fallback)), apigen.GetSyncItemDiffRequestObject{ItemId: "etl"})
	require.ErrorIs(t, err, errInsufficientPermissions)

	granted := auth.NamespaceGrant{NamespaceID: def.ID, Role: auth.RoleViewer}
	require.NoError(t, a.requireSyncRead(auth.WithUser(scope, user(granted))))
}

// Everyone with a role in a namespace sees the names of its new files, but
// reads the text of one only with the right to edit DAGs, which a server
// that only pulls keeps. That holds until the file is synced, also while it
// is in conflict with a file that a pull brought to its path.
func TestSyncItemDiffOfNewFile(t *testing.T) {
	t.Parallel()

	const itemID = "scripts/load.sh"
	a := newSyncAPIForTest(&mockSyncService{
		getStatusFn: func(context.Context) (*gitsync.OverallStatus, error) {
			return &gitsync.OverallStatus{
				Enabled: true,
				Items: map[string]*gitsync.SyncItemState{
					itemID: {Kind: gitsync.SyncItemKindFile, Status: gitsync.StatusUntracked},
				},
				NewFiles: &gitsync.NewFiles{SameName: [][]string{{"scripts/deploy", "scripts/deploy.yaml"}}},
			}, nil
		},
		getSyncItemDiff: func(_ context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
			return &gitsync.SyncItemDiff{
				ItemID: itemID, Kind: gitsync.SyncItemKindFile, Status: gitsync.StatusConflict, NeverSynced: true, LocalContent: "echo secret",
			}, nil
		},
	})
	a.authService = syncAuthService{}
	a.dagWritesDisabled.Store(true)

	viewer := withNamespaceScope(t.Context(), namespaceaccess.Access{Namespace: namespace.Namespace{Name: "ops"}, Role: auth.RoleViewer})
	resp, err := a.GetSyncStatus(viewer, apigen.GetSyncStatusRequestObject{})
	require.NoError(t, err)
	status := resp.(apigen.GetSyncStatus200JSONResponse)
	require.Len(t, status.Items, 1)
	assert.Equal(t, itemID, status.Items[0].ItemId)
	assert.Equal(t, &apigen.SyncNewFiles{SameName: &[][]string{{"scripts/deploy", "scripts/deploy.yaml"}}}, status.NewFiles)
	for _, err := range syncItemDiffErrors(t, a, auth.RoleViewer, itemID) {
		require.ErrorIs(t, err, errInsufficientPermissions)
	}
	for _, err := range syncItemDiffErrors(t, a, auth.RoleDeveloper, itemID) {
		require.NoError(t, err)
	}
}

// syncItemDiffErrors reads the diff of itemID with role in a namespace, over
// REST and for MCP, and returns the errors of both.
func syncItemDiffErrors(t *testing.T, a *API, role auth.Role, itemID string) []error {
	t.Helper()
	ctx := withNamespaceScope(t.Context(), namespaceaccess.Access{Namespace: namespace.Namespace{Name: "ops"}, Role: role})
	_, restErr := a.GetSyncItemDiff(ctx, apigen.GetSyncItemDiffRequestObject{ItemId: itemID})
	_, mcpErr := a.SyncItemDiffData(ctx, itemID)
	return []error{restErr, mcpErr}
}

func TestToAPISyncResultIncludesDeletedItems(t *testing.T) {
	t.Parallel()

	result := toAPISyncResult(&gitsync.SyncResult{
		Success:   true,
		Deleted:   []string{"scripts/run.sh"},
		Timestamp: time.Now(),
	})

	require.NotNil(t, result.Deleted)
	assert.Equal(t, []string{"scripts/run.sh"}, *result.Deleted)
}

func TestToAPISyncResultNamesWhatRenamesLeave(t *testing.T) {
	t.Parallel()

	result := toAPISyncResult(&gitsync.SyncResult{
		NotSuspended: []string{"team/report"},
		LeftWebhooks: []gitsync.LeftWebhook{{From: "etl", To: "nightly"}},
	})

	assert.Equal(t, &[]string{"team/report"}, result.NotSuspended)
	assert.Equal(t, &[]apigen.SyncLeftWebhook{{From: "etl", To: "nightly"}}, result.LeftWebhooks)
	assert.Nil(t, toAPISyncResult(&gitsync.SyncResult{}).LeftWebhooks)
}

// configSyncService keeps the settings that UpdateConfig saves, and
// returns warnings with them.
type configSyncService struct {
	mockSyncService
	cfg      gitsync.Config
	warnings []string
}

func (s *configSyncService) GetConfig(context.Context) (*gitsync.Config, error) {
	cfg := s.cfg
	return &cfg, nil
}

func (s *configSyncService) UpdateConfig(_ context.Context, update func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	cfg := s.cfg
	if err := update(&cfg); err != nil {
		return nil, nil, err
	}
	s.cfg = cfg
	return &cfg, s.warnings, nil
}

// A server without a sync service has git_sync in config.yaml turn it off,
// so its settings say they come from there.
func TestSyncConfigWithoutService(t *testing.T) {
	t.Parallel()
	resp, err := newSyncAPIForTest(nil).GetSyncConfig(t.Context(), apigen.GetSyncConfigRequestObject{})
	require.NoError(t, err)
	cfg := resp.(apigen.GetSyncConfig200JSONResponse)
	assert.False(t, cfg.Enabled)
	assert.Equal(t, apigen.SyncConfigResponseSourceConfig, cfg.Source)
}

// Settings without an authentication type sync without credentials, and
// the response leaves auth out rather than name an empty type.
func TestSyncConfigWithoutAuth(t *testing.T) {
	t.Parallel()
	svc := &configSyncService{cfg: gitsync.Config{Enabled: true, Repository: "https://github.com/acme/dags.git", Branch: "main"}}
	resp, err := newSyncAPIForTest(svc).GetSyncConfig(t.Context(), apigen.GetSyncConfigRequestObject{})
	require.NoError(t, err)
	assert.Nil(t, resp.(apigen.GetSyncConfig200JSONResponse).Auth)
}

// A save that succeeded answers 200 with the settings, and with warnings
// only when it left something undone.
func TestSyncConfigUpdateWarnings(t *testing.T) {
	t.Parallel()
	svc := &configSyncService{cfg: gitsync.Config{Enabled: true, Repository: "https://github.com/acme/dags.git", Branch: "main"}}
	a := newSyncAPIForTest(svc)
	update := apigen.UpdateSyncConfigRequestObject{Body: &apigen.UpdateSyncConfigJSONRequestBody{Path: new("ops")}}

	resp, err := a.UpdateSyncConfig(t.Context(), update)
	require.NoError(t, err)
	assert.Nil(t, resp.(apigen.UpdateSyncConfig200JSONResponse).Warnings)

	const warning = "the settings are saved, but these files that git_sync synced to the default namespace could not be removed: ops/etl.yaml (permission denied); delete them, or retry: the next git_sync pull removes them"
	svc.warnings = []string{warning}
	resp, err = a.UpdateSyncConfig(t.Context(), update)
	require.NoError(t, err)
	saved := resp.(apigen.UpdateSyncConfig200JSONResponse)
	assert.Equal(t, "ops", *saved.Path)
	require.NotNil(t, saved.Warnings)
	assert.Equal(t, []string{warning}, *saved.Warnings)
}

// An auto-sync interval beyond a year would overflow the sync's timer once
// saved, so the update is refused and nothing is saved.
func TestSyncConfigIntervalBound(t *testing.T) {
	t.Parallel()
	svc := &configSyncService{cfg: gitsync.Config{Enabled: true, Repository: "https://github.com/acme/dags.git", Branch: "main"}}
	a := newSyncAPIForTest(svc)
	update := func(interval int) error {
		_, err := a.UpdateSyncConfig(t.Context(), apigen.UpdateSyncConfigRequestObject{
			Body: &apigen.UpdateSyncConfigJSONRequestBody{
				AutoSync: &apigen.SyncAutoSyncConfig{Enabled: true, Interval: interval},
			},
		})
		return err
	}

	for _, interval := range []int{-1, maxAutoSyncIntervalSeconds + 1, math.MaxInt} {
		err := update(interval)
		var apiErr *Error
		require.ErrorAs(t, err, &apiErr, "interval %d", interval)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
		assert.Contains(t, apiErr.Message, "from 0 to 31536000 seconds")
		assert.Zero(t, svc.cfg.AutoSync.Interval)
	}

	require.NoError(t, update(maxAutoSyncIntervalSeconds))
	assert.Equal(t, maxAutoSyncIntervalSeconds, svc.cfg.AutoSync.Interval)
	require.NoError(t, update(0))
	assert.Zero(t, svc.cfg.AutoSync.Interval)
}

// git_sync's repository URL may carry a token. Responses show the URL
// without it, and an update that sends the URL back as shown keeps the URL
// that carries it.
func TestSyncConfigHidesURLCredentials(t *testing.T) {
	t.Parallel()
	const repo = "https://ci:s3cret@github.com/acme/dags.git"
	const shown = "https://github.com/acme/dags.git"
	svc := &configSyncService{cfg: gitsync.Config{Enabled: true, Repository: repo, Branch: "main"}}
	svc.getStatusFn = func(context.Context) (*gitsync.OverallStatus, error) {
		return &gitsync.OverallStatus{Enabled: true, Repository: repo}, nil
	}
	a := newSyncAPIForTest(svc)

	got, err := a.GetSyncConfig(t.Context(), apigen.GetSyncConfigRequestObject{})
	require.NoError(t, err)
	assert.Equal(t, shown, *got.(apigen.GetSyncConfig200JSONResponse).Repository)
	status, err := a.GetSyncStatus(t.Context(), apigen.GetSyncStatusRequestObject{})
	require.NoError(t, err)
	assert.Equal(t, shown, *status.(apigen.GetSyncStatus200JSONResponse).Repository)

	updated, err := a.UpdateSyncConfig(t.Context(), apigen.UpdateSyncConfigRequestObject{
		Body: &apigen.UpdateSyncConfigJSONRequestBody{Repository: new(shown), Path: new("dags")},
	})
	require.NoError(t, err)
	assert.Equal(t, shown, *updated.(apigen.UpdateSyncConfig200JSONResponse).Repository)
	assert.Equal(t, repo, svc.cfg.Repository)
	assert.Equal(t, "dags", svc.cfg.Path)

	_, err = a.UpdateSyncConfig(t.Context(), apigen.UpdateSyncConfigRequestObject{
		Body: &apigen.UpdateSyncConfigJSONRequestBody{Repository: new("https://github.com/acme/ops.git")},
	})
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/acme/ops.git", svc.cfg.Repository)
}

// A write refused while a changed sync path waits for its pull answers 409,
// which a client retries, with the service's text.
func TestSyncWritesWaitForPathPull(t *testing.T) {
	t.Parallel()
	pending := fmt.Errorf("the sync path changed to %q and a pull of it is running; retry once it finishes: %w",
		"ops", gitsync.ErrPullPending)
	a := newSyncAPIForTest(&mockSyncService{
		publishFn: func(context.Context, string) (*gitsync.SyncResult, error) { return nil, pending },
		publishAllFn: func(context.Context, string, []string, []string) (*gitsync.SyncResult, error) {
			return nil, pending
		},
		deleteFn: func(context.Context, string, string, bool) error { return pending },
		deleteBatchFn: func(context.Context, []string, string, bool) ([]string, error) {
			return nil, pending
		},
		deleteAllMissing: func(context.Context, string) ([]string, error) { return nil, pending },
		moveFn:           func(context.Context, string, string, string, bool) error { return pending },
		discardErr:       pending,
	})
	ctx := context.Background()

	_, err := a.DiscardSyncItemChanges(ctx, apigen.DiscardSyncItemChangesRequestObject{ItemId: "etl"})
	discard, ok := errors.AsType[*Error](err)
	require.True(t, ok, "error = %v", err)
	assert.Equal(t, &Error{Code: apigen.ErrorCodeConflict, Message: pending.Error(), HTTPStatus: http.StatusConflict}, discard)
	publish, err := a.PublishSyncItem(ctx, apigen.PublishSyncItemRequestObject{ItemId: "etl"})
	require.NoError(t, err)
	assert.Equal(t, apigen.PublishSyncItem409JSONResponse{ItemId: "etl", Message: pending.Error()}, publish)
	publishAll, err := a.SyncPublishAll(ctx, apigen.SyncPublishAllRequestObject{
		Body: &apigen.SyncPublishAllRequest{ItemIds: &[]string{"etl"}},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.SyncPublishAll409JSONResponse{Code: apigen.ErrorCodeConflict, Message: pending.Error()}, publishAll)
	deleted, err := a.DeleteSyncItem(ctx, apigen.DeleteSyncItemRequestObject{ItemId: "etl"})
	require.NoError(t, err)
	assert.Equal(t, apigen.DeleteSyncItem409JSONResponse{Code: apigen.ErrorCodeConflict, Message: pending.Error()}, deleted)
	batch, err := a.SyncDeleteBatch(ctx, apigen.SyncDeleteBatchRequestObject{
		Body: &apigen.SyncDeleteBatchJSONRequestBody{ItemIds: []string{"etl"}},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.SyncDeleteBatch409JSONResponse{Code: apigen.ErrorCodeConflict, Message: pending.Error()}, batch)
	missing, err := a.SyncDeleteMissing(ctx, apigen.SyncDeleteMissingRequestObject{})
	require.NoError(t, err)
	assert.Equal(t, apigen.SyncDeleteMissing409JSONResponse{Code: apigen.ErrorCodeConflict, Message: pending.Error()}, missing)
	moved, err := a.MoveSyncItem(ctx, apigen.MoveSyncItemRequestObject{
		ItemId: "etl", Body: &apigen.MoveSyncItemJSONRequestBody{NewItemId: "load"},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.MoveSyncItem409JSONResponse{ItemId: "etl", Message: pending.Error()}, moved)
}
