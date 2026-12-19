// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package collections

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
)

// SyncMap wraps a sync.Map to make it JSON serializable.
type SyncMap struct {
	sync.Map
	mu        sync.Mutex
	variables map[string]string
	version   uint64
}

func (m *SyncMap) invalidateVariables() {
	m.mu.Lock()
	m.version++
	m.variables = nil
	m.mu.Unlock()
}

func (m *SyncMap) Store(key, value any) {
	m.Map.Store(key, value)
	m.invalidateVariables()
}

func (m *SyncMap) Delete(key any) {
	m.Map.Delete(key)
	m.invalidateVariables()
}

func (m *SyncMap) LoadOrStore(key, value any) (actual any, loaded bool) {
	actual, loaded = m.Map.LoadOrStore(key, value)
	if !loaded {
		m.invalidateVariables()
	}
	return actual, loaded
}

func (m *SyncMap) LoadAndDelete(key any) (value any, loaded bool) {
	value, loaded = m.Map.LoadAndDelete(key)
	if loaded {
		m.invalidateVariables()
	}
	return value, loaded
}

func (m *SyncMap) Swap(key, value any) (previous any, loaded bool) {
	previous, loaded = m.Map.Swap(key, value)
	m.invalidateVariables()
	return previous, loaded
}

func (m *SyncMap) CompareAndSwap(key, old, new any) (swapped bool) {
	swapped = m.Map.CompareAndSwap(key, old, new)
	if swapped {
		m.invalidateVariables()
	}
	return swapped
}

func (m *SyncMap) CompareAndDelete(key, old any) (deleted bool) {
	deleted = m.Map.CompareAndDelete(key, old)
	if deleted {
		m.invalidateVariables()
	}
	return deleted
}

func (m *SyncMap) Clear() {
	m.Map.Clear()
	m.invalidateVariables()
}

// Variables returns a snapshot of string entries in "key=value" form.
func (m *SyncMap) Variables() map[string]string {
	m.mu.Lock()
	if m.variables != nil {
		out := maps.Clone(m.variables)
		m.mu.Unlock()
		return out
	}
	ver := m.version
	m.mu.Unlock()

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

	m.mu.Lock()
	if m.version == ver {
		m.variables = vars
	}
	out := maps.Clone(vars)
	m.mu.Unlock()
	return out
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
