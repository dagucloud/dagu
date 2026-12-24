// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"fmt"
	"strings"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
)

// envChainDAG returns a DAG whose env entries each refer to every entry
// before them, so each expanded value builds on all of the previous ones.
func envChainDAG(n int) *ir.DAG {
	env := make([]string, n)
	for i := range env {
		var b strings.Builder
		fmt.Fprintf(&b, "E%d=x", i)
		for j := range i {
			fmt.Fprintf(&b, "${E%d}", j)
		}
		env[i] = b.String()
	}
	return &ir.DAG{Name: "env-chain", Env: env}
}

func TestReportValueReferenceNoticesEnvChain(t *testing.T) {
	t.Parallel()

	for _, n := range []int{8, 16, 32} {
		t.Run(fmt.Sprintf("entries-%d", n), func(t *testing.T) {
			t.Parallel()

			var collector cmnvalue.ValueReferenceNoticeCollector
			spec.ReportValueReferenceNotices(envChainDAG(n), &collector)
			assert.Empty(t, collector.Notices())
		})
	}
}

func BenchmarkReportValueReferenceNoticesEnvChain(b *testing.B) {
	for _, n := range []int{16, 32} {
		b.Run(fmt.Sprintf("entries-%d", n), func(b *testing.B) {
			dag := envChainDAG(n)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				var collector cmnvalue.ValueReferenceNoticeCollector
				spec.ReportValueReferenceNotices(dag, &collector)
			}
		})
	}
}
