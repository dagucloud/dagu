// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package collections

import (
	"encoding/json"
	"strings"
	"sync"
)

// SyncMap wraps a sync.Map to make it JSON serializable.
type SyncMap struct {
	sync.Map
}

// Variables returns a new map of the string entries in "key=value" form.
// Other entries are skipped.
func (m *SyncMap) Variables() map[string]string {
	vars := make(map[string]string)
	m.Range(func(_, value any) bool {
		s, ok := value.(string)
		if !ok {
			return true
		}
		if key, val, found := strings.Cut(s, "="); found {
			vars[key] = val
		}
		return true
	})
	return vars
}

func (m *SyncMap) MarshalJSON() ([]byte, error) {
	tmpMap := make(map[string]any)

	m.Range(func(k, v any) bool {
		tmpMap[k.(string)] = v
		return true
	})

	return json.Marshal(tmpMap)
}

func (m *SyncMap) UnmarshalJSON(data []byte) error {
	var tmpMap map[string]any
	if err := json.Unmarshal(data, &tmpMap); err != nil {
		return err
	}

	for key, value := range tmpMap {
		m.Store(key, value)
	}

	return nil
}

func (m *SyncMap) MarshalJSONIndent(prefix, indent string) ([]byte, error) {
	tmpMap := make(map[string]any)

	m.Range(func(k, v any) bool {
		tmpMap[k.(string)] = v
		return true
	})

	return json.MarshalIndent(tmpMap, prefix, indent)
}
