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
		`contains("x")`, `. | contains("x")`, `"x" | contains("x")`, `.x | ascii_downcase`,
		`.x | contains(.y)`, `.x | contains("x";"i")`, `.x | startswith(1)`, `.x | endswith(null)`,
		`.x | test("[")`, `.x | test("(?=x)")`, `.x | test("x";"g")`, `.x | test("x";"")`,
		`.x | test("x";.flags)`, `.x | test("x";"i";"x")`, `.x | test("\(env)")`,
		`.x | contains("x") | not`, `.x | contains("x")?`, `.x[] | contains("x")`,
		`.x | contains("x")[0]`, `.x[.key] | test("x")`, `.x | test(def f: .; "x")`,
		`.x | test("x" | env)`, `(.x | test("x")) or _predicate0`, `.x | contains("x".y)`,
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

func TestRegexpBudget(t *testing.T) {
	// One repeat node plus 819 copies of a five-rune literal.
	const full = `.x | test("(?:abcde){819}")`
	const half = `.x | test("(?:abcd){512}")`
	require.NoError(t, Validate(full))
	require.NoError(t, Validate(half))
	for _, rule := range []string{
		`(` + full + `) or (.x | test("a"))`,
		`(` + half + `) and (` + half + `)`,
		`.x | test("(?:abcdefghij){500,}")`,
		`.x | test("(?:(?:abcdefghij){20}){0,50}")`,
	} {
		require.ErrorIs(t, Validate(rule), ErrInvalidFilter)
		ok, err := Match(t.Context(), rule, []byte(`{"x":"a"}`))
		require.ErrorIs(t, err, ErrInvalidFilter)
		require.False(t, ok)
	}
}

func TestStringPredicates(t *testing.T) {
	const contains = `.comment | contains("/deploy")`
	const command = `.comment | test("^/deploy(\\s|$)"; "i")`
	for _, tc := range []struct {
		filter, body string
		want         bool
	}{
		{contains, `{"comment":"please /deploy"}`, true},
		{contains, `{"comment":"/deployment"}`, true},
		{contains, `{"comment":"/DEPLOY"}`, false},
		{command, `{"comment":"/deploy"}`, true},
		{command, `{"comment":"/DEPLOY staging"}`, true},
		{command, `{"comment":"/deployment"}`, false},
		{`.comment | test("^/deploy")`, `{"comment":"/DEPLOY"}`, false},
		{`.comment | test("^发布 prod$"; "i")`, `{"comment":"发布 PROD"}`, true},
		{`.comment | test("^发布 prod$"; "i")`, `{"comment":"发布 PROD!"}`, false},
		{`.event["comment"] | startswith("发布")`, `{"event":{"comment":"发布服务"}}`, true},
		{`.event.comment | startswith("发布")`, `{"event":{"comment":"请发布"}}`, false},
		{`.["event"]."comment" | endswith("完成")`, `{"event":{"comment":"发布完成"}}`, true},
		{`.comment | endswith("完成")`, `{"comment":"已完成。"}`, false},
		{`(.event.comment | contains("x")) or .ok`, `{"event":1,"ok":true}`, true},
		{`(.comment | startswith("/")) and (.comment | endswith("prod"))`, `{"comment":"/deploy prod"}`, true},
		{`(.comment | startswith("/")) and (.comment | endswith("prod"))`, `{"comment":"/deploy dev"}`, false},
	} {
		require.NoError(t, Validate(tc.filter))
		got, err := Match(t.Context(), tc.filter, []byte(tc.body))
		require.NoError(t, err, tc.filter)
		assert.Equal(t, tc.want, got, "%s on %s", tc.filter, tc.body)
	}
	for _, f := range []string{`contains("")`, `startswith("")`, `endswith("")`, `test(".*")`} {
		for _, body := range []string{`{}`, `{"event":false}`, `{"event":{"comment":null}}`, `{"event":{"comment":[]}}`, `{"event":{"comment":1}}`} {
			got, err := Match(t.Context(), `.event.comment | `+f, []byte(body))
			require.NoError(t, err)
			assert.False(t, got, "%s on %s", f, body)
		}
	}
}

// Cancel during the scan, without depending on machine speed or timers.
type cancelDuringScan struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (c *cancelDuringScan) Err() error {
	c.remaining--
	if c.remaining == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRegexpCancellation(t *testing.T) {
	for _, pattern := range []string{`^a+$`, `a{50}b`} {
		ctx, cancel := context.WithCancel(t.Context())
		scan := &cancelDuringScan{Context: ctx, cancel: cancel, remaining: 32}
		code, err := compile(scan, `.comment | test("`+pattern+`")`)
		require.NoError(t, err)
		// A truncated prefix would match ^a+$ even though the full text does not.
		value, ok := code.RunWithContext(ctx, map[string]any{"comment": strings.Repeat("a", 128) + "!"}).Next()
		cancel()
		require.True(t, ok)
		require.Equal(t, errEvaluation, value)
	}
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
