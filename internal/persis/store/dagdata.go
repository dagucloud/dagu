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

// The kinds of data that are no record of dagDataRecords.
const (
	dagDataPin     = "pin"
	dagDataWebhook = "webhook"
)

// dagDataRecord is a record that a store keeps for each DAG.
type dagDataRecord struct {
	kind       string
	collection string
	id         func(dagName string) string
	// rename returns the record's data with the DAG's new name in it. It is
	// nil for a record that does not hold the name.
	rename func(data []byte, dagName string) ([]byte, error)
}

var dagDataRecords = []dagDataRecord{
	{
		kind:       "settings",
		collection: persis.CollectionDAGSettings,
		id:         func(dagName string) string { return dagName },
		rename: renameRecord(func(rec *dagSettingsStoredRecord, dagName string) {
			if rec.Settings != nil {
				rec.Settings.DAGName = dagName
			}
		}),
	},
	{
		kind:       "notifications",
		collection: persis.CollectionNotifications,
		id:         notificationSettingsID,
		rename:     renameRecord(func(rec *settingsRecord, dagName string) { rec.DAGName = dagName }),
	},
	{
		kind:       "incident-policy",
		collection: persis.CollectionIncidents,
		id:         incidentDAGPolicySetID,
		rename:     renameRecord(func(rec *policySetRecord, dagName string) { rec.DAGName = dagName }),
	},
	{
		kind:       "periods",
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
		moved, left := d.finish(ctx, oldName, newName, copies, false)
		if webhookMoved {
			moved = append(moved, dagDataWebhook)
		}
		logMoved(ctx, oldName, newName, moved, left)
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
func (d *DAGData) Carry(ctx context.Context, oldName, newName string, keep, webhook bool) (copied []string, drop func(context.Context) (moved, left []string), err error) {
	copies, err := d.copyRecords(ctx, oldName, newName, keep)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range copies {
		if c.original != nil {
			copied = append(copied, c.kind)
		}
	}
	return copied, func(ctx context.Context) (moved, left []string) {
		ctx, cancel := undoContext(ctx)
		defer cancel()
		moved, left = d.finish(ctx, oldName, newName, copies, keep)
		// RenameDAG reads every webhook, and most DAGs have none.
		_, found, err := d.webhooks.idOf(ctx, oldName)
		if found && webhook {
			err = d.webhooks.RenameDAG(ctx, oldName, newName)
		}
		if err != nil {
			warnLeftBehind(ctx, dagDataWebhook, oldName, newName, err)
		}
		switch {
		case found && webhook && err == nil:
			moved = append(moved, dagDataWebhook)
		case found:
			left = append(left, dagDataWebhook)
		}
		logMoved(ctx, oldName, newName, moved, left)
		return moved, left
	}, nil
}

// finish takes from oldName the records that newName has now, and the pin. It
// returns the kinds that it moved, and those that stay. The DAG has its new name
// already, so a failure is logged and leaves the data under both names.
func (d *DAGData) finish(ctx context.Context, oldName, newName string, copies []*recordCopy, keep bool) (moved, left []string) {
	ctx, cancel := undoContext(ctx)
	defer cancel()
	for _, c := range copies {
		if c.original == nil {
			continue
		}
		if err := c.dropOriginal(ctx); err != nil {
			warnLeftBehind(ctx, c.kind, oldName, newName, err)
			left = append(left, c.kind)
			continue
		}
		moved = append(moved, c.kind)
	}
	pinned, err := d.movePin(ctx, oldName, newName, keep)
	switch {
	case err != nil:
		warnLeftBehind(ctx, dagDataPin, oldName, newName, err)
		left = append(left, dagDataPin)
	case pinned:
		moved = append(moved, dagDataPin)
	}
	return moved, left
}

func logMoved(ctx context.Context, oldName, newName string, moved, left []string) {
	if len(moved) == 0 && len(left) == 0 {
		return
	}
	logger.Info(ctx, "Moved what a renamed DAG has to its new name",
		slog.String("old_name", oldName), slog.String("new_name", newName),
		slog.Any("moved", moved), slog.Any("left", left))
}

// movePin moves the pin of oldName to newName, and reports whether there was
// one. Unless keep is set, a pin that a deleted DAG left under newName goes.
func (d *DAGData) movePin(ctx context.Context, oldName, newName string, keep bool) (bool, error) {
	pins, err := d.pins.List(ctx)
	if err != nil {
		return false, err
	}
	if _, pinned := pins[oldName]; pinned {
		return true, d.pins.Rename(ctx, oldName, newName)
	}
	if _, leftover := pins[newName]; leftover && !keep {
		return false, d.pins.Unpin(ctx, newName)
	}
	return false, nil
}

func warnLeftBehind(ctx context.Context, kind, oldName, newName string, err error) {
	logger.Warn(ctx, "What a renamed DAG has stays under its old name",
		slog.String("kind", kind), slog.String("old_name", oldName), slog.String("new_name", newName), tag.Error(err))
}

// copyRecords copies each record of the DAG oldName to newName, and removes
// what a deleted DAG left there of the kinds that oldName lacks: all or none.
// With keep, what newName has stays.
func (d *DAGData) copyRecords(ctx context.Context, oldName, newName string, keep bool) ([]*recordCopy, error) {
	var copies []*recordCopy
	for _, kind := range d.records {
		c := &recordCopy{dagDataRecord: kind, col: d.backend.Collection(kind.collection), oldName: oldName, newName: newName}
		changed, err := c.copy(ctx, keep)
		if err != nil {
			undoCtx, cancel := undoContext(ctx)
			defer cancel()
			return nil, errors.Join(
				fmt.Errorf("copy the %s of DAG %s to %s: %w", kind.kind, oldName, newName, err),
				undoCopies(undoCtx, copies),
			)
		}
		if changed {
			copies = append(copies, c)
		}
	}
	return copies, nil
}

func undoCopies(ctx context.Context, copies []*recordCopy) error {
	var errs []error
	for _, c := range copies {
		if err := c.undo(ctx); err != nil {
			errs = append(errs, fmt.Errorf("undo the copy of the %s of DAG %s to %s: %w", c.kind, c.oldName, c.newName, err))
		}
	}
	return errors.Join(errs...)
}

// recordCopy is a record of the DAG oldName that newName has a copy of.
type recordCopy struct {
	dagDataRecord
	col              persis.Collection
	oldName, newName string

	// original is nil when oldName has no such record, and only what a deleted
	// DAG had left under newName was removed.
	original *persis.Record
	data     []byte
	// written is unset when newName had the same data before.
	written bool
	// replaced is what a deleted DAG had left under newName, or nil.
	replaced *persis.Record
}

// copy copies the record, or removes what a deleted DAG left when there is none
// to copy, and reports whether it did either. With keep, a record that newName
// has stays instead. A record that cannot be read as what it is applies to no
// DAG, and stays where it is.
func (c *recordCopy) copy(ctx context.Context, keep bool) (bool, error) {
	original, data, err := c.read(ctx)
	if err != nil {
		return false, err
	}
	current, err := c.col.Get(ctx, c.id(c.newName))
	if err != nil && !errors.Is(err, persis.ErrNotFound) && !errors.Is(err, persis.ErrCorrupt) {
		return false, err
	}
	if original == nil {
		if keep || current == nil {
			return false, nil
		}
		c.replaced = current
		err = c.col.Delete(ctx, current.ID)
		c.written = err == nil
		return c.written, err
	}
	c.original, c.data = original, data
	next := &persis.Record{ID: c.id(c.newName), Data: data, CreatedAt: original.CreatedAt, UpdatedAt: original.UpdatedAt}
	switch {
	case current != nil && bytes.Equal(current.Data, data):
		// Copied by an attempt that did not finish.
		return true, nil
	case keep:
		err = c.col.Create(ctx, next)
		if errors.Is(err, persis.ErrConflict) {
			warnLeftBehind(ctx, c.kind, c.oldName, c.newName, errors.New("the new name has its own"))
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
		warnLeftBehind(ctx, c.kind, c.oldName, c.newName, err)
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
	switch {
	case c.original == nil:
		err = c.col.Create(ctx, c.replaced)
	case c.replaced != nil:
		err = c.col.CompareAndSwap(ctx, c.replaced.ID, c.data, c.replaced.Data)
	default:
		err = c.col.CompareAndDelete(ctx, &persis.Record{ID: c.id(c.newName), Data: c.data})
	}
	if errors.Is(err, persis.ErrNotFound) || errors.Is(err, persis.ErrConflict) {
		return nil
	}
	return err
}
