// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package webhookfilter evaluates restricted jq predicates on webhook bodies.
package webhookfilter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itchyny/gojq"
)

var (
	ErrInvalidJSON   = errors.New("webhook filter requires a single JSON body")
	ErrInvalidFilter = errors.New("invalid webhook filter: use only static fields, scalar literals, comparisons, parentheses, and/or")
	ErrTooLong       = errors.New("webhook filter exceeds 4096 bytes")
	errEvaluation    = errors.New("webhook filter evaluation failed")
)

// Validate checks the same restricted language used for deliveries.
func Validate(filter string) error {
	_, err := compile(filter)
	return err
}

func compile(filter string) (*gojq.Code, error) {
	if len(filter) > 4096 {
		return nil, ErrTooLong
	}
	if strings.TrimSpace(filter) == "" {
		return nil, nil
	}
	q, err := gojq.Parse(filter)
	if err != nil || !allowed(q) {
		return nil, ErrInvalidFilter
	}
	code, err := gojq.Compile(q)
	if err != nil {
		return nil, ErrInvalidFilter
	}
	return code, nil
}

// A query can carry definitions even when its final term is a literal.
func allowed(q *gojq.Query) bool {
	if q.Meta != nil || len(q.Imports) != 0 || len(q.FuncDefs) != 0 || len(q.Patterns) != 0 {
		return false
	}
	switch q.Op { //nolint:exhaustive // Reject every operator outside the allowlist, including future additions.
	case gojq.OpEq, gojq.OpNe, gojq.OpGt, gojq.OpGe, gojq.OpLt, gojq.OpLe, gojq.OpAnd, gojq.OpOr:
		return allowed(q.Left) && allowed(q.Right)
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
			return allowed(t.Query)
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
		return index.Start.Term != nil && index.Start.Term.Type == gojq.TermTypeString && allowed(index.Start)
	}
	return index.Name != "" || (index.Str != nil && index.Str.Queries == nil)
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
	code, err := compile(filter)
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
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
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
