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
	"strings"
	"unicode/utf8"
)

// errDuplicateField is the error of an object that has the same key two
// times.
var errDuplicateField = errors.New("the result has a duplicate field")

// decodeStrict decodes one JSON value. Unlike encoding/json it fails on an
// object that has the same key two times and on text that is not valid UTF-8.
// It also fails on data after the value. Numbers stay json.Number, so an
// integer keeps all its digits.
//
// No error quotes a key or a value of the text, since either can hold a
// secret.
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
	value, err := decodeValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return value, nil
}

func decodeValue(decoder *json.Decoder) (any, error) {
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
				return nil, errors.New("an object key must be a string")
			}
			if _, duplicate := object[key]; duplicate {
				return nil, errDuplicateField
			}
			value, err := decodeValue(decoder)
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
		for decoder.More() {
			value, err := decodeValue(decoder)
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
		return nil, fmt.Errorf("unexpected delimiter %v", delim)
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
