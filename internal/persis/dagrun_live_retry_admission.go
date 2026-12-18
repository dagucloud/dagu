// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
)

const maxPendingLiveRetries = 8

var (
	ErrLiveRetryPending = errors.New("a retry is already pending for this child step")
	ErrLiveRetryLimit   = errors.New("too many pending retries for this root DAG-run")
)

type liveRetrySlot struct {
	ID    string    `json:"id"`
	Until time.Time `json:"until"`
}

// Submit reserves capacity across all frontends before publishing the request.
// Call release only after observing a terminal decision. A disconnected caller
// cannot withdraw a request that an owner may already be scheduling.
func (s *LiveRetryInbox) Submit(ctx context.Context, req dagrun.LiveRetry) (release func(), err error) {
	setLiveRetryDeadlines(&req)
	if err := s.updateLiveRetrySlots(ctx, req, false); err != nil {
		return nil, err
	}
	release = func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = s.updateLiveRetrySlots(cleanup, req, true)
	}
	if err := s.Create(ctx, req); err != nil {
		// A failed sync may still have published the request.
		if _, readErr := s.Get(ctx, req.Root, req.ID); errors.Is(readErr, ErrNotFound) {
			_ = s.records.Delete(ctx, liveRetryOfferPrefix+liveRetryPrefix(req.Root)+req.ID)
			release()
		}
		return nil, err
	}
	return release, nil
}

// One small record per root serializes admission, not delivery. Hash only the
// target: a change of owner or retry options must not bypass a pending retry.
func (s *LiveRetryInbox) updateLiveRetrySlots(ctx context.Context, req dagrun.LiveRetry, release bool) error {
	key := liveRetryPrefix(req.Root) + "admission"
	target := fmt.Sprintf("%x", sha256.Sum256([]byte(req.TargetRunID()+"\x00"+req.Path.Step)))
	for range maxPendingLiveRetries {
		if err := ctx.Err(); err != nil {
			return err
		}
		record, err := s.records.Get(ctx, key)
		slots := make(map[string]liveRetrySlot)
		switch {
		case errors.Is(err, ErrNotFound):
			record = nil
		case err != nil:
			return err
		default:
			if err := json.Unmarshal(record.Data, &slots); err != nil {
				return err
			}
		}
		if release {
			if slots[target].ID != req.ID {
				return nil
			}
			delete(slots, target)
		} else {
			if err := s.makeLiveRetryRoom(ctx, req, slots, target); err != nil {
				return err
			}
			slots[target] = liveRetrySlot{ID: req.ID, Until: req.DecisionDeadline.Add(dagrun.LiveRetryConfirmWindow)}
		}
		if len(slots) == 0 {
			err = s.records.CompareAndDelete(ctx, record)
		} else {
			data, marshalErr := json.Marshal(slots)
			if marshalErr != nil {
				return marshalErr
			}
			if record == nil {
				err = s.records.Create(ctx, &Record{ID: key, Data: data})
			} else {
				err = s.records.CompareAndSwap(ctx, key, record.Data, data)
			}
		}
		if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return ErrLiveRetryLimit
}

func (s *LiveRetryInbox) makeLiveRetryRoom(ctx context.Context, req dagrun.LiveRetry, slots map[string]liveRetrySlot, target string) error {
	now := time.Now()
	for step, slot := range slots {
		if !now.Before(slot.Until) {
			delete(slots, step)
			continue
		}
		if step != target && len(slots) < maxPendingLiveRetries {
			continue
		}
		// An abandoned waiter may have left a terminal decision. A missing
		// request, however, can still be between reservation and publication.
		active, err := s.Get(ctx, req.Root, slot.ID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if active.State == dagrun.LiveRetryAccepted || active.State == dagrun.LiveRetryRejected {
			delete(slots, step)
		} else if step == target {
			return ErrLiveRetryPending
		}
	}
	if len(slots) >= maxPendingLiveRetries {
		return ErrLiveRetryLimit
	}
	return nil
}
