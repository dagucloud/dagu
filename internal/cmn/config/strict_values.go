// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"math"
	"sort"
)

// The block agent_tools is closed. These helpers read its values and make its
// error messages. The loader changes no value to make it fit.

// showConfigValue shows a raw value in an error message. It names the kind
// of a string, a list or an object and never repeats its content.
func showConfigValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case []any:
		return fmt.Sprintf("a list with %d items", len(v))
	case map[string]any:
		return "an object"
	default:
		return fmt.Sprintf("%v (%T)", v, v)
	}
}

// configInt reads an integer of the YAML file. It accepts no string and no
// number with a decimal point, such as 3.0: the loader does not coerce.
func configInt(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case uint64:
		if v > math.MaxInt64 {
			return 0, false
		}
		return int64(v), true
	}
	return 0, false
}

// sortedMapKeys returns the keys of the map in sorted order.
func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
