// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each unknown key is one error that names where it is, suggests the key
// it may mean, and carries no value or decoder detail. A renamed or removed
// key names its replacement instead of a suggestion.
func TestUnknownFieldErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		{
			name: "StepByID",
			yaml: "steps:\n  - id: backup\n    run: ./backup.sh\n    depnds: [x]\n",
			want: []string{`Step "backup": unknown field "depnds". Did you mean "depends"?`},
		},
		{
			name: "StepByPosition",
			yaml: "steps:\n  - run: echo a\n  - run: echo b\n    timeout_secs: 5\n",
			want: []string{`Step "2": unknown field "timeout_secs". Did you mean "timeout_sec"?`},
		},
		{
			name: "NestedField",
			yaml: "steps:\n  - id: backup\n    run: ./backup.sh\n    retry_policy:\n      limt: 3\n",
			want: []string{`Step "backup" retry_policy: unknown field "limt". Did you mean "limit"?`},
		},
		{
			name: "SeveralKeys",
			yaml: "steps:\n  - name: fetch\n    run: echo a\n    depnds: [x]\n    zzzz: 1\n",
			want: []string{
				`Step "fetch": unknown field "depnds". Did you mean "depends"?`,
				`Step "fetch": unknown field "zzzz".`,
			},
		},
		{
			name: "Handler",
			yaml: "steps:\n  - run: echo a\nhandler_on:\n  failure:\n    run: echo b\n    depnds: [x]\n",
			want: []string{`handler_on.failure: unknown field "depnds". Did you mean "depends"?`},
		},
		{
			name: "TopLevel",
			yaml: "schedul: \"0 1 * * *\"\nsteps:\n  - run: echo a\n",
			want: []string{`DAG: unknown field "schedul". Did you mean "schedule"?`},
		},
		{
			name: "LegacyKey",
			yaml: "steps:\n  - name: a\n    run: echo a\n    workingDir: /tmp\n",
			want: []string{`Step "a": unknown field "workingDir". Did you mean "working_dir"?`},
		},
		{
			name: "RemovedKey",
			yaml: "steps:\n  - name: a\n    run: echo a\n    dir: /tmp\n",
			want: []string{`Step "a": unknown field "dir". It is no longer supported; use "working_dir".`},
		},
		{
			// Spec 103 removed the key: the action decides whether a step is
			// an agent step.
			name: "UntrustedKey",
			yaml: "steps:\n  - name: a\n    run: echo a\n    untrusted: true\n",
			want: []string{`Step "a": unknown field "untrusted".`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "dag.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0o600))
			_, err := Load(context.Background(), path, SkipSchemaValidation())
			require.Error(t, err)
			list, ok := errors.AsType[ir.ErrorList](err)
			require.True(t, ok, err.Error())
			assert.Equal(t, tc.want, list.ToStringList())
		})
	}
}

// A suggestion is the closest known key within two edits and a third of
// the length of the key, the first in lexicographic order on a tie.
func TestClosestKey(t *testing.T) {
	t.Parallel()

	known := []string{"depends", "deps", "description", "dir_name"}
	assert.Equal(t, "depends", closestKey("depnds", known))
	assert.Equal(t, "depends", closestKey("dpeends", known), "an adjacent transposition is one edit")
	assert.Equal(t, "deps", closestKey("dep", known), "one edit is a third of three letters")
	assert.Empty(t, closestKey("de", known), "two edits are more than a third of two letters")
	assert.Empty(t, closestKey("zzzzzz", known))
	assert.Equal(t, "ab", closestKey("abc", []string{"ac", "ab"}), "a tie goes to the first key in order")
}
