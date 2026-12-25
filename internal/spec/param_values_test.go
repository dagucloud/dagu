// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readParams returns the params A and B of a child that is started with text.
func readParams(t *testing.T, text string) []string {
	t.Helper()
	child := []byte("params: [{name: A, default: none}, {name: B, default: none}]\nsteps: [{run: 'true'}]\n")
	dag, err := spec.LoadYAML(context.Background(), child, spec.WithParams(text))
	require.NoError(t, err)
	return dag.Params
}

// resolveParams returns params with the references resolved. V is v, U is x y,
// EMPTY is defined and empty, and OBJ holds JSON.
func resolveParams(t *testing.T, params, v string) string {
	t.Helper()
	env := cmnvalue.NewEnvScope(nil, false).
		WithEntries(map[string]string{"V": v, "U": "x y", "EMPTY": "", "OBJ": `{"v":7}`}, cmnvalue.EnvSourceStepEnv)
	resolver := cmnvalue.NewResolver(cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{Env: env})
	got, err := spec.MapParamValues(params, func(text string) (string, error) {
		return resolver.String(context.Background(), text, cmnvalue.SubDAGParamsField("params"))
	})
	require.NoError(t, err)
	return got
}

// The params are the text that a step's params are stored as.
func TestMapParamValues(t *testing.T) {
	t.Parallel()

	const json = `{"k":"a b\n"}`
	tests := []struct {
		name   string
		params string
		v      string // The value of V.
		want   []string
	}{
		{"Reference", `A="${V}" B="keep"`, json, []string{"A=" + json, "B=keep"}},
		{"ReferenceInText", `A="<${V}>" B="keep"`, json, []string{"A=<" + json + ">", "B=keep"}},
		{"TrailingBackslash", `A="${V}" B="keep"`, `dir\`, []string{`A=dir\`, "B=keep"}},
		{"ReferenceInEscapedQuotes", `A="say \"${V}\""`, `a "b"`, []string{`A=say "a "b""`, "B=none"}},
		{"PathBeforeReference", `A="C:\\dir\\${V}"`, `new`, []string{`A=C:\dir\new`, "B=none"}},
		{"EscapedCodes", `A="\101\U0001F600\xe3\x81\x82"`, "", []string{"A=A😀あ", "B=none"}},
		{"NoEscape", `A="C:\new\dir ${V}"`, "x", []string{`A=C:\new\dir x`, "B=none"}},
		{"Escapes", `A="\\n\n\t\u3000" B="C:\\new"`, "", []string{"A=\\n\n\t\u3000", `B=C:\new`}},
		// An agent's argument spells its dollar signs so.
		{"EscapedDollar", `A="\x24V \x24{V}"`, "x", []string{"A=$V ${V}", "B=none"}},

		{"NameBeforeEscape", `A="$V\"bar"`, "foo", []string{`A=foo"bar`, "B=none"}},
		{"EscapeInDefault", `A="${EMPTY:-\"a b\"}"`, "", []string{`A="a b"`, "B=none"}},
		{"PathInDefault", `A="${EMPTY:-C:\\new}"`, "", []string{`A=C:\new`, "B=none"}},
		{"SliceBeforeEscape", `A="${V:0:3}\\"`, "abcdef", []string{`A=abc\`, "B=none"}},

		// A pattern reads the escapes itself.
		{"EscapeInRemovedPattern", `A="${V##*\\}" B="${V%\\*}"`, `C:\new\tab`, []string{"A=tab", `B=C:\new`}},
		{"EscapeInReplacedPattern", `A="${V/\"/\\}"`, `a"b`, []string{`A=a\b`, "B=none"}},
		{"EscapeInEveryReplacedPattern", `A="${V//\\//}"`, `a\b\c`, []string{`A=a/b/c`, "B=none"}},
		{"SlashInRemovedPattern", `A="${V##*/\\}"`, `a/\b/c`, []string{`A=b/c`, "B=none"}},
		{"SlashInReplacement", `A="${V/a/\\b/c}"`, "a", []string{`A=\b/c`, "B=none"}},
		{"OtherReferenceEndsPattern", `A="${V/${V}$V\\}"`, "x", []string{`A=${V/${V}x\}`, "B=none"}},
		{"BraceEndsPattern", `A="${V%\\}*}"`, `dir\`, []string{`A=dir*}`, "B=none"}},
		{"SlashEndsPattern", `A="${V/\\//x}"`, `a\b`, []string{`A=a/xb`, "B=none"}},
		{"ReferenceInPattern", `A="${V%${OBJ.v}\\*}"`, `a7\b`, []string{`A=a`, "B=none"}},
		{"UnfinishedPattern", `A="${V% used\nby $V"`, "x", []string{"A=${V% used\nby x", "B=none"}},
		{"UnfinishedPatternWithReference", `A="${V%\n${OBJ.v}"`, "x", []string{"A=${V%\n7", "B=none"}},
		{"UnfinishedReplacement", `A="${V/$V\n/ x"`, "x", []string{"A=${V/x\n/ x", "B=none"}},
		{"PatternTextInValue", `A="${V} ${UNKNOWN%\\*}"`, `${UNKNOWN%\\*}`, []string{`A=${UNKNOWN%\\*} ${UNKNOWN%\*}`, "B=none"}},
		{"PatternOfUnknownName", `A="${UNKNOWN%\\*}"`, "", []string{`A=${UNKNOWN%\*}`, "B=none"}},

		// A reference that holds a space is stored in several values.
		{"CutReference", `A="${V:-a" "b}" B="keep"`, json, []string{"A=" + json, "B=keep"}},
		{"CutReferenceInText", `A="<$V/${V:-a" "b}/\"$V\">" B="keep"`, `p"q \n`, []string{`A=<p"q \n/p"q \n/"p"q \n">`, "B=keep"}},
		{"CutReferenceTrailingBackslash", `A="${V:-a" "b}" B="keep"`, `dir\`, []string{`A=dir\`, "B=keep"}},
		{"CutDefault", `A="${EMPTY:-say" "\"C:\\new\"\n" "\u3000}"`, "", []string{"A=say \"C:\\new\"\n \u3000", "B=none"}},
		{"CutPattern", `A="${V%%" "*}" B="${V//" "/\\}"`, "a b c", []string{"A=a", `B=a\b\c`}},
		{"CutDefaultWithEscapedQuote", `A="${EMPTY:-a\"" "b}" B="keep"`, "", []string{`A=a" b`, "B=keep"}},
		{"CutApostrophe", `A="${V:-a" it's B="2}"`, "c", []string{"A=c", "B=none"}},
		{"CutTwice", `A="${V:-a" "b}-${EMPTY:-c" "d}"`, "x", []string{"A=x-c d", "B=none"}},
		{"CutTwiceQuotedValue", `A="${V:-a" "b}-${V:-c" "d}" B="keep"`, `p"q \n`, []string{`A=p"q \n-p"q \n`, "B=keep"}},
		{"CutBeforeUnquotedWord", `A="<${V:-hello" big world}> B="keep"`, json, []string{"A=<" + json + ">", "B=keep"}},
		{"CutBeforeUnquotedWordNotASCII", `A="${EMPTY:-my" dir}/全体　Å B="keep"`, "", []string{"A=my dir/全体　Å", "B=keep"}},
		{"CutWithoutColon", `A="${V=a" "b}" B="keep"`, json, []string{"A=" + json, "B=keep"}},
		{"CutDefaultBeforeUnquotedWord", `A="${EMPTY:-C:" C:\new}/ B="keep"`, "", []string{`A=C: C:\new/`, "B=keep"}},
		{"OpeningInOneParamAndEndInAnother", `A="${" B="$V }"`, json, []string{"A=${", "B=" + json + " }"}},
		{"CutAfterReference", `A="${V}${EMPTY:-a" "b}"`, "x", []string{"A=xa b", "B=none"}},
		{"CutAfterNestedReference", `A="${EMPTY:-${OBJ.v}" "b}"`, "", []string{"A=7 b", "B=none"}},
		{"CutBetweenParams", `A="${EMPTY:-x" where a="1" B="}" B="keep"`, "", []string{"A=x where a=1 B=", "B=keep"}},
		{"ReferenceInCutReference", `A="${V:-a" "${U}" "b}" B="${EMPTY:-a" "${U}" "${OBJ.v}!}"`, "c", []string{"A=c", "B=a x y 7!"}},
		{"PathInCutSlice", `A="${V:" "${OBJ.v}}"`, "0123456789", []string{"A=789", "B=none"}},
		{"CutReferenceOfUnknownName", `A="$V${UNKNOWN:-a" "b}$V"`, `p"q`, []string{`A=p"q${UNKNOWN:-a b}p"q`, "B=none"}},
		{"CutReferenceWithoutEnd", `A="${V:-a" B="b"`, "c", []string{"A=${V:-a", "B=b"}},

		{"ReferenceWithoutQuotes", `${V}`, `A="a b" B=c`, []string{"A=a b", "B=c"}},
		{"SpaceInReferenceWithoutQuotes", `${EMPTY:-a b}`, "", []string{"A=a", "B=b"}},
		{"QuotesInDefaultWithoutQuotes", `${EMPTY:- "a b" }`, "", []string{"A=a", "B=b"}},
		{"QuotesInReferenceWithoutQuotes", `${V:- "a b" }`, "c", []string{"A=c", "B=none"}},
		{"ApostropheInAnotherParam", `A="it's" B="<${V}> it's"`, "c", []string{"A=it's", "B=<c> it's"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := resolveParams(t, tt.params, tt.v)
			assert.Equal(t, tt.want, readParams(t, got))
		})
	}
}

// The loader cuts params given as a string or an array at spaces, also within a
// reference. The child gets the value of the reference in every form.
func TestStepParamsWithSpaceInReference(t *testing.T) {
	t.Parallel()

	const value = `p"q C:\new\tab\`
	tests := []struct {
		name   string
		params string // The YAML of with.params.
		want   []string
	}{
		{"Array", `["A=${V:-hello world}", "B=<${EMPTY:-hello world}>"]`, []string{"A=" + value, "B=<hello world>"}},
		{"ArrayWithoutName", `["${V:?V is required}", "${V// /_}"]`, []string{"A=" + value, `B=p"q_C:\new\tab\`}},
		{"ArrayOfObjects", `[{A: "${V:-hello world}"}, {B: "${EMPTY:-hello world}"}]`, []string{"A=" + value, "B=hello world"}},
		{"Object", `{A: "${V:-hello world}", B: "${EMPTY:-hello world}"}`, []string{"A=" + value, "B=hello world"}},
		{"StringWithWords", `"A=${V:-hello world} B=<${EMPTY:-hello big world}>"`, []string{"A=" + value, "B=<hello big world>"}},
		{"String", `"A=${V:---retries=3 --timeout=10} B=${EMPTY:-select * from t where a=1}"`, []string{"A=" + value, "B=select * from t where a=1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte("steps:\n  - action: dag.run\n    with:\n      dag: child\n      params: "+tt.params+"\n"))
			require.NoError(t, err)
			assert.Equal(t, tt.want, readParams(t, resolveParams(t, dag.Steps[0].SubDAG.Params, value)))
		})
	}
}

// Text that looks like a placeholder, as from another call, is text of the value.
func TestMapParamValuesKeepsPlaceholderInValue(t *testing.T) {
	t.Parallel()

	const params = `A="\""`
	var placeholder string
	_, err := spec.MapParamValues(params, func(text string) (string, error) {
		if placeholder == "" {
			placeholder = text
		}
		return text, nil
	})
	require.NoError(t, err)
	require.NotContains(t, placeholder, `"`)

	first := true
	got, err := spec.MapParamValues(params, func(text string) (string, error) {
		if first {
			first = false
			return text + placeholder, nil
		}
		return text, nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{`A="` + placeholder, "B=none"}, readParams(t, got))
}

func TestMapParamValuesReturnsError(t *testing.T) {
	t.Parallel()

	errResolve := errors.New("not resolved")
	for _, params := range []string{`A="${V}"`, `${V}`, `A="${V:-a" "b}"`} {
		_, err := spec.MapParamValues(params, func(text string) (string, error) {
			if strings.HasPrefix(text, "${V") {
				return "", errResolve
			}
			return text, nil
		})
		require.ErrorIs(t, err, errResolve)
	}
}
