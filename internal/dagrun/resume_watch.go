// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	// ResumeWatchDelay is how long the process that stores an action has to
	// hand its resume over before a scheduler settles the watch. It exceeds
	// every timeout of that hand-over, so a live process is not raced.
	ResumeWatchDelay = time.Minute
	// resumeWatchRemovalTimeout bounds the removal of a watch.
	resumeWatchRemovalTimeout = 10 * time.Second
)

// ResumeWatch tells a scheduler to look at a waiting DAG-run on which a
// person's action is about to be stored. Once it is due, the scheduler reads
// the DAG-run and resumes it if the action was stored and no resume took it.
// The watch holds no state of the action: the DAG-run's status alone decides.
type ResumeWatch struct {
	// ID identifies the watch in its store, which assigns it.
	ID string `json:"-"`
	// DAGRun is the waiting DAG-run.
	DAGRun ir.DAGRunRef `json:"dagRun"`
	// Root is the DAG-run whose storage holds DAGRun, set for a sub DAG-run
	// only.
	Root ir.DAGRunRef `json:"root,omitzero"`
	// AttemptID is the waiting attempt that the action changes. A later
	// attempt has taken the action already.
	AttemptID string `json:"attemptId"`
	// Step names the step that the action takes out of waiting.
	Step string `json:"step"`
	// WhenReady resumes the DAG-run only when the action lets it go on.
	// Otherwise the action always resumes the DAG-run.
	WhenReady bool `json:"whenReady,omitempty"`
	// Due is when a scheduler settles the watch.
	Due time.Time `json:"due"`
}

// ResumeWatchStore keeps the watches of the resumes under way.
type ResumeWatchStore interface {
	// Add stores watch and returns the ID it assigns to it.
	Add(ctx context.Context, watch ResumeWatch) (string, error)
	// List returns every watch.
	List(ctx context.Context) ([]ResumeWatch, error)
	// Remove removes the watch with the given ID, if there is one.
	Remove(ctx context.Context, id string) error
}

// WatchedResume is a watch placed for an action. A nil WatchedResume is a
// watch that could not be placed; its methods do nothing.
type WatchedResume struct {
	store ResumeWatchStore
	watch ResumeWatch
	kept  bool
}

// WatchResume places a watch for an action on the DAG-run of status. The
// caller sets Root, Step, and WhenReady of watch. An action does not depend
// on its watch: without a store, or when the store fails, the action has no
// recovery and nil is returned.
func WatchResume(ctx context.Context, store ResumeWatchStore, status *ir.DAGRunStatus, watch ResumeWatch) *WatchedResume {
	if store == nil {
		return nil
	}
	watch.DAGRun, watch.AttemptID = status.DAGRun(), status.AttemptID
	watch.Due = time.Now().UTC().Add(ResumeWatchDelay)
	id, err := store.Add(ctx, watch)
	if err != nil {
		logger.Warn(ctx, "Failed to watch the resume of a manual action", tag.Error(err), tag.RunID(status.DAGRunID))
		return nil
	}
	watch.ID = id
	return &WatchedResume{store: store, watch: watch}
}

// ErrNotWatched reports a resume that cannot be left to a scheduler, since no
// watch guards it.
var ErrNotWatched = errors.New("no scheduler can resume the DAG-run: its resume is not recorded")

// HandOver leaves the resume to a scheduler, which looks at it from now on
// instead of after ResumeWatchDelay.
func (w *WatchedResume) HandOver(ctx context.Context) error {
	if w == nil {
		return ErrNotWatched
	}
	due := w.watch
	due.Due = time.Now().UTC()
	id, err := w.store.Add(ctx, due)
	if err != nil {
		return fmt.Errorf("leave the resume to the scheduler: %w", err)
	}
	w.Remove(ctx)
	due.ID = id
	w.watch, w.kept = due, true
	return nil
}

// Keep leaves the watch in place when Done is called, since a retry that has
// yet to claim the DAG-run was launched, or the action stays stored without a
// resume.
func (w *WatchedResume) Keep() {
	if w != nil {
		w.kept = true
	}
}

// Done removes the watch unless Keep was called.
func (w *WatchedResume) Done(ctx context.Context) {
	if w != nil && !w.kept {
		w.Remove(ctx)
	}
}

// Remove removes the watch. One that stays behind is harmless: the scheduler
// drops it once it is due.
func (w *WatchedResume) Remove(ctx context.Context) {
	if w == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resumeWatchRemovalTimeout)
	defer cancel()
	if err := w.store.Remove(ctx, w.watch.ID); err != nil {
		logger.Warn(ctx, "Failed to remove a resume watch", tag.Error(err))
	}
}
