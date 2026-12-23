// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
)

var _ publicwebhook.Store = (*PublicWebhookStore)(nil)

const (
	publicWebhookStatusID  = "status"
	publicWebhookLogPrefix = "log/"
	// RFC 028 bounds redelivery by time, not by the number of later arrivals.
	replayWindow  = 7 * 24 * time.Hour
	replayBuckets = 1024
)

// PublicWebhookStore implements [publicwebhook.Store] over a collection.
type PublicWebhookStore struct {
	col persis.Collection
}

// NewPublicWebhookStore creates a PublicWebhookStore backed by col.
func NewPublicWebhookStore(col persis.Collection) *PublicWebhookStore {
	return &PublicWebhookStore{col: col}
}

// Log returns a webhook's log; an empty one when it has none.
func (s *PublicWebhookStore) Log(ctx context.Context, webhookID string) (publicwebhook.Log, error) {
	var log publicwebhook.Log
	_, err := getRecord(ctx, s.col, publicWebhookLogPrefix+webhookID, &log)
	return log, err
}

// The webhook UUID identifies its namespace on the relay. Spread started
// IDs across small records so a miss reads one bucket, not a week of IDs.
// The checksum only selects the bucket; membership uses the complete ID.
func replayBucket(webhookID, deliveryID string) string {
	return fmt.Sprintf("started/%s/%d", webhookID, crc32.ChecksumIEEE([]byte(deliveryID))%replayBuckets)
}

// Started reports whether this public delivery started a run. A direct
// trigger can use the same run ID but has no public delivery.
func (s *PublicWebhookStore) Started(ctx context.Context, webhookID, deliveryID string) (bool, error) {
	var expires map[string]int64
	_, bucketErr := getRecord(ctx, s.col, replayBucket(webhookID, deliveryID), &expires)
	if bucketErr == nil && expires[deliveryID] > time.Now().UnixNano() {
		return true, nil
	}
	// Older schedulers only recorded recent completions in the display log.
	// An unreadable log must not block a new delivery.
	if log, logErr := s.Log(ctx, webhookID); logErr == nil {
		for _, d := range log.Deliveries {
			if d.ID == deliveryID && d.Outcome == publicwebhook.OutcomeStarted {
				return true, nil
			}
		}
	}
	// A missing bucket is a miss; a failed read leaves admission undecided.
	return false, bucketErr
}

// MarkStarted keeps the original delivery ID until the relay stops retrying.
func (s *PublicWebhookStore) MarkStarted(ctx context.Context, webhookID string, d publicwebhook.Delivery) error {
	until := d.Received.Add(replayWindow).UnixNano()
	now := time.Now().UnixNano()
	if d.Outcome != publicwebhook.OutcomeStarted || until <= now {
		return nil
	}
	return updateRecord(ctx, s.col, replayBucket(webhookID, d.ID), func(expires *map[string]int64) error {
		if *expires == nil {
			*expires = make(map[string]int64)
		}
		maps.DeleteFunc(*expires, func(_ string, expiry int64) bool { return expiry <= now })
		(*expires)[d.ID] = until
		return nil
	})
}

// AddDelivery puts d first in a webhook's log, replacing an entry for the
// same delivery, and keeps the latest LogSize.
func (s *PublicWebhookStore) AddDelivery(ctx context.Context, webhookID string, d publicwebhook.Delivery) error {
	return updateRecord(ctx, s.col, publicWebhookLogPrefix+webhookID, func(log *publicwebhook.Log) error {
		for _, previous := range log.Deliveries {
			if previous.ID == d.ID && previous.Outcome == publicwebhook.OutcomeStarted && d.Outcome != publicwebhook.OutcomeStarted {
				return nil
			}
		}
		earlier := slices.DeleteFunc(log.Deliveries, func(e publicwebhook.Delivery) bool { return e.ID == d.ID })
		if len(earlier) == publicwebhook.LogSize {
			// Preserve completions written by an older scheduler or during a bucket outage.
			if err := s.MarkStarted(ctx, webhookID, earlier[len(earlier)-1]); err != nil {
				return err
			}
			earlier = earlier[:len(earlier)-1]
		}
		log.Deliveries = append([]publicwebhook.Delivery{d}, earlier...)
		return nil
	})
}

// AddMissed adds to a webhook's missed counts.
func (s *PublicWebhookStore) AddMissed(ctx context.Context, webhookID string, expired, refused int, at time.Time) error {
	return updateRecord(ctx, s.col, publicWebhookLogPrefix+webhookID, func(log *publicwebhook.Log) error {
		if log.Missed.Expired == 0 && log.Missed.Refused == 0 {
			log.Missed.Since = at
		}
		log.Missed.Expired += expired
		log.Missed.Refused += refused
		return nil
	})
}

// ClearMissed dismisses a webhook's missed counts.
func (s *PublicWebhookStore) ClearMissed(ctx context.Context, webhookID string) error {
	return updateRecord(ctx, s.col, publicWebhookLogPrefix+webhookID, func(log *publicwebhook.Log) error {
		log.Missed = publicwebhook.Missed{}
		return nil
	})
}

// DeleteLog removes a webhook's log.
func (s *PublicWebhookStore) DeleteLog(ctx context.Context, webhookID string) error {
	if err := s.col.Delete(ctx, publicWebhookLogPrefix+webhookID); err != nil {
		return err
	}
	ids, err := recordIDs(ctx, s.col, "started/"+webhookID+"/")
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.col.Delete(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// Status returns the relay's status; the zero Status before any.
func (s *PublicWebhookStore) Status(ctx context.Context) (publicwebhook.Status, error) {
	var status publicwebhook.Status
	_, err := getRecord(ctx, s.col, publicWebhookStatusID, &status)
	return status, err
}

// SetStatus replaces the relay's status.
func (s *PublicWebhookStore) SetStatus(ctx context.Context, status publicwebhook.Status) error {
	data, err := persis.Encode(status)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	return s.col.Put(ctx, &persis.Record{ID: publicWebhookStatusID, Data: data, CreatedAt: now, UpdatedAt: now})
}

// getRecord decodes record id into v, leaving v as it is when there is no
// such record, and reports whether there was.
func getRecord[T any](ctx context.Context, col persis.Collection, id string, v *T) (*persis.Record, error) {
	rec, err := col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := persis.Decode(rec, v); err != nil {
		return nil, fmt.Errorf("decode record %q: %w", id, err)
	}
	return rec, nil
}

// updateRecord applies mutate to record id, or to the zero value when there
// is none, and stores the result. A concurrent update from another process
// is never overwritten: mutate runs again on the newer record.
func updateRecord[T any](ctx context.Context, col persis.Collection, id string, mutate func(*T) error) error {
	return retryConflict(ctx, func(ctx context.Context) error {
		var v T
		rec, err := getRecord(ctx, col, id, &v)
		if err != nil {
			return err
		}
		if err := mutate(&v); err != nil {
			return err
		}
		data, err := persis.Encode(v)
		if err != nil {
			return err
		}
		if rec == nil {
			now := time.Now().UTC()
			return col.Create(ctx, &persis.Record{ID: id, Data: data, CreatedAt: now, UpdatedAt: now})
		}
		if bytes.Equal(rec.Data, data) {
			return nil
		}
		err = col.CompareAndSwap(ctx, id, rec.Data, data)
		if errors.Is(err, persis.ErrNotFound) {
			// Deleted since it was read: start over from no record.
			return persis.ErrConflict
		}
		return err
	})
}
