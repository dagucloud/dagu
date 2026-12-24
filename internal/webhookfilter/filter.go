// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package webhookfilter evaluates restricted jq predicates on webhook bodies.
package webhookfilter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itchyny/gojq"
)

var (
	ErrInvalidJSON   = errors.New("webhook filter requires a single JSON body")
	ErrInvalidFilter = errors.New(`invalid webhook filter: use static fields, scalar comparisons, parentheses, and/or, or a field piped to contains, startswith, endswith or test with literal strings (Go regexp, optional "i")`)
	ErrTooLong       = errors.New("webhook filter exceeds 4096 bytes")
	errEvaluation    = errors.New("webhook filter evaluation failed")
)

// Validate checks the same restricted language used for deliveries.
func Validate(filter string) error {
	_, err := compile(context.Background(), filter)
	return err
}

func compile(ctx context.Context, filter string) (*gojq.Code, error) {
	if len(filter) > 4096 {
		return nil, ErrTooLong
	}
	if strings.TrimSpace(filter) == "" {
		return nil, nil
	}
	q, err := gojq.Parse(filter)
	c := compiler{regexpBudget: 4096}
	if err != nil || !c.allowed(ctx, q) {
		return nil, ErrInvalidFilter
	}
	code, err := gojq.Compile(q, c.options...)
	if err != nil {
		return nil, ErrInvalidFilter
	}
	return code, nil
}

type compiler struct {
	options      []gojq.CompilerOption
	regexpBudget int
}

// A query can carry definitions even when its final term is a literal.
func plain(q *gojq.Query) bool {
	return q.Meta == nil && len(q.Imports) == 0 && len(q.FuncDefs) == 0 && len(q.Patterns) == 0
}

func (c *compiler) allowed(ctx context.Context, q *gojq.Query) bool {
	if !plain(q) {
		return false
	}
	switch q.Op { //nolint:exhaustive // Reject every operator outside the allowlist, including future additions.
	case gojq.OpEq, gojq.OpNe, gojq.OpGt, gojq.OpGe, gojq.OpLt, gojq.OpLe, gojq.OpAnd, gojq.OpOr:
		return c.allowed(ctx, q.Left) && c.allowed(ctx, q.Right)
	case gojq.OpPipe:
		return c.stringPredicate(ctx, q)
	case 0:
		t := q.Term
		if t == nil {
			return false
		}
		for _, suffix := range t.SuffixList {
			if !staticField(suffix.Index) {
				return false
			}
		}
		switch t.Type { //nolint:exhaustive // Unlisted term types are forbidden.
		case gojq.TermTypeIndex:
			return staticField(t.Index)
		case gojq.TermTypeQuery:
			return c.allowed(ctx, t.Query)
		case gojq.TermTypeTrue, gojq.TermTypeFalse, gojq.TermTypeNull, gojq.TermTypeNumber:
			return len(t.SuffixList) == 0
		case gojq.TermTypeUnary:
			return len(t.SuffixList) == 0 && t.Unary.Op == gojq.OpSub && t.Unary.Term.Type == gojq.TermTypeNumber && len(t.Unary.Term.SuffixList) == 0
		case gojq.TermTypeString:
			return len(t.SuffixList) == 0 && t.Str.Queries == nil
		}
	}
	return false
}

func staticField(index *gojq.Index) bool {
	if index == nil || index.IsSlice {
		return false
	}
	if index.Start != nil {
		// Bracket notation accepts a literal key, never a computed query.
		return literalString(index.Start)
	}
	return index.Name != "" || (index.Str != nil && index.Str.Queries == nil)
}

func literalString(q *gojq.Query) bool {
	t := q.Term
	return plain(q) && t != nil && t.Type == gojq.TermTypeString && len(t.SuffixList) == 0 && t.Str.Queries == nil
}

func fieldName(index *gojq.Index) string {
	if index.Start != nil {
		return index.Start.Term.Str.Str
	}
	if index.Str != nil {
		return index.Str.Str
	}
	return index.Name
}

// Replace only a validated field | predicate pair. jq's native contains also
// accepts arrays and objects, and indexing a non-object can raise an error.
func (c *compiler) stringPredicate(ctx context.Context, q *gojq.Query) bool {
	left, right := q.Left.Term, q.Right.Term
	if !plain(q.Left) || left == nil || left.Type != gojq.TermTypeIndex || !staticField(left.Index) ||
		!plain(q.Right) || right == nil || right.Type != gojq.TermTypeFunc || len(right.SuffixList) != 0 {
		return false
	}
	path := make([]string, 1, 1+len(left.SuffixList))
	path[0] = fieldName(left.Index)
	for _, suffix := range left.SuffixList {
		if !staticField(suffix.Index) {
			return false
		}
		path = append(path, fieldName(suffix.Index))
	}
	match := c.stringMatcher(ctx, right.Func)
	if match == nil {
		return false
	}
	name := "_predicate" + strconv.Itoa(len(c.options))
	c.options = append(c.options, gojq.WithFunction(name, 0, 0, func(value any, _ []any) any {
		for _, key := range path {
			object, ok := value.(map[string]any)
			if !ok {
				return false
			}
			value = object[key]
		}
		text, ok := value.(string)
		if !ok {
			return false
		}
		matched := match(text)
		// Cancellation can look like end-of-input to a regexp anchored at $.
		if ctx.Err() != nil {
			return errEvaluation
		}
		return matched
	}))
	*q = gojq.Query{Term: &gojq.Term{Type: gojq.TermTypeFunc, Func: &gojq.Func{Name: name}}}
	return true
}

type regexpReader struct {
	ctx  context.Context
	text *strings.Reader
}

func (r regexpReader) ReadRune() (rune, int, error) {
	if r.ctx.Err() != nil {
		return 0, 0, io.EOF
	}
	return r.text.ReadRune()
}

// Charge the expanded tree before regexp.Compile simplifies counted repeats.
// Bound each multiplication by the remaining budget, shared by all predicates.
func (c *compiler) chargeRegexp(re *syntax.Regexp, copies int) bool {
	units := max(1, len(re.Rune))
	if units > c.regexpBudget/copies {
		return false
	}
	c.regexpBudget -= units * copies
	if re.Op == syntax.OpRepeat {
		repeats := max(1, re.Min, re.Max)
		if repeats > c.regexpBudget/copies {
			return false
		}
		copies *= repeats
	}
	for _, sub := range re.Sub {
		if !c.chargeRegexp(sub, copies) {
			return false
		}
	}
	return true
}

func (c *compiler) stringMatcher(ctx context.Context, f *gojq.Func) func(string) bool {
	if len(f.Args) < 1 || len(f.Args) > 2 || !literalString(f.Args[0]) {
		return nil
	}
	arg := f.Args[0].Term.Str.Str
	if len(f.Args) == 2 {
		if f.Name != "test" || !literalString(f.Args[1]) || f.Args[1].Term.Str.Str != "i" {
			return nil
		}
		arg = "(?i)" + arg
	}
	switch f.Name {
	case "contains":
		return func(s string) bool { return strings.Contains(s, arg) }
	case "startswith":
		return func(s string) bool { return strings.HasPrefix(s, arg) }
	case "endswith":
		return func(s string) bool { return strings.HasSuffix(s, arg) }
	case "test":
		tree, err := syntax.Parse(arg, syntax.Perl)
		if err != nil || !c.chargeRegexp(tree, 1) {
			return nil
		}
		if re, err := regexp.Compile(arg); err == nil {
			return func(s string) bool {
				return re.MatchReader(regexpReader{ctx: ctx, text: strings.NewReader(s)})
			}
		}
	}
	return nil
}

// gojq normalizes numbers throughout the input before it can observe a
// cancelled context. Bound each conversion, including numbers in unused fields.
const maxNumberBytes = 512

func numbersWithinLimit(value any) bool {
	switch v := value.(type) {
	case json.Number:
		return len(v) <= maxNumberBytes
	case []any:
		for _, item := range v {
			if !numbersWithinLimit(item) {
				return false
			}
		}
	case map[string]any:
		for _, item := range v {
			if !numbersWithinLimit(item) {
				return false
			}
		}
	}
	return true
}

// Match accepts an unfiltered delivery without inspecting its body. Otherwise
// only one boolean true admits the original request, never a transformed value.
func Match(ctx context.Context, filter string, body []byte) (bool, error) {
	if filter == "" {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	code, err := compile(ctx, filter)
	if err != nil {
		return false, err
	}
	if code == nil {
		return true, nil
	}
	// encoding/json silently replaces malformed string bytes with U+FFFD.
	if !utf8.Valid(body) {
		return false, ErrInvalidJSON
	}
	var input any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&input) != nil || len(bytes.Trim(body[dec.InputOffset():], " \t\r\n")) != 0 {
		return false, ErrInvalidJSON
	}
	if !numbersWithinLimit(input) {
		return false, errEvaluation
	}
	iter := code.RunWithContext(ctx, input)
	value, ok := iter.Next()
	if _, failed := value.(error); failed || ctx.Err() != nil {
		return false, errEvaluation
	}
	if !ok || value != true {
		return false, nil
	}
	next, more := iter.Next()
	if _, failed := next.(error); failed || ctx.Err() != nil {
		return false, errEvaluation
	}
	return !more, nil
}
