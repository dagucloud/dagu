// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	// resumeWatchDelay is how long the process that stores an action has to
	// hand its resume over before the dispatcher settles it. It exceeds every
	// timeout of that hand-over, so a live process is not raced.
	resumeWatchDelay = time.Minute
	// resumeWatchRemovalTimeout bounds the removal of a watch.
	resumeWatchRemovalTimeout = 10 * time.Second
)

// ResumeWatch is a queue item that a process places before it stores a
// person's action on a waiting DAG-run. Once it is due, the dispatcher reads
// the DAG-run and resumes it if the action was stored and no resume took it.
// The item holds no state of the action: the DAG-run's status alone decides.
type ResumeWatch struct {
	// AttemptID is the waiting attempt that the action changes. A later
	// attempt has taken the action already.
	AttemptID string `json:"attemptId"`
	// Step names the step that the action takes out of waiting.
	Step string `json:"step"`
	// Root is the DAG-run whose storage holds the DAG-run, set for a sub
	// DAG-run only.
	Root ir.DAGRunRef `json:"root,omitzero"`
	// WhenReady resumes the DAG-run only when the action lets it go on, and a
	// sub DAG-run with the ancestors that wait on it. Otherwise the action
	// always resumes the DAG-run, and alone.
	WhenReady bool `json:"whenReady,omitempty"`
	// Due is when the dispatcher settles the watch.
	Due time.Time `json:"due"`
}

// ResumeWatchStore is a queue store that holds resume watches.
type ResumeWatchStore interface {
	// EnqueueResumeWatch adds watch of dagRun to the named queue and returns
	// the ID of its item.
	EnqueueResumeWatch(ctx context.Context, name string, dagRun ir.DAGRunRef, watch ResumeWatch) (string, error)
}

// ResumeWatchItem exposes the resume watch of a queued item, or nil for an
// item that queues a DAG-run.
type ResumeWatchItem interface {
	ResumeWatch() *ResumeWatch
}

// ResumeWatchOf returns the resume watch that item holds, or nil when item
// queues a DAG-run.
func ResumeWatchOf(item QueuedItemData) *ResumeWatch {
	if item, ok := item.(ResumeWatchItem); ok {
		return item.ResumeWatch()
	}
	return nil
}

// WatchedResume is a resume watch placed for an action. A nil WatchedResume
// is a watch that could not be placed; its methods do nothing.
type WatchedResume struct {
	store  QueueStore
	queue  string
	itemID string
	kept   bool
}

// WatchResume places a watch for an action on the DAG-run of status. The
// caller fills every field of watch but AttemptID and Due. An action does not
// depend on its watch: a store that cannot hold one leaves the action without
// recovery, and nil is returned.
func WatchResume(ctx context.Context, store QueueStore, status *ir.DAGRunStatus, watch ResumeWatch) *WatchedResume {
	watches, ok := store.(ResumeWatchStore)
	if !ok {
		return nil
	}
	watch.AttemptID = status.AttemptID
	watch.Due = time.Now().UTC().Add(resumeWatchDelay)
	name := retryProcGroup(nil, status)
	itemID, err := watches.EnqueueResumeWatch(ctx, name, status.DAGRun(), watch)
	if err != nil {
		logger.Warn(ctx, "Failed to watch the resume of a manual action", tag.Error(err), tag.RunID(status.DAGRunID))
		return nil
	}
	return &WatchedResume{store: store, queue: name, itemID: itemID}
}

// Ref identifies the watch for RemoveResumeWatch. It is empty for nil.
func (w *WatchedResume) Ref() string {
	if w == nil {
		return ""
	}
	return w.queue + "/" + w.itemID
}

// Keep leaves the watch in place when Done is called: a retry process that
// removes it once it claims the DAG-run was launched, or the action stays
// stored without a resume.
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

// Remove removes the watch. A watch that stays behind is harmless: the
// dispatcher drops it once it is due.
func (w *WatchedResume) Remove(ctx context.Context) {
	if w == nil {
		return
	}
	if err := RemoveResumeWatch(ctx, w.store, w.Ref()); err != nil {
		logger.Warn(ctx, "Failed to remove a resume watch", tag.Error(err))
	}
}

// RemoveResumeWatch removes the watch that ref identifies from store. An
// empty ref identifies none.
func RemoveResumeWatch(ctx context.Context, store QueueStore, ref string) error {
	if ref == "" || store == nil {
		return nil
	}
	// A queue name holds no slash.
	name, itemID, ok := strings.Cut(ref, "/")
	if !ok {
		return fmt.Errorf("invalid resume watch %q", ref)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resumeWatchRemovalTimeout)
	defer cancel()
	_, err := store.DeleteByItemIDs(ctx, name, []string{itemID})
	return err
}
