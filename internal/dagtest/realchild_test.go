// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A real dag.run step and a real handler check the child they start; a
// child named by a reference, and one that does not resolve, make the case
// invalid. dag.enqueue starts no child.
func TestCheckRealChildren(t *testing.T) {
	t.Parallel()

	child, err := spec.LoadYAML(context.Background(), []byte(`
secrets:
  - name: TOKEN
    provider: env
    key: DAGU_DAGTEST_UNSET_TOKEN
steps:
  - id: write
    run: echo child
  - id: say
    action: log.write
    with:
      message: child
`), spec.DeferAllParamEvals())
	require.NoError(t, err)
	resolve := func(name string) (*ir.DAG, error) {
		if name == "child" {
			return child, nil
		}
		return nil, errors.New("not found")
	}
	file := loadTestFile(t, "children.test.yaml")
	c := file.Cases[0]
	require.Empty(t, c.Errors)

	assert.Equal(t, []string{
		`step call, child child, secret TOKEN: In child DAG "child", which step "call" runs for real, secret "TOKEN" needs a test value because a step runs for real; mock step "call" instead.`,
		`step call, child child, step write: In child DAG "child", which step "call" runs for real, step "write" runs a command; mock step "call" instead.`,
		`step dynamic: Step "dynamic" runs child DAG ${params.child}, which is known only during the run, so the step needs a mock.`,
		`step missing: Step "missing" runs child DAG "absent", which cannot be resolved, so the step needs a mock: not found.`,
		`handler_on.exit, child child, secret TOKEN: In child DAG "child", which step "handler_on.exit" runs for real, secret "TOKEN" needs a test value because a step runs for real; mock step "handler_on.exit" instead.`,
		`handler_on.exit, child child, step write: In child DAG "child", which step "handler_on.exit" runs for real, step "write" runs a command; mock step "handler_on.exit" instead.`,
	}, labeledFindings(dagtest.CheckRealChildren(file.DAG, c, resolve)))
}

// labeledFindings returns each finding as its source, then its message.
func labeledFindings(findings []dagtest.Finding) []string {
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Source+": "+f.Message)
	}
	return out
}
