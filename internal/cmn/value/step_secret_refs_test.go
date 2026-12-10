// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package value_test

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The names that a text refers to, for the check of Spec 103 that a step does
// not refer to a secret that it does not get.
func TestEnvReferenceNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{"echo ${TOKEN}", []string{"TOKEN"}},
		{"echo $TOKEN and $TOKEN", []string{"TOKEN"}},
		{"echo ${env.TOKEN}", []string{"TOKEN"}},
		{"echo ${TOKEN:-default}", []string{"TOKEN"}},
		{"echo ${#TOKEN} ${A:-${#B}}", []string{"TOKEN", "A", "B"}},
		{"echo '${TOKEN}'", []string{"TOKEN"}},
		{`echo \${TOKEN} \$OTHER`, nil},
		{"echo ${steps.build.outputs.x} ${params.p}", nil},
		{"echo $1 ${A} $B_2", []string{"A", "B_2"}},
		// The word of an operator such as :- can refer to more names, at any depth.
		{"echo ${A:-$B}", []string{"A", "B"}},
		{"echo ${A:-${B}}", []string{"A", "B"}},
		{"echo ${A:-${env.B:-$C}} $B", []string{"A", "B", "C"}},
		{`echo ${A:-\$B} ${A:-${steps.build.outputs.x}}`, []string{"A"}},
		{"", nil},
	} {
		assert.Equal(t, tc.want, value.EnvReferenceNames(tc.raw), tc.raw)
	}
}

func TestParamReferenceNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{"bench-${params.DEVICE_ID}", []string{"DEVICE_ID"}},
		{"${params.A}-${params.B}-${params.A}", []string{"A", "B"}},
		{"${params.cfg.device} ${params.items[0]}", []string{"cfg", "items"}},
		{`\${params.A} $params.A $1 ${A} ${env.B} ${consts.C}`, nil},
		{"${params}", nil},
		{"", nil},
	} {
		assert.Equal(t, tc.want, value.ParamReferenceNames(tc.raw), tc.raw)
	}
}

// The names whose value Dagu writes into a text, for the check of Spec 104. A
// POSIX shell that runs the text reads a plain $NAME itself, but not a braced
// name or a path into a variable, which Dagu resolves.
func TestInsertedEnvNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw             string
		shellReadsNames bool
		want            []string
	}{
		{`test "$V" = pass`, false, []string{"V"}},
		{`test "$V" = pass`, true, nil},
		{`test "${V}" = pass`, true, []string{"V"}},
		{`echo ${V:-x} ${#V}`, true, []string{"V"}},
		{`echo ${V.status}`, false, []string{"V"}},
		{`echo $V.status`, true, []string{"V"}},
		{`echo "$V". done`, true, nil},
		{`echo ${A:-$V}`, true, []string{"A", "V"}},
		{`echo \$V ${steps.verify.outputs.v}`, false, nil},
	} {
		assert.Equal(t, tc.want, value.InsertedEnvNames(tc.raw, tc.shellReadsNames), tc.raw)
	}
}

// Without drops the winning entry of a name, and the value that it shadows
// does not come back.
func TestEnvScopeWithout(t *testing.T) {
	t.Parallel()

	scope := value.NewEnvScope(nil, false).
		WithEntry("A", "base", value.EnvSourceDAGEnv).
		WithEntry("A", "secret", value.EnvSourceSecret).
		WithEntryOrigin("B", "kept", value.EnvSourceParam, "origin")
	filtered := scope.Without(func(entry value.EnvEntry) bool { return entry.Source == value.EnvSourceSecret })

	_, ok := filtered.Get("A")
	assert.False(t, ok)
	entry, ok := filtered.GetEntry("B")
	assert.True(t, ok)
	assert.Equal(t, value.EnvEntry{Key: "B", Value: "kept", Source: value.EnvSourceParam, Origin: "origin"}, entry)
	got, _ := scope.Get("A")
	assert.Equal(t, "secret", got, "the original scope does not change")
}

// Without keeps the values that are masked but are not variables, and the mark
// of an output restored masked, so a filtered scope still masks them and still
// reports a read of the output.
func TestEnvScopeWithoutKeepsMasks(t *testing.T) {
	t.Parallel()

	scope := value.NewEnvScope(nil, false).
		WithMaskedSecrets(map[string]string{"ssh-credential:key": "key-value"}).
		WithStepOutputs(map[string]string{"TOKEN": "*******"}, "fetch", "TOKEN")
	filtered := scope.Without(func(value.EnvEntry) bool { return false })

	assert.Equal(t, map[string]string{"ssh-credential:key": "key-value"}, filtered.AllSecrets())

	ctx := value.TrackMaskedReads(value.WithEnvScope(context.Background(), filtered))
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: filtered})
	_, err := resolver.String(ctx, "token=${TOKEN}", value.ExecutorConfigField("with.message"))
	require.NoError(t, err)
	var read *value.MaskedReadError
	require.ErrorAs(t, value.MaskedRead(ctx), &read)
	assert.Equal(t, value.MaskedReadError{Step: "fetch", Output: "TOKEN"}, *read)
}
