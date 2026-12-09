// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package agentrun holds the parts of an agent.run step that do not depend on
// the CLI: the strict decoder of the typed result and the check of the result
// against a closed schema.
package agentrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// decodeStrict decodes one JSON value. Unlike encoding/json it fails on an
// object that has the same key two times and on text that is not valid UTF-8.
// It also fails on data after the value. Numbers stay json.Number, so an
// integer keeps all its digits.
//
// The error names the path of the duplicate key.
func decodeStrict(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("the JSON text is not valid UTF-8")
	}
	// The token decoder below has no nesting limit. The syntax check of
	// encoding/json has one, so the recursion stays bounded.
	if err := json.Unmarshal(data, new(json.RawMessage)); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeValue(decoder, nil)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return value, nil
}

// jsonPath is the place of a value in the decoded text: an object member or
// a list item of its parent. Each level costs one node, and the text of the
// path is built only for an error.
type jsonPath struct {
	parent *jsonPath
	key    string
	index  int
	item   bool
}

// String returns the path in the form $.key[index].
func (p *jsonPath) String() string {
	var steps []*jsonPath
	for ; p != nil; p = p.parent {
		steps = append(steps, p)
	}
	var b strings.Builder
	b.WriteString("$")
	for _, step := range slices.Backward(steps) {
		if step.item {
			fmt.Fprintf(&b, "[%d]", step.index)
		} else {
			b.WriteString("." + step.key)
		}
	}
	return b.String()
}

func decodeValue(decoder *json.Decoder, path *jsonPath) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delim, isDelim := token.(json.Delim)
	if !isDelim {
		return token, nil
	}
	switch delim {
	case '{':
		object := map[string]any{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, fmt.Errorf("at %s: an object key must be a string", path)
			}
			if _, duplicate := object[key]; duplicate {
				return nil, fmt.Errorf("duplicate field %q at %s", key, path)
			}
			value, err := decodeValue(decoder, &jsonPath{parent: path, key: key})
			if err != nil {
				return nil, err
			}
			object[key] = value
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return object, nil
	case '[':
		list := []any{}
		for i := 0; decoder.More(); i++ {
			value, err := decodeValue(decoder, &jsonPath{parent: path, index: i, item: true})
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return list, nil
	default:
		return nil, fmt.Errorf("unexpected delimiter %v at %s", delim, path)
	}
}

// cutBytes cuts text to at most limit bytes, keeping valid UTF-8, and marks the
// cut with an ellipsis.
func cutBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !isRuneStart(text[cut]) {
		cut--
	}
	return strings.TrimSpace(text[:cut]) + "..."
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
