// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/spec"
)

func TestStepOutputReaders(t *testing.T) {
	t.Parallel()
	dag, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: upload
    run: echo ${upload.outputs.own}
    output: RECEIPT
  - name: strict
    env:
      URL: ${steps.upload.outputs.url}
    run: echo "$URL" ${steps.upload.outputs.size}
  - name: short
    depends: [upload]
    run: echo ${upload.outputs.url} \${steps.upload.outputs.escaped}
  - name: variable
    depends: [upload]
    run: echo ${RECEIPT}
  - name: captured
    depends: [upload]
    run: echo ${upload.output}
  - id: each
    depends: [upload]
    foreach:
      items: [a]
      key: ${steps.upload.outputs.prefix}-${foreach.index}
      steps:
        - id: send
          run: echo ${steps.upload.outputs.url}
  - name: unrelated
    run: echo ${steps.each.outputs.url}
handler_on:
  exit:
    run: echo ${steps.upload.outputs.url}
`))
	require.NoError(t, err)

	assert.Equal(t, map[string][]string{
		"url":     {"strict", "short", "each", "onExit"},
		"size":    {"strict"},
		"prefix":  {"each"},
		"RECEIPT": {"variable", "captured"},
	}, spec.StepOutputReaders(dag, dag.Steps[0]))
}
