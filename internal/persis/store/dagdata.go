// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var _ persis.DAGData = (*DAGData)(nil)

// DAGData implements [persis.DAGData] for what the stores of one namespace
// keep for a DAG under the name of its file: the records of dagDataRecords, its
// webhook, and its pin. A store that keeps anything else by that name belongs
// here, and every way to rename a DAG then carries it.
//
// The records are moved as they are stored, so moving one needs no key.
type DAGData struct {
	backend  persis.Backend
	records  []dagDataRecord
	webhooks *WebhookStore
	pins     *DAGPinStore
}

// dagDataRecord is a record that a store keeps for each DAG.
type dagDataRecord struct {
	what       string
	collection string
	id         func(dagName string) string
	// rename returns the record's data with the DAG's new name in it. It is
	// nil for a record that does not hold the name.
	rename func(data []byte, dagName string) ([]byte, error)
}

var dagDataRecords = []dagDataRecord{
	{
		what:       "DAG settings",
		collection: persis.CollectionDAGSettings,
		id:         func(dagName string) string { return dagName },
		rename: renameRecord(func(rec *dagSettingsStoredRecord, dagName string) {
			if rec.Settings != nil {
				rec.Settings.DAGName = dagName
			}
		}),
	},
	{
		what:       "notification settings",
		collection: persis.CollectionNotifications,
		id:         notificationSettingsID,
		rename:     renameRecord(func(rec *settingsRecord, dagName string) { rec.DAGName = dagName }),
	},
	{
		what:       "incident policy",
		collection: persis.CollectionIncidents,
		id:         incidentDAGPolicySetID,
		rename:     renameRecord(func(rec *policySetRecord, dagName string) { rec.DAGName = dagName }),
	},
	{
		what:       "scheduler record",
		collection: persis.CollectionSchedulerState,
		id:         persis.SchedulerDAGRecordID,
	},
}

func renameRecord[T any](setName func(rec *T, dagName string)) func([]byte, string) ([]byte, error) {
	return func(data []byte, dagName string) ([]byte, error) {
		var rec T
		if err := persis.Decode(&persis.Record{Data: data}, &rec); err != nil {
			return nil, fmt.Errorf("%w: %w", persis.ErrCorrupt, err)
		}
		setName(&rec, dagName)
		return persis.Encode(rec)
	}
}

// NewDAGData moves the data that backend keeps for DAGs. The scheduler records
// are left alone unless the DAGs are scheduled.
func NewDAGData(backend persis.Backend, scheduled bool) *DAGData {
	records := dagDataRecords
	if !scheduled {
		records = slices.DeleteFunc(slices.Clone(records), func(rec dagDataRecord) bool {
			return rec.collection == persis.CollectionSchedulerState
		})
	}
	return &DAGData{
		backend: backend,
		records: records,
		webhooks: &WebhookStore{
			col:       backend.Collection(persis.CollectionWebhooks),
			claims:    backend.Collection(persis.CollectionWebhookDAGClaims),
			byDAGName: make(map[string]string),
		},
		pins: &DAGPinStore{col: backend.Collection(persis.CollectionDAGPins)},
	}
}

// Rename implements [persis.DAGData]. The old name keeps its records until
// the file has the new name, and a webhook, which only one name can have,
// moves right before the file does. A crash until then leaves only copies,
// which the next rename replaces.
func (d *DAGData) Rename(ctx context.Context, oldName, newName string, rename func() error) error {
	copies, err := d.copyRecords(ctx, oldName, newName, false)
	if err != nil {
		return err
	}
	err = d.webhooks.RenameDAG(ctx, oldName, newName)
	webhookMoved := err == nil
	if webhookMoved || errors.Is(err, auth.ErrWebhookNotFound) {
		err = rename()
	}
	if err == nil {
		d.finish(ctx, oldName, newName, copies)
		return nil
	}

	undoCtx, cancel := undoContext(ctx)
	defer cancel()
	if webhookMoved {
		if undoErr := d.webhooks.RenameDAG(undoCtx, newName, oldName); undoErr != nil {
			err = errors.Join(err, fmt.Errorf("move the webhook of DAG %s back: %w", oldName, undoErr))
		}
	}
	return errors.Join(err, undoCopies(undoCtx, copies))
}

// Carry implements [persis.DAGData].
func (d *DAGData) Carry(ctx context.Context, oldName, newName string, keep bool) (func(context.Context), error) {
	copies, err := d.copyRecords(ctx, oldName, newName, keep)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) {
		ctx, cancel := undoContext(ctx)
		defer cancel()
		// RenameDAG reads every webhook. A pull may rename many DAGs, most of
		// which have none.
		_, found, err := d.webhooks.idOf(ctx, oldName)
		if found {
			err = d.webhooks.RenameDAG(ctx, oldName, newName)
		}
		if err != nil {
			warnLeftBehind(ctx, "webhook", oldName, newName, err)
		}
		d.finish(ctx, oldName, newName, copies)
	}, nil
}

// finish takes from oldName what newName has now. The DAG has its new name
// already, so a failure is logged and leaves the data under both names.
func (d *DAGData) finish(ctx context.Context, oldName, newName string, copies []*recordCopy) {
	ctx, cancel := undoContext(ctx)
	defer cancel()
	if err := d.pins.Rename(ctx, oldName, newName); err != nil {
		warnLeftBehind(ctx, "pin", oldName, newName, err)
	}
	for _, c := range copies {
		if err := c.dropOriginal(ctx); err != nil {
			warnLeftBehind(ctx, c.what, oldName, newName, err)
		}
	}
}

func warnLeftBehind(ctx context.Context, what, oldName, newName string, err error) {
	logger.Warn(ctx, "The "+what+" of a renamed DAG stays under its old name",
		slog.String("old_name", oldName), slog.String("new_name", newName), tag.Error(err))
}

// copyRecords copies each record of the DAG oldName to newName, all or none.
func (d *DAGData) copyRecords(ctx context.Context, oldName, newName string, keep bool) ([]*recordCopy, error) {
	var copies []*recordCopy
	for _, kind := range d.records {
		c := &recordCopy{dagDataRecord: kind, col: d.backend.Collection(kind.collection), oldName: oldName, newName: newName}
		copied, err := c.copy(ctx, keep)
		if err != nil {
			undoCtx, cancel := undoContext(ctx)
			defer cancel()
			return nil, errors.Join(
				fmt.Errorf("copy the %s of DAG %s to %s: %w", kind.what, oldName, newName, err),
				undoCopies(undoCtx, copies),
			)
		}
		if copied {
			copies = append(copies, c)
		}
	}
	return copies, nil
}

func undoCopies(ctx context.Context, copies []*recordCopy) error {
	var errs []error
	for _, c := range copies {
		if err := c.undo(ctx); err != nil {
			errs = append(errs, fmt.Errorf("undo the copy of the %s of DAG %s to %s: %w", c.what, c.oldName, c.newName, err))
		}
	}
	return errors.Join(errs...)
}

// recordCopy is a record of the DAG oldName that newName has a copy of.
type recordCopy struct {
	dagDataRecord
	col              persis.Collection
	oldName, newName string

	original *persis.Record
	data     []byte
	// written is unset when newName had the same data before.
	written bool
	// replaced is what a deleted DAG had left under newName, or nil.
	replaced *persis.Record
}

// copy copies the record and reports whether newName has the copy. With keep,
// a record that newName has stays instead. A record that cannot be read as
// what it is applies to no DAG, and stays where it is.
func (c *recordCopy) copy(ctx context.Context, keep bool) (bool, error) {
	original, data, err := c.read(ctx)
	if err != nil || original == nil {
		return false, err
	}
	next := &persis.Record{ID: c.id(c.newName), Data: data, CreatedAt: original.CreatedAt, UpdatedAt: original.UpdatedAt}
	current, err := c.col.Get(ctx, next.ID)
	if err != nil && !errors.Is(err, persis.ErrNotFound) && !errors.Is(err, persis.ErrCorrupt) {
		return false, err
	}
	c.original, c.data = original, data
	switch {
	case current != nil && bytes.Equal(current.Data, data):
		// Copied by an attempt that did not finish.
		return true, nil
	case keep:
		err = c.col.Create(ctx, next)
		if errors.Is(err, persis.ErrConflict) {
			warnLeftBehind(ctx, c.what, c.oldName, c.newName, errors.New("the new name has its own"))
			return false, nil
		}
	default:
		c.replaced = current
		err = c.col.Put(ctx, next)
	}
	c.written = err == nil
	return c.written, err
}

// read returns the record of oldName and its data under newName, or nil when
// there is none to carry.
func (c *recordCopy) read(ctx context.Context) (*persis.Record, []byte, error) {
	original, err := c.col.Get(ctx, c.id(c.oldName))
	if errors.Is(err, persis.ErrNotFound) {
		return nil, nil, nil
	}
	var data []byte
	if err == nil {
		data = original.Data
		if c.rename != nil {
			data, err = c.rename(data, c.newName)
		}
	}
	if errors.Is(err, persis.ErrCorrupt) {
		warnLeftBehind(ctx, c.what, c.oldName, c.newName, err)
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return original, data, nil
}

// dropOriginal removes the record of oldName, only as it was copied. One
// changed since is copied again, unless the copy changed too: then each name
// keeps its own.
func (c *recordCopy) dropOriginal(ctx context.Context) error {
	for {
		err := c.col.CompareAndDelete(ctx, c.original)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		if !errors.Is(err, persis.ErrConflict) {
			return err
		}
		original, data, err := c.read(ctx)
		if err != nil || original == nil {
			return err
		}
		if err := c.col.CompareAndSwap(ctx, c.id(c.newName), c.data, data); err != nil {
			return fmt.Errorf("update the copy: %w", err)
		}
		c.original, c.data = original, data
	}
}

// undo takes the copy from newName, unless it changed since, and puts back
// what the copy replaced.
func (c *recordCopy) undo(ctx context.Context) error {
	if !c.written {
		return nil
	}
	var err error
	if c.replaced != nil {
		err = c.col.CompareAndSwap(ctx, c.replaced.ID, c.data, c.replaced.Data)
	} else {
		err = c.col.CompareAndDelete(ctx, &persis.Record{ID: c.id(c.newName), Data: c.data})
	}
	if errors.Is(err, persis.ErrNotFound) || errors.Is(err, persis.ErrConflict) {
		return nil
	}
	return err
}
