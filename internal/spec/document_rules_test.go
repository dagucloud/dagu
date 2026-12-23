// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
)

func TestValidateDocuments(t *testing.T) {
	t.Parallel()

	const steps = "steps:\n  - run: echo ok\n"
	for _, tc := range []struct {
		name string
		data string
		want []string
	}{
		{name: "OneDocument", data: steps},
		{name: "LocalSubDAG", data: steps + "---\nname: child\n" + steps},
		{name: "ByteOrderMark", data: "\xef\xbb\xbf" + steps},
		{name: "AnchoredSteps", data: "steps: &steps\n  - run: echo ok\n"},
		{name: "TaggedSteps", data: "steps: !!seq\n  - run: echo ok\n"},
		{
			name: "EachErrorIsItsOwn",
			data: "name: main\n---\nsteps: {}\n",
			want: []string{
				"entrypoint document must not define name",
				"entrypoint document must define steps",
				"document 2 must define name",
				"document 2 steps must be a non-empty sequence",
			},
		},
		{
			name: "RepeatedName",
			data: steps + "---\nname: child\n" + steps + "---\nname: child\n" + steps,
			want: []string{`DAG document name "child" must be unique`},
		},
		{name: "BlankName", data: steps + "---\nname: ' '\n" + steps, want: []string{"document 2 name must be a non-empty string"}},
		{name: "TrailingEmptyDocument", data: steps + "---\n", want: []string{"document 2 must not be empty"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			errs := spec.ValidateDocuments([]byte(tc.data))
			assert.ElementsMatch(t, tc.want, errs.ToStringList())
		})
	}
}
