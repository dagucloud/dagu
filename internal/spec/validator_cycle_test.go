// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A graph with a cycle cannot execute (Spec 009), so loading refuses it
// instead of leaving the failure to the run.
func TestLoadRejectsDependencyCycle(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ yaml, cycle string }{
		"self": {`
steps:
  - name: a
    run: echo a
    depends: [a]
`, "a -> a"},
		"two steps": {`
steps:
  - name: a
    run: echo a
    depends: [b]
  - name: b
    run: echo b
    depends: [a]
`, "a -> b -> a"},
		"behind a valid step, by id": {`
steps:
  - name: start
    run: echo start
  - name: first
    id: one
    run: echo 1
    depends: [start, third]
  - name: second
    run: echo 2
    depends: [one]
  - name: third
    run: echo 3
    depends: [second]
`, "first -> third -> second -> first"},
		"in a foreach body": {`
steps:
  - name: each
    foreach:
      items: [1, 2]
      steps:
        - name: a
          run: echo a
          depends: [b]
        - name: b
          run: echo b
          depends: [a]
`, "a -> b -> a"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(tc.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "cyclic dependency: "+tc.cycle)
		})
	}

	t.Run("diamond is not a cycle", func(t *testing.T) {
		t.Parallel()
		_, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: a
    run: echo a
  - name: b
    run: echo b
    depends: [a]
  - name: c
    run: echo c
    depends: [a]
  - name: d
    run: echo d
    depends: [b, c]
`))
		require.NoError(t, err)
	})
}
