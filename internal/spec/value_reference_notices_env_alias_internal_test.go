// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"strings"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportEnvValueReferenceNoticesKeepsLargeJSONAlias(t *testing.T) {
	t.Parallel()

	big := `{"x":1,"pad":"` + strings.Repeat("a", (1<<20)+16) + `"}`
	dag := &ir.DAG{Name: "alias", Env: []string{"A=" + big, "B=${env.A}", "C=${B.x}"}}

	var collector cmnvalue.ValueReferenceNoticeCollector
	scope := reportEnvValueReferenceNotices(
		dag.Env, "env", dag.Name, "", "",
		cmnvalue.DAGEnvField, cmnvalue.EnvSourceDAGEnv,
		cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{}, cmnvalue.NewEnvScope(nil, false),
		newStepOutputNoticeContext(dag), &collector,
	)

	entry, ok := scope.GetEntry("B")
	require.True(t, ok)
	assert.Equal(t, big, entry.Value)
}
