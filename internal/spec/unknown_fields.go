// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/go-viper/mapstructure/v2"
)

// invalidKeysPrefix starts the message of a decode error about unknown keys.
const invalidKeysPrefix = "has invalid keys: "

// unknownFieldError is a key that the field at location does not define.
type unknownFieldError struct {
	// location names the field, such as `Step "backup" retry_policy`.
	location string
	key      string
	// hint follows the error, such as a field the key may mean.
	hint string
	// decode is the decode error that reports the key, kept on the chain
	// for callers that read the name of the field it fails. It is nil for a
	// key that a check of the step reports.
	decode *mapstructure.DecodeError
}

func (e *unknownFieldError) Unwrap() error {
	if e.decode == nil {
		return nil
	}
	return e.decode
}

func (e *unknownFieldError) Error() string {
	message := fmt.Sprintf("%s: unknown field %q.", e.location, e.key)
	if e.hint != "" {
		message += " " + e.hint
	}
	return message
}

// unknownFields returns one error for each key that err, an error of
// decoding into target, reports as unknown, with the location that locate
// gives the path of its field ("" for target itself). It returns nil when
// err reports anything else, so that error stays as it is.
func unknownFields(err error, target reflect.Type, locate func(path string) string) ir.ErrorList {
	decodeErrs, ok := unknownKeyErrors(err)
	if !ok {
		return nil
	}
	var errs ir.ErrorList
	for _, de := range decodeErrs {
		path := de.Name()
		if path == target.String() {
			// A key at the top is reported under the target's type name.
			path = ""
		}
		known := fieldNamesAt(target, path)
		keys := strings.TrimPrefix(de.Unwrap().Error(), invalidKeysPrefix)
		for key := range strings.SplitSeq(keys, ", ") {
			errs = append(errs, &unknownFieldError{location: locate(path), key: key, hint: keyHint(key, known), decode: de})
		}
	}
	return errs
}

// unknownKeyErrors returns the decode errors about unknown keys that err
// joins, and false when err joins any other error.
func unknownKeyErrors(err error) ([]*mapstructure.DecodeError, bool) {
	var found []*mapstructure.DecodeError
	other := false
	var walk func(error)
	walk = func(err error) {
		if de, ok := err.(*mapstructure.DecodeError); ok && strings.HasPrefix(de.Unwrap().Error(), invalidKeysPrefix) {
			found = append(found, de)
			return
		}
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range e.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(e.Unwrap())
		default:
			other = true
		}
	}
	walk(err)
	return found, len(found) > 0 && !other
}

// fieldNamesAt returns the keys that the field at path of t defines, or nil
// when path does not lead to a struct. A path segment such as steps[0] or
// [deploy] steps into an element.
func fieldNamesAt(t reflect.Type, path string) []string {
	t = derefType(t)
	if path != "" {
		for segment := range strings.SplitSeq(path, ".") {
			name, _, indexed := strings.Cut(segment, "[")
			if name != "" {
				field, ok := fieldByKey(t, name)
				if !ok {
					return nil
				}
				t = derefType(field.Type)
			}
			if indexed && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map) {
				t = derefType(t.Elem())
			}
		}
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var names []string
	for field := range t.Fields() {
		if key := yamlKey(field); key != "" {
			names = append(names, key)
		}
	}
	return names
}

// fieldByKey returns the field of struct t whose YAML key is key.
func fieldByKey(t reflect.Type, key string) (reflect.StructField, bool) {
	if t.Kind() != reflect.Struct {
		return reflect.StructField{}, false
	}
	for field := range t.Fields() {
		if yamlKey(field) == key {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

// yamlKey returns the key a field decodes from, or "" for none.
func yamlKey(field reflect.StructField) string {
	if !field.IsExported() {
		return ""
	}
	name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
	if name == "-" || name == "" {
		return ""
	}
	return name
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// keyHint returns the sentence that follows the error of an unknown key: the
// replacement of a renamed or removed key, else the known key it may mean.
func keyHint(key string, known []string) string {
	if hint, ok := removedKeyHint[key]; ok {
		return hint
	}
	if snake, ok := legacyToSnakeCaseKey[key]; ok {
		return fmt.Sprintf("Did you mean %q?", snake)
	}
	return nameHint(key, known)
}

// nameHint returns the sentence that suggests the known name that name may
// mean, or "" when none is close or name is known itself.
func nameHint(name string, known []string) string {
	if match := closestKey(name, known); match != "" && match != name {
		return fmt.Sprintf("Did you mean %q?", match)
	}
	return ""
}

// suggest returns err followed by the known name that name, which err is
// about, may mean, or err itself when none is close.
func suggest(err error, name string, known []string) error {
	if hint := nameHint(name, known); hint != "" {
		return fmt.Errorf("%w. %s", err, hint)
	}
	return err
}

// atLocation returns err as an error of field, with value, that starts with
// location and reads as that message alone.
func atLocation(location, field string, value any, err error) error {
	return &ir.ValidationError{Field: field, Value: value, Err: fmt.Errorf("%s: %w", location, err), Located: true}
}

// locateStep returns err with location, which names a step or handler, in
// front of each of its errors that names no step yet. field is the field that
// holds the step, and value finds the step in it: the step as written, its
// name, or nil for none.
func locateStep(location, field string, value any, err error) error {
	return mapErrors(err, func(e error) error {
		if isLocated(e) {
			return e
		}
		return atLocation(location, field, value, e)
	})
}

// mapErrors returns fn of err, or of each error when err is a list.
func mapErrors(err error, fn func(error) error) error {
	list, ok := err.(ir.ErrorList)
	if !ok {
		return fn(err)
	}
	mapped := make(ir.ErrorList, 0, len(list))
	for _, e := range list {
		mapped = append(mapped, mapErrors(e, fn))
	}
	return mapped
}

// unknownStepKey returns the error of key, which the part of a step that
// location names does not define. The error is one of field, with value.
func unknownStepKey(location, field, key string, value any, known []string) error {
	return &ir.ValidationError{
		Field:   field,
		Value:   value,
		Err:     &unknownFieldError{location: location, key: key, hint: nameHint(key, known)},
		Located: true,
	}
}

// withKeyError is the error of a with that has a key its action does not
// define, or lacks a key that the action requires.
type withKeyError struct {
	message string
	// unknown is the key that the action does not define, or "" for a
	// missing key.
	unknown string
	// known lists the keys that the action defines, or the missing ones.
	known []string
}

func (e *withKeyError) Error() string { return e.message }

// missingWithKey returns the error of with, which has none of keys.
func missingWithKey(with map[string]any, message string, keys ...string) error {
	return ir.NewValidationError("with", with, &withKeyError{message: message, known: keys})
}

// unsupportedWithKey returns the error of key, which is in with and not among
// the known keys.
func unsupportedWithKey(with map[string]any, message, key string, known ...string) error {
	return ir.NewValidationError("with", with, &withKeyError{message: message, unknown: key, known: known})
}

// locateWithKey names the step at location, written as raw, in err when err
// is about a mistyped key of its with: one the action does not define, or
// one close to a key that is missing. Any other error stays as it is.
func locateWithKey(err error, location string, raw map[string]any) error {
	keyErr, ok := errors.AsType[*withKeyError](err)
	if !ok {
		return err
	}
	if keyErr.unknown != "" {
		return atLocation(location, "with."+keyErr.unknown, raw, suggest(keyErr, keyErr.unknown, keyErr.known))
	}
	with, _ := raw["with"].(map[string]any)
	for _, key := range sortedKeys(with) {
		if !slices.Contains(keyErr.known, key) && closestKey(key, keyErr.known) != "" {
			return unknownStepKey(within(location)("with"), "with."+key, key, raw, keyErr.known)
		}
	}
	return err
}

// maxSuggestLen is the longest name that gets a suggestion, in bytes. It
// bounds the work of closestKey, whose names come from the DAG.
const maxSuggestLen = 255

// closestKey returns the known key that key may mean: the one at the least
// Damerau-Levenshtein distance, at most 2 and at most a third of the length
// of key, and the first in lexicographic order on a tie. It returns "" when
// no key is that close, or key is longer than maxSuggestLen.
func closestKey(key string, known []string) string {
	if len(key) > maxSuggestLen {
		return ""
	}
	best, bestDistance := "", 3
	length := utf8.RuneCountInString(key)
	for _, candidate := range slices.Sorted(slices.Values(known)) {
		// The distance is at least the difference of the lengths.
		if diff := utf8.RuneCountInString(candidate) - length; diff >= bestDistance || -diff >= bestDistance {
			continue
		}
		d := editDistance(key, candidate)
		if d < bestDistance && d*3 <= len(key) {
			best, bestDistance = candidate, d
		}
	}
	return best
}

// editDistance returns the Damerau-Levenshtein distance between a and b,
// counting an adjacent transposition as one edit (the optimal string
// alignment distance).
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}

// stepLocation names a step in an error: by its id, else its name, else
// its position counted from 1.
func stepLocation(raw map[string]any, idx int) string {
	for _, key := range []string{"id", "name"} {
		if value, ok := raw[key].(string); ok && value != "" {
			return fmt.Sprintf("Step %q", value)
		}
	}
	return fmt.Sprintf("Step %q", fmt.Sprint(idx+1))
}

// within returns the locate function of the fields of a step or other
// field named base: base itself, or base followed by the field path.
func within(base string) func(path string) string {
	return func(path string) string {
		if path == "" {
			return base
		}
		return base + " " + path
	}
}

// mapStepLocation names a field of a step of the map form of steps, whose
// path starts with the step's key in brackets.
func mapStepLocation(path string) string {
	key, rest, _ := strings.Cut(strings.TrimPrefix(path, "["), "]")
	return within(fmt.Sprintf("Step %q", key))(strings.TrimPrefix(rest, "."))
}

// locatedErrors wraps each error of errs as a validation error of field,
// with value, that reads as the error alone.
func locatedErrors(field string, value any, errs ir.ErrorList) ir.ErrorList {
	out := make(ir.ErrorList, 0, len(errs))
	for _, err := range errs {
		out = append(out, &ir.ValidationError{Field: field, Value: value, Err: err, Located: true})
	}
	return out
}

// splitLocated returns the errors of err, an error list of located errors,
// one by one, so each reads as an error of its own, and err alone
// otherwise.
func splitLocated(err error) []error {
	list, ok := err.(ir.ErrorList)
	if !ok || len(list) == 0 {
		return []error{err}
	}
	for _, e := range list {
		if !isLocated(e) {
			return []error{err}
		}
	}
	return list
}

// isLocated reports whether the first validation error of err is a located
// one.
func isLocated(err error) bool {
	v, ok := errors.AsType[*ir.ValidationError](err)
	return ok && v.Located
}
