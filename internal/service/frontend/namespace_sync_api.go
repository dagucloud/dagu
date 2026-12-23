// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// namespaceSyncService serves the git sync of a namespace other than the
// default one to the namespace's API. Each call reaches the sync the namespace
// runs at that moment, which a save of its settings replaces.
type namespaceSyncService struct {
	syncs     *namespaceSyncs
	namespace namespace.Namespace
}

var _ apiv1.SyncService = namespaceSyncService{}

// use calls fn with the namespace's service while no save or stop replaces
// it, or returns why the namespace's git sync does not run.
func (s namespaceSyncService) use(fn func(gitsync.Service) error) error {
	running, err := s.syncs.lookup(s.namespace)
	if err != nil {
		return err
	}
	running.ops.RLock()
	defer running.ops.RUnlock()
	switch {
	case running.stopped:
		return errSyncUnready(s.namespace)
	case running.err != nil:
		return s.notRunning(running.err)
	case running.svc == nil:
		return &syncOffError{apiErr: &apiv1.Error{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       api.ErrorCodeInternalError,
			Message: fmt.Sprintf("git sync is off for namespace %s: an admin sets its repository and turns it on in the namespace's git sync settings",
				s.namespace.Name),
		}}
	}
	return fn(running.svc)
}

// syncOffError is the error for a call to a namespace's git sync while it is
// off. The API answers it with its 503, and it is gitsync.ErrNotEnabled to
// callers that leave an off git sync out, as git sync off for the server is.
type syncOffError struct {
	apiErr *apiv1.Error
}

func (e *syncOffError) Error() string { return e.apiErr.Error() }

func (e *syncOffError) Unwrap() []error { return []error{e.apiErr, gitsync.ErrNotEnabled} }

// notRunning is the error for a call to an enabled git sync that does not
// run because of err: 409 when its settings conflict with another sync's.
func (s namespaceSyncService) notRunning(err error) *apiv1.Error {
	if _, ok := errors.AsType[*gitsync.ValidationError](err); ok {
		return &apiv1.Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	}
	return &apiv1.Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    fmt.Sprintf("git sync of namespace %s does not run: %v", s.namespace.Name, err),
	}
}

// call returns what fn returns for the namespace's service.
func call[T any](s namespaceSyncService, fn func(gitsync.Service) (T, error)) (T, error) {
	var result T
	err := s.use(func(svc gitsync.Service) (err error) {
		result, err = fn(svc)
		return err
	})
	return result, err
}

// GetStatus returns the status of the namespace's git sync. A sync that is
// on but does not run reports why as its error.
func (s namespaceSyncService) GetStatus(ctx context.Context) (*gitsync.OverallStatus, error) {
	running, err := s.syncs.lookup(s.namespace)
	if err != nil {
		return nil, err
	}
	running.ops.RLock()
	defer running.ops.RUnlock()
	if running.stopped {
		return nil, errSyncUnready(s.namespace)
	}
	if running.svc != nil {
		return running.svc.GetStatus(ctx)
	}
	status := &gitsync.OverallStatus{}
	if running.err != nil {
		settings := s.syncs.settingsOf(s.namespace)
		message := s.notRunning(running.err).Message
		status.Enabled = true
		status.Repository = settings.Repository
		status.Branch = settings.Branch
		status.Summary = gitsync.SummaryError
		status.LastError = &message
	}
	return status, nil
}

// GetConfig returns the namespace's git sync settings, empty when it has
// none.
func (s namespaceSyncService) GetConfig(context.Context) (*gitsync.Config, error) {
	if _, err := s.syncs.lookup(s.namespace); err != nil {
		return nil, err
	}
	return s.syncs.settingsOf(s.namespace), nil
}

// UpdateConfig applies update to the namespace's stored git sync settings,
// saves the result, and applies it at once.
func (s namespaceSyncService) UpdateConfig(ctx context.Context, update func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	return s.syncs.save(ctx, s.namespace, storedUpdate(update))
}

// storedUpdate returns update followed by the checks of settings that a
// namespace keeps with its other settings. Their credentials are kept there,
// so their SSH key is the key itself, never a file on the server.
func storedUpdate(update func(*gitsync.Config) error) func(*gitsync.Config) error {
	return func(cfg *gitsync.Config) error {
		if err := update(cfg); err != nil {
			return err
		}
		if cfg.Auth.SSHKeyPath != "" {
			return &gitsync.ValidationError{Field: "auth.sshKeyPath",
				Message: "a namespace's git sync takes its SSH key as auth.sshKey, kept encrypted with its settings; only git_sync in config.yaml reads a key file on the server"}
		}
		if cfg.Enabled {
			switch {
			case cfg.Auth.Type == gitsync.AuthTypeToken && cfg.Auth.Token == "":
				return &gitsync.ValidationError{Field: "auth.token", Message: "token authentication needs a token: give auth.token"}
			case cfg.Auth.Type == gitsync.AuthTypeSSH && cfg.Auth.SSHKey == "":
				return &gitsync.ValidationError{Field: "auth.sshKey", Message: "SSH authentication needs a key: give auth.sshKey, the private key in PEM form"}
			}
		}
		return nil
	}
}

// TestConnection tests the namespace's repository with its settings, also
// while its git sync does not run.
func (s namespaceSyncService) TestConnection(ctx context.Context) (*gitsync.ConnectionResult, error) {
	running, err := s.syncs.lookup(s.namespace)
	if err != nil {
		return nil, err
	}
	// The service only reaches the repository; it touches no file.
	paths := running.stores.Paths
	return gitsync.NewService(s.syncs.settingsOf(s.namespace), paths.DAGsDir, "", "", paths.StateDir,
		gitsync.WithTokenSource(s.syncs.tokenSource(s.namespace.Name))).TestConnection(ctx)
}

func (s namespaceSyncService) Pull(ctx context.Context) (*gitsync.SyncResult, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.SyncResult, error) { return svc.Pull(ctx) })
}

func (s namespaceSyncService) Publish(ctx context.Context, itemID, message string, force bool) (*gitsync.SyncResult, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.SyncResult, error) {
		return svc.Publish(ctx, itemID, message, force)
	})
}

func (s namespaceSyncService) PublishAll(ctx context.Context, message string, itemIDs []string) (*gitsync.SyncResult, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.SyncResult, error) {
		return svc.PublishAll(ctx, message, itemIDs)
	})
}

func (s namespaceSyncService) Items(ctx context.Context, selectors []gitsync.ItemSelector) ([]gitsync.ItemView, error) {
	return call(s, func(svc gitsync.Service) ([]gitsync.ItemView, error) { return svc.Items(ctx, selectors) })
}

func (s namespaceSyncService) PlanChanges(ctx context.Context, changes gitsync.ChangeSet) (*gitsync.ChangePlan, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.ChangePlan, error) { return svc.PlanChanges(ctx, changes) })
}

func (s namespaceSyncService) PublishChanges(ctx context.Context, changes gitsync.ChangeSet) (*gitsync.ChangeResult, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.ChangeResult, error) { return svc.PublishChanges(ctx, changes) })
}

func (s namespaceSyncService) DiscardItems(ctx context.Context, items []gitsync.ItemRevision, dryRun bool) ([]gitsync.PlannedItem, error) {
	return call(s, func(svc gitsync.Service) ([]gitsync.PlannedItem, error) { return svc.DiscardItems(ctx, items, dryRun) })
}

func (s namespaceSyncService) PreviewPull(ctx context.Context) (*gitsync.PullPreview, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.PullPreview, error) { return svc.PreviewPull(ctx) })
}

func (s namespaceSyncService) Discard(ctx context.Context, itemID string) error {
	return s.use(func(svc gitsync.Service) error { return svc.Discard(ctx, itemID) })
}

func (s namespaceSyncService) Forget(ctx context.Context, itemIDs []string) ([]string, error) {
	return call(s, func(svc gitsync.Service) ([]string, error) { return svc.Forget(ctx, itemIDs) })
}

func (s namespaceSyncService) Cleanup(ctx context.Context) ([]string, error) {
	return call(s, func(svc gitsync.Service) ([]string, error) { return svc.Cleanup(ctx) })
}

func (s namespaceSyncService) Delete(ctx context.Context, itemID, message string, force bool) error {
	return s.use(func(svc gitsync.Service) error { return svc.Delete(ctx, itemID, message, force) })
}

func (s namespaceSyncService) DeleteBatch(ctx context.Context, itemIDs []string, message string, force bool) ([]string, error) {
	return call(s, func(svc gitsync.Service) ([]string, error) {
		return svc.DeleteBatch(ctx, itemIDs, message, force)
	})
}

func (s namespaceSyncService) DeleteAllMissing(ctx context.Context, message string) ([]string, error) {
	return call(s, func(svc gitsync.Service) ([]string, error) { return svc.DeleteAllMissing(ctx, message) })
}

func (s namespaceSyncService) Move(ctx context.Context, oldID, newID, message string, force bool) (*gitsync.SyncResult, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.SyncResult, error) {
		return svc.Move(ctx, oldID, newID, message, force)
	})
}

func (s namespaceSyncService) GetSyncItemStatus(ctx context.Context, itemID string) (*gitsync.SyncItemState, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.SyncItemState, error) {
		return svc.GetSyncItemStatus(ctx, itemID)
	})
}

func (s namespaceSyncService) GetSyncItemDiff(ctx context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
	return call(s, func(svc gitsync.Service) (*gitsync.SyncItemDiff, error) {
		return svc.GetSyncItemDiff(ctx, itemID)
	})
}

// checkedGitSync is git_sync's service while namespaces are on. A change of
// its settings is kept with the default namespace's settings, as a namespace's
// is, and is refused when git_sync in config.yaml sets them or the git sync
// of a namespace would conflict with it.
type checkedGitSync struct {
	gitsync.Service
	namespaces *namespaceSyncs
}

func (g checkedGitSync) UpdateConfig(ctx context.Context, update func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	cfg, err := g.namespaces.saveGitSync(ctx, g.Service, storedUpdate(update))
	return cfg, nil, err
}

// gitSyncAPI is git_sync's service as the API takes it while namespaces are
// off. A change of its settings is kept with the default namespace's
// settings, as while namespaces are on, and is refused while git_sync in
// config.yaml sets them.
type gitSyncAPI struct {
	gitsync.Service
	// ctx is the server's, in which the auto sync runs.
	ctx context.Context
	// dataDir is the data directory, which servers sharing it lock while
	// one saves.
	dataDir string
	// open opens the default namespace's git sync settings.
	open func() (*store.GitSyncStore, error)
	// onSave is called with the settings that a save applied, or is nil.
	onSave func(*gitsync.Config)
	// saves lets one settings change at a time through.
	saves sync.Mutex
}

func (g *gitSyncAPI) UpdateConfig(ctx context.Context, update func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	g.saves.Lock()
	defer g.saves.Unlock()
	previous, err := g.GetConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	if previous.FromConfigFile {
		return nil, nil, errGitSyncFromConfig
	}
	saved, err := saveDefaultGitSync(ctx, g.Service, g.dataDir, g.open, storedUpdate(update), nil)
	g.startAutoSync()
	if err != nil {
		return nil, nil, err
	}
	if g.onSave != nil {
		g.onSave(saved)
	}
	return saved, nil, nil
}

// startAutoSync starts the auto sync in the background, when the settings
// that the service runs turn it on.
func (g *gitSyncAPI) startAutoSync() {
	cfg, err := g.GetConfig(g.ctx)
	if err != nil || !autoStarts(cfg) {
		return
	}
	go func() {
		if err := g.Start(g.ctx); err != nil {
			logger.Error(g.ctx, "Failed to start git sync auto-sync", tag.Error(err))
		}
	}()
}
