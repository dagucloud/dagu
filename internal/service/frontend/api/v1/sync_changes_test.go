// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The commit names the caller and the client in trailers the server adds,
// after any trailer block the message ends with.
func TestPublishSyncChangesAddsTrailers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		message string
		want    string
	}{
		{
			name:    "Plain",
			message: "Update etl\n",
			want:    "Update etl\n\nDagu-Actor: service-account:bot\nDagu-Via: mcp (claude code)\n",
		},
		{
			name:    "ContinuedTrailer",
			message: "Update etl\n\nReviewed-by: Ann\n  and Bob",
			want:    "Update etl\n\nReviewed-by: Ann\n  and Bob\nDagu-Actor: service-account:bot\nDagu-Via: mcp (claude code)\n",
		},
		{
			name:    "TrailerBlock",
			message: "Update etl\n\nCo-authored-by: Ann <ann@example.com>",
			want:    "Update etl\n\nCo-authored-by: Ann <ann@example.com>\nDagu-Actor: service-account:bot\nDagu-Via: mcp (claude code)\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got string
			a := newSyncAPIForTest(&mockSyncService{
				publishChanges: func(_ context.Context, changes gitsync.ChangeSet) (*gitsync.ChangeResult, error) {
					got = changes.Message
					return &gitsync.ChangeResult{}, nil
				},
			})

			_, err := a.PublishSyncChanges(mcpServiceAccountContext(), SyncChanges{Message: tt.message})

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Git reads a trailer key without regard to case or to blanks before the
// colon, so none of these spellings may name the actor or the client.
func TestPublishSyncChangesRefusesServerTrailers(t *testing.T) {
	t.Parallel()

	for name, trailer := range map[string]string{
		"Lowercase":        "dagu-actor: admin",
		"SpaceBeforeColon": "Dagu-Actor : admin",
		"TabBeforeColon":   "Dagu-Via\t: curl",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newSyncAPIForTest(&mockSyncService{
				publishChanges: func(context.Context, gitsync.ChangeSet) (*gitsync.ChangeResult, error) {
					t.Fatal("published a message that names its own actor")
					return nil, nil
				},
			})

			_, err := a.PublishSyncChanges(mcpServiceAccountContext(), SyncChanges{Message: "Update etl\n\n" + trailer})

			var validation *gitsync.ValidationError
			require.ErrorAs(t, err, &validation)
			assert.Equal(t, "message", validation.Field)
		})
	}
}

// Git sync outside REST asks the external policy for the git sync action
// that the REST operations ask for, beyond the mcp.use that admitted the
// request.
func TestSyncDataAsksExternalPolicy(t *testing.T) {
	t.Parallel()

	env := newExternalTestEnv(t, "alice sync.read namespace:default")
	a := newSyncAPIForTest(&mockSyncService{
		getStatusFn: func(context.Context) (*gitsync.OverallStatus, error) {
			return &gitsync.OverallStatus{}, nil
		},
		publishChanges: func(context.Context, gitsync.ChangeSet) (*gitsync.ChangeResult, error) {
			t.Fatal("published without the policy's sync.write")
			return nil, nil
		},
	})
	a.externalAuthz = env.api.externalAuthz

	_, err := a.SyncStatusData(asSubject("alice"))
	require.NoError(t, err)
	_, err = a.PublishSyncChanges(asSubject("alice"), SyncChanges{Message: "Update etl"})
	require.Equal(t, errExternalDenied, err)
	assert.Equal(t, []string{
		"alice sync.read namespace:default",
		"alice sync.read namespace:default",
		"alice sync.write namespace:default",
	}, env.pdp.questions())
}

// A preview shows the text of its items, so one with the base config also
// asks the external policy whether the caller may read the base config.
func TestSyncPreviewOfBaseConfigAsksExternalPolicy(t *testing.T) {
	t.Parallel()

	env := newExternalTestEnv(t,
		"alice sync.read namespace:default", "alice sync.write namespace:default",
		"bob sync.read namespace:default", "bob sync.write namespace:default", "bob base_config.read namespace:default",
	)
	a := newSyncAPIForTest(&mockSyncService{planned: []gitsync.PlannedItem{
		{ItemView: gitsync.ItemView{ID: "base", Kind: gitsync.SyncItemKindBaseConfig}},
	}})
	a.externalAuthz = env.api.externalAuthz

	for subject, want := range map[string]error{"alice": errExternalDenied, "bob": nil} {
		_, _, err := a.PlanSyncChanges(asSubject(subject), SyncChanges{Message: "Update base config"})
		assert.Equal(t, want, err, subject)
		_, err = a.DiscardSyncItems(asSubject(subject), nil, true)
		assert.Equal(t, want, err, subject)
	}
}

// A preview shows the text of its items, so one with a new file also asks the
// external policy whether the caller may edit DAGs.
func TestSyncPreviewOfNewFileAsksExternalPolicy(t *testing.T) {
	t.Parallel()

	env := newExternalTestEnv(t,
		"alice sync.read namespace:default", "alice sync.write namespace:default",
		"bob sync.read namespace:default", "bob sync.write namespace:default", "bob workflows.write namespace:default",
	)
	a := newSyncAPIForTest(&mockSyncService{planned: []gitsync.PlannedItem{
		{ItemView: gitsync.ItemView{ID: "scripts/load.sh", Kind: gitsync.SyncItemKindFile, Status: gitsync.StatusUntracked}},
	}})
	a.externalAuthz = env.api.externalAuthz

	for subject, want := range map[string]error{"alice": errExternalDenied, "bob": nil} {
		_, _, err := a.PlanSyncChanges(asSubject(subject), SyncChanges{Message: "Add load.sh"})
		assert.Equal(t, want, err, subject)
	}
}

// mcpServiceAccountContext is a request of a service account through an MCP
// client whose name holds a newline.
func mcpServiceAccountContext() context.Context {
	return audit.WithSourceContext(context.Background(), &audit.SourceContext{
		Surface:     "mcp",
		ClientName:  "claude\ncode",
		SubjectType: "service_account",
		SubjectName: "bot",
	})
}
