// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// ResumeWatchStore keeps each resume watch as a record of its own.
type ResumeWatchStore struct {
	col persis.Collection
}

var _ dagrun.ResumeWatchStore = (*ResumeWatchStore)(nil)

// NewResumeWatchStore creates a resume watch store backed by col.
func NewResumeWatchStore(col persis.Collection) *ResumeWatchStore {
	return &ResumeWatchStore{col: col}
}

// Add stores watch under a new ID.
func (s *ResumeWatchStore) Add(ctx context.Context, watch dagrun.ResumeWatch) (string, error) {
	data, err := persis.Encode(watch)
	if err != nil {
		return "", fmt.Errorf("resume watch store: encode: %w", err)
	}
	id := uuid.NewString()
	if err := s.col.Create(ctx, &persis.Record{ID: id, Data: data, CreatedAt: watch.Due, UpdatedAt: watch.Due}); err != nil {
		return "", fmt.Errorf("resume watch store: add: %w", err)
	}
	return id, nil
}

// List returns every watch, the earliest due first. It leaves out a record
// that does not decode.
func (s *ResumeWatchStore) List(ctx context.Context) ([]dagrun.ResumeWatch, error) {
	var watches []dagrun.ResumeWatch
	query := persis.ListQuery{}
	for {
		page, err := s.col.List(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("resume watch store: list: %w", err)
		}
		for _, rec := range page.Records {
			var watch dagrun.ResumeWatch
			if err := persis.Decode(rec, &watch); err != nil {
				continue
			}
			watch.ID = rec.ID
			watches = append(watches, watch)
		}
		if page.NextCursor == "" {
			return watches, nil
		}
		query.Cursor = page.NextCursor
	}
}

// Remove removes the watch with the given ID, if there is one.
func (s *ResumeWatchStore) Remove(ctx context.Context, id string) error {
	if err := s.col.Delete(ctx, id); err != nil {
		return fmt.Errorf("resume watch store: remove: %w", err)
	}
	return nil
}
