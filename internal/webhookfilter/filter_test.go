// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package webhookfilter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRestrictedSyntax(t *testing.T) {
	for _, filter := range []string{
		`.`, `..`, `.ref ==`, `.foo?`, `.[]`, `.foo[]`, `.foo[1:]`, `.foo[.key]`, `.foo[0]`, `.foo["x"|.]`,
		`env`, `$ENV`, `input`, `not`, `select(true)`, `true | true`, `true, true`, `false // true`,
		`true or (while(true; .))`, `def f: true; true`, `(def f: true; true)`, `include "m"; true`,
		`.x as $x | true`, `if .x then true else false end`, `try .x`, `reduce .[] as $x (0; .)`,
		`.x = 1`, `1 + 2`, `-.x`, `-1[env]`, `"x" * 1000000`, `[true]`, `{x:true}`, `@json`,
		`"\(.x)"`, `."\(.x)"`, `.x."\(env)"`, `.["\(.x)"]`, `.[def f: .; "x"]`,
	} {
		assert.ErrorIs(t, Validate(filter), ErrInvalidFilter, filter)
		matched, err := Match(t.Context(), filter, []byte(`{}`))
		assert.ErrorIs(t, err, ErrInvalidFilter, filter)
		assert.False(t, matched, filter)
	}
	limit := `true` + strings.Repeat(" ", 4092)
	require.NoError(t, Validate(limit))
	assert.ErrorIs(t, Validate(limit+" "), ErrTooLong)
	_, err := Match(t.Context(), limit+" ", nil)
	assert.ErrorIs(t, err, ErrTooLong)
}

func TestInvalidUTF8(t *testing.T) {
	body := []byte("{\"ok\":true,\"other\":\"\xff\"}")
	matched, err := Match(t.Context(), ".ok", body)
	assert.ErrorIs(t, err, ErrInvalidJSON)
	assert.False(t, matched)
	matched, err = Match(t.Context(), "", body)
	require.NoError(t, err)
	assert.True(t, matched)
}

func TestNumberLimit(t *testing.T) {
	n := strings.Repeat("9", maxNumberBytes)
	body := []byte(`{"id":` + n + `}`)
	matched, err := Match(t.Context(), ".id == "+n, body)
	require.NoError(t, err)
	assert.True(t, matched)
	matched, err = Match(t.Context(), ".id == "+n[:len(n)-1]+"8", body)
	require.NoError(t, err)
	assert.False(t, matched)

	for _, raw := range []string{n + "0", `{"unused":[{"n":-` + n + `}]}`, `[0.` + n + `]`, `{"n":1e` + n + `}`} {
		matched, err := Match(t.Context(), "true", []byte(raw))
		assert.ErrorIs(t, err, errEvaluation)
		assert.False(t, matched)
		matched, err = Match(t.Context(), "", []byte(raw))
		require.NoError(t, err)
		assert.True(t, matched)
	}
}

func TestMatch(t *testing.T) {
	body := []byte(`{"event":{"ok":true,"n":-2,"key-x":"abc"},"id":9007199254740993}`)
	for _, filter := range []string{
		`true`, `.event.ok`, `(.event.n >= -2 and .event.n < 0) or false`, `.event["key-x"] == "abc"`,
		`.["event"]."key-x" != null`, `.id == 9007199254740993`, `.missing == null`,
	} {
		matched, err := Match(t.Context(), filter, body)
		require.NoError(t, err, filter)
		assert.True(t, matched, filter)
	}
	for _, filter := range []string{`false`, `null`, `1`, `"true"`, `.event`, `.missing`, `.id == 9007199254740992`} {
		matched, err := Match(t.Context(), filter, body)
		require.NoError(t, err, filter)
		assert.False(t, matched, filter)
	}
	for _, raw := range []string{"", " ", `{`, `{} {}`, `{} garbage`} {
		matched, err := Match(t.Context(), "true", []byte(raw))
		assert.ErrorIs(t, err, ErrInvalidJSON)
		assert.False(t, matched)
		matched, err = Match(t.Context(), " \n", []byte(raw))
		require.NoError(t, err)
		assert.True(t, matched)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	matched, err := Match(ctx, `true`, body)
	assert.False(t, matched)
	assert.ErrorIs(t, err, errEvaluation)
	matched, err = Match(t.Context(), `.event.n.foo`, body)
	assert.False(t, matched)
	assert.ErrorIs(t, err, errEvaluation)
}
