// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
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
	// for callers that read the name of the field it fails.
	decode *mapstructure.DecodeError
}

func (e *unknownFieldError) Unwrap() error {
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
	if field := stringutil.Closest(key, known); field != "" {
		return fmt.Sprintf("Did you mean %q?", field)
	}
	return ""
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
		var v *ir.ValidationError
		if !errors.As(e, &v) || !v.Located {
			return []error{err}
		}
	}
	return list
}
