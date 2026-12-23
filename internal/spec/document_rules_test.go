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

func TestValidateDocumentsEdit(t *testing.T) {
	t.Parallel()

	const (
		steps   = "steps:\n  - run: echo ok\n"
		refused = "entrypoint document must not define name"
		kept    = refused + `, but keep the line in this DAG: without it the DAG is called "etl", and its run history, DAG-scoped state, and default queue stay under "legacy"`
		unknown = refused + `; the stored file is not valid YAML, so its name is unknown: keep the line only if the file had it before, as without it its run history, DAG-scoped state, and default queue stay under "legacy"`
		renamed = `this edit changes the name of the DAG from "legacy" to "etl": its run history, DAG-scoped state, and default queue stay under "legacy"; once saved, dagu_change does not accept the name line again, but the web editor does`
	)
	for _, tc := range []struct {
		name     string
		stored   string
		data     string
		errs     []string
		warnings []string
	}{
		{name: "KeptName", stored: "name: legacy\n" + steps, data: "name: 'legacy '\n" + steps, warnings: []string{kept}},
		{name: "KeptFileName", stored: "name: etl\n" + steps, data: "name: etl\n" + steps, warnings: []string{refused + "; it is the file name, so the line can be removed"}},
		{name: "ChangedName", stored: "name: legacy\n" + steps, data: "name: other\n" + steps, errs: []string{refused}},
		{name: "AddedName", stored: steps, data: "name: etl\n" + steps, errs: []string{refused}},
		{name: "DroppedName", stored: "\xef\xbb\xbfname: legacy\n" + steps, data: steps, warnings: []string{renamed}},
		{name: "DroppedFileName", stored: "name: etl\n" + steps, data: steps},
		// The name that a broken file had cannot be read, so the edit that
		// repairs it is told to keep the name only if it was there.
		{name: "NameOfBrokenFile", stored: "name: legacy\nsteps: [\n", data: "name: legacy\n" + steps, warnings: []string{unknown}},
		{
			name:     "OldAndNewBreach",
			stored:   "steps: {}\n",
			data:     "steps: {}\n---\nname: child\n",
			errs:     []string{"document 2 must define steps"},
			warnings: []string{"entrypoint document steps must be a non-empty sequence; the stored DAG breaks this rule already, so the edit is not refused"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			errs, warnings := spec.ValidateDocumentsEdit([]byte(tc.stored), []byte(tc.data), "etl")
			assert.ElementsMatch(t, tc.errs, errs.ToStringList())
			assert.Equal(t, tc.warnings, warnings)
		})
	}
}
