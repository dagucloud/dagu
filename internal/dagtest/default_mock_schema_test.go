// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A default mock placeholder that an output's schema rejects makes the case
// invalid, reports the outputs and writes a mock that marks them for
// replacement. A placeholder that matches its schema stays accepted.
func TestDefaultMockChecksOutputSchema(t *testing.T) {
	t.Parallel()

	dir := writeFiles(t, map[string]string{
		"ci.yaml": `steps:
  - id: test
    run: ./run-tests.sh
    outputs:
      - name: report
        type: json
        schema:
          type: object
          required: [passed]
      - name: tag
        schema:
          pattern: "^v[0-9]+$"
      - name: note
        schema:
          type: string
`,
		"ci.test.yaml": `default_mock: {}
cases:
  - name: runs
    expect:
      status: succeeded
`,
	})
	file, err := LoadFile(context.Background(), filepath.Join(dir, "ci.test.yaml"))
	require.NoError(t, err)
	require.Len(t, file.Cases, 1)
	c := file.Cases[0]
	assert.Equal(t, []string{
		`Step "test" needs a mock with output "report"; the default mock value does not match its schema.`,
		`Step "test" needs a mock with output "tag"; the default mock value does not match its schema.`,
	}, findingTexts(c.Errors))
	assert.Equal(t, `mocks:
  test:
    outputs:
      note: ""
      report: null # replace with a value the schema accepts
      tag: "" # replace with a value the schema accepts
`, c.Fix)
}

// A mock under mocks must give each declared output a value its schema
// accepts.
func TestMockOutputsCheckSchema(t *testing.T) {
	t.Parallel()

	dir := writeFiles(t, map[string]string{
		"ci.yaml": `steps:
  - id: test
    run: ./run-tests.sh
    outputs:
      - name: report
        type: json
        schema:
          type: object
          required: [passed]
      - name: tag
        schema:
          pattern: "^v[0-9]+$"
`,
		"ci.test.yaml": `mocks:
  test:
    outputs:
      report: null
      tag: v12
cases:
  - name: runs
    expect:
      status: succeeded
`,
	})
	file, err := LoadFile(context.Background(), filepath.Join(dir, "ci.test.yaml"))
	require.NoError(t, err)
	require.Len(t, file.Cases, 1)
	assert.Equal(t, []string{
		"Field mocks.test.outputs.report does not match its schema.",
	}, findingTexts(file.Cases[0].Errors))
}

func findingTexts(findings []Finding) []string {
	var out []string
	for _, finding := range findings {
		out = append(out, finding.String())
	}
	return out
}
