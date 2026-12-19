// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package collections_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/collections"
)

func TestSyncMap_MarshalJSON(t *testing.T) {
	tests := []struct {
		name    string
		input   map[string]any
		want    string
		wantErr bool
	}{
		{
			name:    "EmptyMap",
			input:   map[string]any{},
			want:    "{}",
			wantErr: false,
		},
		{
			name: "MapWithStringValues",
			input: map[string]any{
				"key1": "value1",
				"key2": "value2",
			},
			want:    `{"key1":"value1","key2":"value2"}`,
			wantErr: false,
		},
		{
			name: "MapWithMixedValueTypes",
			input: map[string]any{
				"string": "value",
				"number": 42,
				"bool":   true,
				"null":   nil,
			},
			want:    `{"bool":true,"null":null,"number":42,"string":"value"}`,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &collections.SyncMap{}
			for k, v := range tt.input {
				m.Store(k, v)
			}

			got, err := m.MarshalJSON()
			if (err != nil) != tt.wantErr {
				t.Errorf("SyncMap.MarshalJSON() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !jsonEqual(string(got), tt.want) {
				t.Errorf("SyncMap.MarshalJSON() = %v, want %v", string(got), tt.want)
			}
		})
	}
}

func TestSyncMap_UnmarshalJSON(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    map[string]any
		wantErr bool
	}{
		{
			name:    "EmptyJSONObject",
			input:   "{}",
			want:    map[string]any{},
			wantErr: false,
		},
		{
			name:  "JSONObjectWithStringValues",
			input: `{"key1":"value1","key2":"value2"}`,
			want: map[string]any{
				"key1": "value1",
				"key2": "value2",
			},
			wantErr: false,
		},
		{
			name:  "JSONObjectWithMixedValueTypes",
			input: `{"string":"value","number":42,"bool":true,"null":null}`,
			want: map[string]any{
				"string": "value",
				"number": float64(42), // JSON numbers are unmarshaled as float64
				"bool":   true,
				"null":   nil,
			},
			wantErr: false,
		},
		{
			name:    "InvalidJSON",
			input:   `{"key":"value"`,
			want:    nil,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &collections.SyncMap{}
			err := m.UnmarshalJSON([]byte(tt.input))
			if (err != nil) != tt.wantErr {
				t.Errorf("SyncMap.UnmarshalJSON() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr {
				got := make(map[string]any)
				m.Range(func(k, v any) bool {
					got[k.(string)] = v
					return true
				})

				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("SyncMap.UnmarshalJSON() = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestSyncMap_RoundTrip(t *testing.T) {
	original := &collections.SyncMap{}
	original.Store("string", "value")
	original.Store("number", float64(42))
	original.Store("bool", true)
	original.Store("null", nil)

	// Marshal
	data, err := original.MarshalJSON()
	if err != nil {
		t.Fatalf("Failed to marshal: %v", err)
	}

	// Unmarshal
	roundTripped := &collections.SyncMap{}
	err = roundTripped.UnmarshalJSON(data)
	if err != nil {
		t.Fatalf("Failed to unmarshal: %v", err)
	}

	// Compare
	originalMap := make(map[string]any)
	roundTrippedMap := make(map[string]any)

	original.Range(func(k, v any) bool {
		originalMap[k.(string)] = v
		return true
	})

	roundTripped.Range(func(k, v any) bool {
		roundTrippedMap[k.(string)] = v
		return true
	})

	if !reflect.DeepEqual(originalMap, roundTrippedMap) {
		t.Errorf("Round-trip failed. Original: %v, Round-tripped: %v", originalMap, roundTrippedMap)
	}
}

// jsonEqual compares two JSON strings for equality, ignoring field order
func jsonEqual(a, b string) bool {
	var j1, j2 any
	if err := json.Unmarshal([]byte(a), &j1); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(b), &j2); err != nil {
		return false
	}
	return reflect.DeepEqual(j1, j2)
}

func TestSyncMap_VariablesInvalidationAndIsolation(t *testing.T) {
	t.Parallel()
	m := &collections.SyncMap{}
	m.Store("a", "A=1")
	m.Store("b", "B=2")
	m.Store("nonstring", 42)

	vars := m.Variables()
	want := map[string]string{"A": "1", "B": "2"}
	if !reflect.DeepEqual(vars, want) {
		t.Fatalf("Variables() = %v, want %v", vars, want)
	}

	// Mutating the returned map must not corrupt cached state.
	vars["A"] = "mutated"
	vars["C"] = "injected"
	if got := m.Variables(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Variables() after caller mutation = %v, want %v", got, want)
	}

	m.Delete("b")
	if got := m.Variables(); !reflect.DeepEqual(got, map[string]string{"A": "1"}) {
		t.Fatalf("Variables() after Delete = %v, want map[A:1]", got)
	}

	if _, loaded := m.LoadOrStore("c", "C=3"); loaded {
		t.Fatal("LoadOrStore(c) reported loaded=true, want false")
	}
	if got := m.Variables(); !reflect.DeepEqual(got, map[string]string{"A": "1", "C": "3"}) {
		t.Fatalf("Variables() after LoadOrStore = %v, want map[A:1 C:3]", got)
	}

	if prev, loaded := m.Swap("a", "A=10"); !loaded || prev != "A=1" {
		t.Fatalf("Swap(a) = (%v, %v), want (A=1, true)", prev, loaded)
	}
	if got := m.Variables(); !reflect.DeepEqual(got, map[string]string{"A": "10", "C": "3"}) {
		t.Fatalf("Variables() after Swap = %v, want map[A:10 C:3]", got)
	}

	if !m.CompareAndSwap("c", "C=3", "C=30") {
		t.Fatal("CompareAndSwap(c) returned false, want true")
	}
	if got := m.Variables(); !reflect.DeepEqual(got, map[string]string{"A": "10", "C": "30"}) {
		t.Fatalf("Variables() after CompareAndSwap = %v, want map[A:10 C:30]", got)
	}

	if _, loaded := m.LoadAndDelete("c"); !loaded {
		t.Fatal("LoadAndDelete(c) reported loaded=false, want true")
	}
	if got := m.Variables(); !reflect.DeepEqual(got, map[string]string{"A": "10"}) {
		t.Fatalf("Variables() after LoadAndDelete = %v, want map[A:10]", got)
	}

	if !m.CompareAndDelete("a", "A=10") {
		t.Fatal("CompareAndDelete(a) returned false, want true")
	}
	if got := m.Variables(); len(got) != 0 {
		t.Fatalf("Variables() after CompareAndDelete = %v, want empty", got)
	}

	m.Store("d", "D=4")
	_ = m.Variables()
	m.Clear()
	if got := m.Variables(); len(got) != 0 {
		t.Fatalf("Variables() after Clear = %v, want empty", got)
	}
}

func TestSyncMap_ConcurrentStoreDeleteAndVariables(t *testing.T) {
	t.Parallel()
	m := &collections.SyncMap{}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				k := fmt.Sprintf("k-%d-%d", id, i%10)
				m.Store(k, fmt.Sprintf("V_%d=%d", id, i))
				vars := m.Variables()
				vars["scratch"] = "x"
				if i%3 == 0 {
					m.Delete(k)
				}
			}
		}(g)
	}
	wg.Wait()
}
