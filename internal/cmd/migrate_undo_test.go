// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/stretchr/testify/assert"
)

// The question names what goes back, what does not, and why, and counts the
// names past the third.
func TestWriteUndoPlan(t *testing.T) {
	t.Parallel()
	updated := time.Date(2027, 1, 10, 9, 12, 0, 0, time.Local)
	var out strings.Builder

	writeUndoPlan(&out, "/srv/dagu/data", &migration.UndoPlan{
		UpdatedAt: updated, Runs: 4030, RunsSince: 18,
		Secrets:    []string{"slack-token"},
		Namespaces: []migration.AsideNamespace{{Name: "mobile", Runs: 3}, {Name: "old", Deleting: true}},
		DAGDirs:    []string{"/srv/dagu/namespaces/mobile"},
		Disabled:   []string{"user a", "user b", "user c", "user d"},
	})

	assert.Equal(t, `This gives the data in /srv/dagu/data back to Dagu v2.

  Goes back:    4030 runs, 18 of them made since the update
  As before the update of 2027-01-10 09:12:
                secrets, profiles, notification routes, incident policies, views
                The secret slack-token changed since then and gets its old value back.
  Set aside:    namespace "mobile", created since the update, with 3 runs
                namespace "old", which was being deleted
  Disabled:     user a, user b, user c, and 1 more, with no role in the default namespace, whose DAGs v2 shows every account
  Not touched:  DAG files
                v2 does not load those in /srv/dagu/namespaces/mobile
`, out.String())
}
