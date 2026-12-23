// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// dagDataStores are the stores that keep something for a DAG under the name
// of its file, on one backend.
type dagDataStores struct {
	backend       *dagDataBackend
	settings      *store.DAGSettingsStore
	notifications *store.NotificationStore
	incidents     *store.IncidentStore
	periods       *store.PeriodStore
	webhooks      *store.WebhookStore
	pins          *store.DAGPinStore
	// dismissedAt is the time of the last dismissal that saveRecords stored.
	dismissedAt time.Time
}

// dagDataBackend is a backend whose collections that wrapped names are the
// ones it holds.
type dagDataBackend struct {
	*testutil.MemoryBackend
	wrapped map[string]persis.Collection
}

func (b *dagDataBackend) Collection(name string) persis.Collection {
	if col, ok := b.wrapped[name]; ok {
		return col
	}
	return b.MemoryBackend.Collection(name)
}

func newDAGDataStores(t *testing.T) *dagDataStores {
	t.Helper()
	backend := testutil.NewMemoryBackend()
	enc := newTestEncryptor(t)
	settings, err := store.NewDAGSettingsStore(backend.Collection(persis.CollectionDAGSettings))
	require.NoError(t, err)
	channels, err := store.NewNotificationChannelStore(backend.Collection(persis.CollectionNotificationChannels), enc)
	require.NoError(t, err)
	notifications, err := store.NewNotificationStore(backend.Collection(persis.CollectionNotifications), channels, enc)
	require.NoError(t, err)
	providers, err := store.NewIncidentProviderStore(backend.Collection(persis.CollectionIncidentProviders), enc)
	require.NoError(t, err)
	incidents, err := store.NewIncidentStore(backend.Collection(persis.CollectionIncidents), providers)
	require.NoError(t, err)
	webhooks, err := store.NewWebhookStore(backend.Collection(persis.CollectionWebhooks), backend.Collection(persis.CollectionWebhookDAGClaims), enc)
	require.NoError(t, err)
	pins, err := store.NewDAGPinStore(backend.Collection(persis.CollectionDAGPins))
	require.NoError(t, err)
	return &dagDataStores{
		backend:       &dagDataBackend{MemoryBackend: backend, wrapped: make(map[string]persis.Collection)},
		settings:      settings,
		notifications: notifications,
		incidents:     incidents,
		periods: store.NewPeriodStore(
			backend.Collection(persis.CollectionSchedulerState), backend.Collection(persis.CollectionSchedulerProcess), nil),
		webhooks:    webhooks,
		pins:        pins,
		dismissedAt: time.Now().UTC(),
	}
}

// save stores under name what a DAG can have, marked with the name in by.
func (s *dagDataStores) save(t *testing.T, name, by string) {
	t.Helper()
	s.saveRecords(t, name, by)
	webhook := newWebhook(name)
	webhook.ID, webhook.CreatedBy = "wh-"+by, by
	require.NoError(t, s.webhooks.Create(t.Context(), webhook))
	require.NoError(t, s.pins.Pin(t.Context(), name))
}

// saveRecords is save without the webhook and the pin.
func (s *dagDataStores) saveRecords(t *testing.T, name, by string) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	require.NoError(t, s.settings.Upsert(ctx, &dagsettings.Settings{DAGName: name, Profile: by, CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, s.notifications.Save(ctx, &notification.Settings{
		ID: by, DAGName: name, Enabled: true, Events: []eventstore.EventType{eventstore.TypeDAGRunFailed}, UpdatedBy: by,
		Targets: []notification.Target{{
			ID: "ops", Type: notification.ProviderSlack, Enabled: true,
			Slack: &notification.SlackTarget{WebhookURL: "https://hooks.slack.com/services/" + by},
		}},
	}))
	require.NoError(t, s.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: by, Scope: incident.PolicyScopeDAG, DAGName: name, Enabled: true, UpdatedBy: by,
	}))
	// Only a later dismissal replaces one, and the clock may not have moved
	// since the last save.
	s.dismissedAt = s.dismissedAt.Add(time.Second)
	require.NoError(t, s.periods.Dismiss(ctx, name, schedulerstate.Dismissal{At: s.dismissedAt, By: by}))
}

// of returns whose data name has, by store. Each store that finds the DAG by
// name also reads the name it has recorded.
func (s *dagDataStores) of(t *testing.T, name string) map[string]string {
	t.Helper()
	ctx := t.Context()
	got := make(map[string]string)
	settings, err := s.settings.Get(ctx, name)
	if !errors.Is(err, dagsettings.ErrNotFound) {
		require.NoError(t, err)
		assert.Equal(t, name, settings.DAGName)
		got["settings"] = settings.Profile
	}
	notifications, err := s.notifications.GetByDAGName(ctx, name)
	if !errors.Is(err, notification.ErrSettingsNotFound) {
		require.NoError(t, err)
		assert.Equal(t, name, notifications.DAGName)
		assert.Equal(t, "https://hooks.slack.com/services/"+notifications.UpdatedBy, notifications.Targets[0].Slack.WebhookURL)
		got["notifications"] = notifications.UpdatedBy
	}
	policies, err := s.incidents.GetPolicySet(ctx, incident.PolicyScopeDAG, "", name)
	if !errors.Is(err, incident.ErrPolicySetNotFound) {
		require.NoError(t, err)
		assert.Equal(t, name, policies.DAGName)
		got["incidents"] = policies.UpdatedBy
	}
	_, dismissal, err := s.periods.Ended(ctx, name)
	require.NoError(t, err)
	if dismissal.By != "" {
		got["scheduler"] = dismissal.By
	}
	webhook, err := s.webhooks.GetByDAGName(ctx, name)
	if !errors.Is(err, auth.ErrWebhookNotFound) {
		require.NoError(t, err)
		got["webhook"] = webhook.CreatedBy
	}
	pins, err := s.pins.List(ctx)
	require.NoError(t, err)
	if _, pinned := pins[name]; pinned {
		got["pin"] = "yes"
	}
	return got
}

// dagDataOf is what of returns for a name with all the data of by.
func dagDataOf(by string) map[string]string {
	data := dagRecordsOf(by)
	data["webhook"], data["pin"] = by, "yes"
	return data
}

func dagRecordsOf(by string) map[string]string {
	return map[string]string{"settings": by, "notifications": by, "incidents": by, "scheduler": by}
}

// A renamed DAG has under its new name all that it had, in place of the
// records that a deleted DAG left there.
func TestDAGDataRename(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")
	s.saveRecords(t, "nightly", "deleted")

	err := store.NewDAGData(s.backend, true).Rename(t.Context(), "etl", "nightly", func() error {
		// A run that starts now finds the data under either name.
		assert.Equal(t, dagRecordsOf("etl")["notifications"], s.of(t, "etl")["notifications"])
		assert.Equal(t, dagRecordsOf("etl")["notifications"], s.of(t, "nightly")["notifications"])
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, dagDataOf("etl"), s.of(t, "nightly"))
	assert.Empty(t, s.of(t, "etl"))
}

// A renamed DAG gets nothing that a deleted DAG left under the new name, also of
// what it did not have itself. A rename that fails puts it back.
func TestDAGDataRenameClearsLeftovers(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	now := time.Now().UTC()
	require.NoError(t, s.settings.Upsert(t.Context(), &dagsettings.Settings{DAGName: "etl", Profile: "etl", CreatedAt: now, UpdatedAt: now}))
	s.saveRecords(t, "nightly", "deleted")
	require.NoError(t, s.pins.Pin(t.Context(), "nightly"))
	leftovers := s.of(t, "nightly")
	data := store.NewDAGData(s.backend, true)

	require.ErrorIs(t, data.Rename(t.Context(), "etl", "nightly", func() error { return assert.AnError }), assert.AnError)
	assert.Equal(t, leftovers, s.of(t, "nightly"))

	require.NoError(t, data.Rename(t.Context(), "etl", "nightly", func() error {
		assert.Equal(t, "etl", s.of(t, "nightly")["settings"])
		assert.NotContains(t, s.of(t, "nightly"), "incidents", "a run that starts now must not page")
		return nil
	}))
	assert.Equal(t, map[string]string{"settings": "etl"}, s.of(t, "nightly"))
}

// Without webhook, the webhook stays under the old name, and drop says so.
func TestDAGDataCarryLeavesWebhook(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")

	drop, err := store.NewDAGData(s.backend, true).Carry(t.Context(), "etl", "nightly", false, false)
	require.NoError(t, err)
	assert.True(t, drop(t.Context()))

	assert.Equal(t, map[string]string{"webhook": "etl"}, s.of(t, "etl"))
	assert.NotContains(t, s.of(t, "nightly"), "webhook")
}

// putError is a collection whose writes of new records fail.
type putError struct{ persis.Collection }

func (putError) Put(context.Context, *persis.Record) error { return assert.AnError }

type getError struct{ persis.Collection }

func (getError) Get(context.Context, string) (*persis.Record, error) { return nil, assert.AnError }

// A rename that fails at any step leaves both names with what they had.
func TestDAGDataRenameFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, s *dagDataStores)
		rename  error
		want    error
	}{
		{
			name:   "File",
			rename: assert.AnError,
			want:   assert.AnError,
		},
		{
			name: "Record",
			prepare: func(_ *testing.T, s *dagDataStores) {
				s.backend.wrapped[persis.CollectionIncidents] = putError{s.backend.MemoryBackend.Collection(persis.CollectionIncidents)}
			},
			want: assert.AnError,
		},
		{
			name: "WebhookTaken",
			prepare: func(t *testing.T, s *dagDataStores) {
				webhook := newWebhook("nightly")
				webhook.CreatedBy = "deleted"
				require.NoError(t, s.webhooks.Create(t.Context(), webhook))
			},
			want: auth.ErrWebhookAlreadyExists,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newDAGDataStores(t)
			s.save(t, "etl", "etl")
			s.saveRecords(t, "nightly", "deleted")
			if tc.prepare != nil {
				tc.prepare(t, s)
			}
			before := s.of(t, "nightly")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			err := store.NewDAGData(s.backend, true).Rename(ctx, "etl", "nightly", func() error {
				require.Error(t, tc.rename, "the file is renamed only after its data can be")
				cancel()
				return tc.rename
			})

			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, dagDataOf("etl"), s.of(t, "etl"))
			assert.Equal(t, before, s.of(t, "nightly"))
		})
	}
}

// Without drop, as after a crash, both names have the records, and repeating
// the rename leaves them to the new name alone.
func TestDAGDataCarry(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")
	data := store.NewDAGData(s.backend, true)

	_, err := data.Carry(t.Context(), "etl", "nightly", false, true)
	require.NoError(t, err)
	assert.Equal(t, dagDataOf("etl"), s.of(t, "etl"))
	assert.Equal(t, dagRecordsOf("etl"), s.of(t, "nightly"))

	drop, err := data.Carry(t.Context(), "etl", "nightly", false, true)
	require.NoError(t, err)
	assert.False(t, drop(t.Context()))
	assert.Empty(t, s.of(t, "etl"))
	assert.Equal(t, dagDataOf("etl"), s.of(t, "nightly"))
}

// With keep, a DAG that has the new name keeps its own, and the old name keeps
// what was not carried.
func TestDAGDataCarryKeeps(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")
	s.save(t, "nightly", "nightly")
	require.NoError(t, s.notifications.DeleteByDAGName(t.Context(), "nightly"))

	drop, err := store.NewDAGData(s.backend, true).Carry(t.Context(), "etl", "nightly", true, true)
	require.NoError(t, err)
	drop(t.Context())

	want := dagDataOf("nightly")
	want["notifications"] = "etl"
	assert.Equal(t, want, s.of(t, "nightly"))
	assert.Equal(t, map[string]string{"settings": "etl", "incidents": "etl", "scheduler": "etl", "webhook": "etl"}, s.of(t, "etl"))
}

// What is written under the old name while the DAG is renamed goes to the new
// one too.
func TestDAGDataRenameKeepsAWriteDuringIt(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")

	require.NoError(t, store.NewDAGData(s.backend, true).Rename(t.Context(), "etl", "nightly", func() error {
		return s.periods.Dismiss(t.Context(), "etl", schedulerstate.Dismissal{At: time.Now().UTC().Add(time.Hour), By: "alice"})
	}))

	want := dagDataOf("etl")
	want["scheduler"] = "alice"
	assert.Equal(t, want, s.of(t, "nightly"))
	assert.Empty(t, s.of(t, "etl"))
}

// What is written under both names stays under both.
func TestDAGDataCarryKeepsWritesToBothNames(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")
	drop, err := store.NewDAGData(s.backend, true).Carry(t.Context(), "etl", "nightly", false, true)
	require.NoError(t, err)

	s.saveRecords(t, "etl", "alice")
	s.saveRecords(t, "nightly", "bob")
	drop(t.Context())

	assert.Equal(t, dagRecordsOf("alice"), s.of(t, "etl"))
	want := dagDataOf("etl")
	maps.Copy(want, dagRecordsOf("bob"))
	assert.Equal(t, want, s.of(t, "nightly"))
}

// A carry that fails leaves the records that an earlier one copied, which the
// DAG with the new name has by now.
func TestDAGDataCarryFailsAfterAnother(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")
	_, err := store.NewDAGData(s.backend, true).Carry(t.Context(), "etl", "nightly", false, true)
	require.NoError(t, err)
	s.backend.wrapped[persis.CollectionIncidents] = getError{s.backend.MemoryBackend.Collection(persis.CollectionIncidents)}

	_, err = store.NewDAGData(s.backend, true).Carry(t.Context(), "etl", "nightly", true, true)

	require.ErrorIs(t, err, assert.AnError)
	assert.Equal(t, dagRecordsOf("etl"), s.of(t, "nightly"))
}

// A record that cannot be read does not stop the rename, and stays.
func TestDAGDataRenameWithCorruptRecord(t *testing.T) {
	t.Parallel()
	s := newDAGDataStores(t)
	s.save(t, "etl", "etl")
	settings := s.backend.Collection(persis.CollectionDAGSettings)
	require.NoError(t, settings.Put(t.Context(), &persis.Record{ID: "etl", Data: []byte(`{"settings":[]}`)}))

	require.NoError(t, store.NewDAGData(s.backend, true).Rename(t.Context(), "etl", "nightly", func() error { return nil }))

	want := dagDataOf("etl")
	delete(want, "settings")
	assert.Equal(t, want, s.of(t, "nightly"))
	_, err := settings.Get(t.Context(), "etl")
	assert.NoError(t, err)
}
