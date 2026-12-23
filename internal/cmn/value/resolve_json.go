// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/datapath"
	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// resolveJSONPath extracts a value from JSON data using a jq-style path.
func resolveJSONPath(ctx context.Context, varName, jsonStr, path string) (string, bool) {
	raw, ok := parseJSONValue(ctx, varName, jsonStr)
	if !ok {
		return "", false
	}
	value, ok := datapath.Select(ctx, varName, raw, path)
	if !ok {
		return "", false
	}
	return stringifyResolvedValue(value), true
}

func parseJSONValue(ctx context.Context, varName, jsonStr string) (any, bool) {
	var raw any
	decoder := json.NewDecoder(strings.NewReader(jsonStr))
	decoder.UseNumber()
	err := decoder.Decode(&raw)
	if err == nil && decoder.Decode(new(any)) != io.EOF {
		err = fmt.Errorf("expected one JSON value")
	}
	if err != nil {
		logger.Warn(ctx, "Failed to parse JSON",
			slog.String("var", varName),
			tag.Error(err))
		return nil, false
	}
	return NormalizeJSONNumbers(raw), true
}

// DecodeJSON decodes data as one JSON value of any type, with the numbers of
// DecodeJSONObject.
func DecodeJSON(data []byte) (any, error) {
	if err := json.Unmarshal(data, new(any)); err != nil {
		return nil, err
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return NormalizeJSONNumbers(value), nil
}

// DecodeJSONObject decodes data as one JSON object, accepting the same input
// as json.Unmarshal. Numbers decode to float64, except an integer a float64
// cannot hold exactly, which stays a json.Number with every digit. JSON null
// gives a nil map.
func DecodeJSONObject(data []byte) (map[string]any, error) {
	// json.Unmarshal checks the syntax and the float64 range of each number,
	// and reports a failure in its usual form.
	if err := json.Unmarshal(data, new(map[string]any)); err != nil {
		return nil, err
	}
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	NormalizeJSONNumbers(object)
	return object, nil
}

// DecodeJSONArray decodes data as one JSON array, with the numbers of
// DecodeJSONObject. JSON null gives a nil slice.
func DecodeJSONArray(data []byte) ([]any, error) {
	if err := json.Unmarshal(data, new([]any)); err != nil {
		return nil, err
	}
	var array []any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&array); err != nil {
		return nil, err
	}
	NormalizeJSONNumbers(array)
	return array, nil
}

// maxExactInt is the largest magnitude a float64 represents without rounding.
const maxExactInt = 1 << 53

// NormalizeJSONNumbers converts values decoded as json.Number to float64,
// keeping the literal only for integers a float64 cannot hold exactly. Maps and
// slices are normalized in place.
func NormalizeJSONNumbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			if f, err := v.Float64(); err == nil {
				return f
			}
			return v
		}
		if i, err := v.Int64(); err == nil && i <= maxExactInt && i >= -maxExactInt {
			return float64(i)
		}
		return v
	case map[string]any:
		for key, val := range v {
			v[key] = NormalizeJSONNumbers(val)
		}
		return v
	case []any:
		for i, val := range v {
			v[i] = NormalizeJSONNumbers(val)
		}
		return v
	default:
		return v
	}
}

func stringifyResolvedValue(value any) string {
	switch value.(type) {
	case map[string]any, []any:
		if data, err := jsonutil.MarshalUnescaped(value); err == nil {
			return string(data)
		}
	}
	rv := reflect.ValueOf(value)
	//nolint:exhaustive // Only collection kinds need JSON stringification; scalars format as binding values.
	switch rv.Kind() {
	case reflect.Map, reflect.Slice, reflect.Array:
		if data, err := jsonutil.MarshalUnescaped(value); err == nil {
			return string(data)
		}
	}
	return FormatScalar(value)
}
