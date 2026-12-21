// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package state

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

func TestStateExecutorSetGetAndDiff(t *testing.T) {
	t.Parallel()

	stateStore := newStateStoreForTest(t)

	setOut := runStateAction(t, stateStore, opSet, map[string]any{
		"key": "cursors/api",
		"value": map[string]any{
			"last_id": 123,
		},
	})
	assertJSONField(t, setOut, "operation", opSet)
	assertJSONField(t, setOut, "version", float64(1))

	getOut := runStateAction(t, stateStore, opGet, map[string]any{
		"key": "cursors/api",
	})
	var getResult struct {
		Operation string          `json:"operation"`
		Found     bool            `json:"found"`
		Version   int64           `json:"version"`
		Value     json.RawMessage `json:"value"`
	}
	require.NoError(t, json.Unmarshal(getOut.Bytes(), &getResult))
	assert.Equal(t, opGet, getResult.Operation)
	assert.True(t, getResult.Found)
	assert.Equal(t, int64(1), getResult.Version)
	assert.JSONEq(t, `{"last_id":123}`, string(getResult.Value))

	sameOut := runStateAction(t, stateStore, opDiff, map[string]any{
		"key": "cursors/api",
		"value": map[string]any{
			"last_id": 123,
		},
	})
	var sameResult struct {
		Changed bool  `json:"changed"`
		Version int64 `json:"version"`
	}
	require.NoError(t, json.Unmarshal(sameOut.Bytes(), &sameResult))
	assert.False(t, sameResult.Changed)
	assert.Equal(t, int64(1), sameResult.Version)

	changedOut := runStateAction(t, stateStore, opDiff, map[string]any{
		"key": "cursors/api",
		"value": map[string]any{
			"last_id": 456,
		},
	})
	var changedResult struct {
		Changed         bool            `json:"changed"`
		PreviousVersion int64           `json:"previousVersion"`
		Version         int64           `json:"version"`
		Previous        json.RawMessage `json:"previous"`
		Current         json.RawMessage `json:"current"`
	}
	require.NoError(t, json.Unmarshal(changedOut.Bytes(), &changedResult))
	assert.True(t, changedResult.Changed)
	assert.Equal(t, int64(1), changedResult.PreviousVersion)
	assert.Equal(t, int64(2), changedResult.Version)
	assert.JSONEq(t, `{"last_id":123}`, string(changedResult.Previous))
	assert.JSONEq(t, `{"last_id":456}`, string(changedResult.Current))
}

func TestStateExecutorGetDefaultListAndDelete(t *testing.T) {
	t.Parallel()

	stateStore := newStateStoreForTest(t)

	defaultOut := runStateAction(t, stateStore, opGet, map[string]any{
		"key":     "missing",
		"default": "seed",
	})
	var defaultResult struct {
		Found bool            `json:"found"`
		Value json.RawMessage `json:"value"`
	}
	require.NoError(t, json.Unmarshal(defaultOut.Bytes(), &defaultResult))
	assert.False(t, defaultResult.Found)
	assert.JSONEq(t, `"seed"`, string(defaultResult.Value))

	runStateAction(t, stateStore, opSet, map[string]any{"key": "cursors/api", "value": "api"})
	runStateAction(t, stateStore, opSet, map[string]any{"key": "cursors/db", "value": "db"})
	runStateAction(t, stateStore, opSet, map[string]any{"key": "tokens/api", "value": "token"})

	listOut := runStateAction(t, stateStore, opList, map[string]any{
		"prefix": "cursors/",
	})
	var listResult struct {
		Entries []struct {
			Key     string `json:"key"`
			Version int64  `json:"version"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(listOut.Bytes(), &listResult))
	require.Len(t, listResult.Entries, 2)
	assert.Equal(t, "cursors/api", listResult.Entries[0].Key)
	assert.Equal(t, "cursors/db", listResult.Entries[1].Key)

	deleteOut := runStateAction(t, stateStore, opDelete, map[string]any{
		"key": "cursors/api",
	})
	assertJSONField(t, deleteOut, "deleted", true)
}

// with.store names the store of custom scope. Every operation's output
// names it as store, and as namespace for steps that read the deprecated
// key.
func TestStateStore(t *testing.T) {
	t.Parallel()

	stateStore := newStateStoreForTest(t)
	cfg := map[string]any{"scope": "custom", "store": "orders", "key": "cursor", "value": "next"}
	for _, op := range []string{opSet, opGet, opDiff, opList, opDelete} {
		out := runStateAction(t, stateStore, op, cfg)
		assertJSONField(t, out, "store", "orders")
		assertJSONField(t, out, "namespace", "orders")
		if op == opGet {
			assertJSONField(t, out, "found", true)
			assertJSONField(t, out, "value", "next")
		}
	}
}

// with.namespace, the deprecated name of with.store, addresses the same
// store, including state that an earlier version wrote.
func TestStateNamespaceAlias(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dag_state")
	// The ID and data of a record that an earlier version wrote for key
	// cursor in custom store orders.
	require.NoError(t, col.Create(ctx, &persis.Record{
		ID:   "v1/custom/6f7264657273/637572736f72",
		Data: []byte(`{"scope":"custom","namespace":"orders","key":"cursor","value":"stored","version":1,"hash":"h","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`),
	}))
	stateStore := store.NewDAGStateStore(col)

	for _, key := range []string{"namespace", "store"} {
		got := runStateAction(t, stateStore, opGet, map[string]any{"scope": "custom", key: "orders", "key": "cursor"})
		assertJSONField(t, got, "found", true)
		assertJSONField(t, got, "value", "stored")
	}

	runStateAction(t, stateStore, opSet, map[string]any{"scope": "custom", "namespace": "orders", "key": "cursor", "value": "next"})
	got := runStateAction(t, stateStore, opGet, map[string]any{"scope": "custom", "store": "orders", "key": "cursor"})
	assertJSONField(t, got, "value", "next")
}

// Setting both store and its deprecated name namespace fails validation,
// even when they name the same store.
func TestStateStoreAndNamespaceConflict(t *testing.T) {
	t.Parallel()

	err := validateStep(stateStep(opGet, map[string]any{
		"scope":     "custom",
		"store":     "orders",
		"namespace": "orders",
		"key":       "cursor",
	}))
	require.ErrorContains(t, err, "store and namespace are both set")
}

func TestStateCustomScopeRequiresStore(t *testing.T) {
	t.Parallel()

	exec, err := newStateExecutorForTest(t, newStateStoreForTest(t), opGet, map[string]any{"scope": "custom", "key": "cursor"})
	require.NoError(t, err)
	require.ErrorContains(t, exec.Run(context.Background()), "store is required for custom scope")
}

func TestStateUnresolvedStore(t *testing.T) {
	t.Parallel()

	for _, op := range []string{opGet, opSet, opDelete, opList, opDiff} {
		t.Run(op, func(t *testing.T) {
			for _, storeName := range []string{
				"${context.a2a.context_key}",
				"sessions-${context.a2a.context_key}",
			} {
				exec, err := newStateExecutorForTest(t, newStateStoreForTest(t), op, map[string]any{
					"scope": "custom",
					"store": storeName,
					"key":   "session_id",
					"value": "session",
				})
				require.NoError(t, err)
				require.ErrorContains(t, exec.Run(context.Background()), "store contains an unresolved reference")
			}
		})
	}
}

func TestStateLiteralReferenceStore(t *testing.T) {
	t.Parallel()

	stateStore := newStateStoreForTest(t)
	for _, storeName := range []string{"price-$USD", "${params.STORE}", "literal-${context.a2a.context_id}"} {
		t.Run(storeName, func(t *testing.T) {
			runStateAction(t, stateStore, opSet, map[string]any{
				"scope": "custom",
				"store": storeName,
				"key":   "session_id",
				"value": storeName,
			})
			got := runStateAction(t, stateStore, opGet, map[string]any{
				"scope": "custom",
				"store": storeName,
				"key":   "session_id",
			})
			assertJSONField(t, got, "found", true)
			assertJSONField(t, got, "store", storeName)
			assertJSONField(t, got, "value", storeName)
		})
	}
}

func TestStateExecutorRequiresStateStore(t *testing.T) {
	t.Parallel()

	step := stateStep(opSet, map[string]any{"key": "cursor", "value": "x"})
	dag := &ir.DAG{Name: "daily-agent"}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	_, err := newExecutor(ctx, step)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "state store")
}

func TestStateConfigAllowsExpectedVersionExpression(t *testing.T) {
	t.Parallel()

	err := registry.ValidateExecutorConfig(executorType, map[string]any{
		"key":              "cursors/api",
		"value":            "next",
		"expected_version": "${steps.load.outputs.version}",
	})

	require.NoError(t, err)
}

func TestStateStepValidationExpectedVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		expectedVersion any
		wantErr         bool
	}{
		{name: "Integer", expectedVersion: int64(7)},
		{name: "NumericString", expectedVersion: "7"},
		{name: "RuntimeExpression", expectedVersion: "${steps.load.outputs.version}"},
		{name: "InvalidString", expectedVersion: "latest", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateStep(stateStep(opSet, map[string]any{
				"key":              "cursors/api",
				"value":            "next",
				"expected_version": tt.expectedVersion,
			}))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func newStateStoreForTest(t *testing.T) dagrun.StateStore {
	t.Helper()
	return store.NewDAGStateStore(testutil.NewMemoryBackend().Collection("dag_state"))
}

func runStateAction(t *testing.T, stateStore dagrun.StateStore, op string, cfg map[string]any) *bytes.Buffer {
	t.Helper()

	exec, err := newStateExecutorForTest(t, stateStore, op, cfg)
	require.NoError(t, err)

	out := &bytes.Buffer{}
	exec.SetStdout(out)
	require.NoError(t, exec.Run(context.Background()))
	return out
}

func newStateExecutorForTest(t *testing.T, stateStore dagrun.StateStore, op string, cfg map[string]any) (*executorImpl, error) {
	t.Helper()

	step := stateStep(op, cfg)
	dag := &ir.DAG{Name: "daily-agent"}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "", runtime.WithStateStore(stateStore))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	exec, err := newExecutor(ctx, step)
	if err != nil {
		return nil, err
	}
	stateExec, ok := exec.(*executorImpl)
	require.True(t, ok)
	return stateExec, nil
}

func stateStep(op string, cfg map[string]any) ir.Step {
	return ir.Step{
		Name:     "state-step",
		Commands: []ir.CommandEntry{{Command: op}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   executorType,
			Config: cfg,
		},
	}
}

func assertJSONField(t *testing.T, out *bytes.Buffer, field string, want any) {
	t.Helper()
	var result map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	assert.Equal(t, want, result[field])
}
