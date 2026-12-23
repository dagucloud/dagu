// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolRegistry_ToLLMTools(t *testing.T) {
	t.Parallel()

	t.Run("NilRegistry", func(t *testing.T) {
		t.Parallel()

		var r *ToolRegistry
		result := r.ToLLMTools()
		assert.Nil(t, result)
	})

	t.Run("EmptyRegistry", func(t *testing.T) {
		t.Parallel()

		r := &ToolRegistry{
			tools: make(map[string]*toolInfo),
		}
		result := r.ToLLMTools()
		assert.Empty(t, result)
	})

	t.Run("WithTools", func(t *testing.T) {
		t.Parallel()

		r := &ToolRegistry{
			tools: map[string]*toolInfo{
				"search": {
					Name:        "search",
					Description: "Search the web",
					Params: []toolParam{
						{Name: "query", Type: "string", Required: true},
					},
				},
			},
		}
		result := r.ToLLMTools()

		require.Len(t, result, 1)
		assert.Equal(t, "function", result[0].Type)
		assert.Equal(t, "search", result[0].Function.Name)
		assert.Equal(t, "Search the web", result[0].Function.Description)
		assert.Contains(t, result[0].Function.Parameters, "type")
		assert.Contains(t, result[0].Function.Parameters, "properties")
	})
}

func TestToolRegistry_GetDAGByToolName(t *testing.T) {
	t.Parallel()

	t.Run("NilRegistry", func(t *testing.T) {
		t.Parallel()

		var r *ToolRegistry
		dag, ok := r.GetDAGByToolName("test")
		assert.Nil(t, dag)
		assert.False(t, ok)
	})

	t.Run("NotFound", func(t *testing.T) {
		t.Parallel()

		r := &ToolRegistry{
			tools: make(map[string]*toolInfo),
		}
		dag, ok := r.GetDAGByToolName("unknown")
		assert.Nil(t, dag)
		assert.False(t, ok)
	})

	t.Run("Found", func(t *testing.T) {
		t.Parallel()

		testDAG := &ir.DAG{Name: "test-dag"}
		r := &ToolRegistry{
			tools: map[string]*toolInfo{
				"test": {
					Name: "test",
					DAG:  testDAG,
				},
			},
		}
		dag, ok := r.GetDAGByToolName("test")
		assert.Equal(t, testDAG, dag)
		assert.True(t, ok)
	})
}

func TestToolRegistry_GetDAGName(t *testing.T) {
	t.Parallel()

	t.Run("NilRegistry", func(t *testing.T) {
		t.Parallel()

		var r *ToolRegistry
		name, ok := r.GetDAGName("test")
		assert.Empty(t, name)
		assert.False(t, ok)
	})

	t.Run("Found", func(t *testing.T) {
		t.Parallel()

		r := &ToolRegistry{
			dagNames: map[string]string{
				"search_tool": "search-tool-dag",
			},
		}
		name, ok := r.GetDAGName("search_tool")
		assert.Equal(t, "search-tool-dag", name)
		assert.True(t, ok)
	})
}

func TestToolRegistry_HasTools(t *testing.T) {
	t.Parallel()

	t.Run("NilRegistry", func(t *testing.T) {
		t.Parallel()

		var r *ToolRegistry
		assert.False(t, r.HasTools())
	})

	t.Run("EmptyRegistry", func(t *testing.T) {
		t.Parallel()

		r := &ToolRegistry{
			tools: make(map[string]*toolInfo),
		}
		assert.False(t, r.HasTools())
	})

	t.Run("WithTools", func(t *testing.T) {
		t.Parallel()

		r := &ToolRegistry{
			tools: map[string]*toolInfo{
				"test": {},
			},
		}
		assert.True(t, r.HasTools())
	})
}

// A params schema next to the tool DAG file resolves without a working_dir.
func TestNewToolRegistryRelativeSchema(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "schema.json"),
		[]byte(`{"type":"object","properties":{"Q":{"type":"string"}}}`), 0o600))
	file := filepath.Join(dir, "lookup.yaml")
	require.NoError(t, os.WriteFile(file,
		[]byte("name: lookup\nparams:\n  schema: ./schema.json\nsteps:\n  - run: echo ok\n"), 0o600))
	tool, err := spec.Load(context.Background(), file)
	require.NoError(t, err)
	parent := &ir.DAG{Name: "parent", LocalDAGs: map[string]*ir.DAG{"lookup": tool}}
	ctx := runctx.NewContext(context.Background(), parent, "run-1", "/tmp/log")

	registry, err := newRegistryOfDAGs(ctx, []string{"lookup"})
	require.NoError(t, err)
	assert.True(t, registry.HasTools())
}

// A tool DAG in the file of its parent runs as a DAG of that file, also when
// the parent was loaded from a copy of it.
func TestLoadToolDAGSource(t *testing.T) {
	t.Parallel()
	parent := &ir.DAG{Name: "parent", SourceFile: "/dags/parent.yaml",
		LocalDAGs: map[string]*ir.DAG{"lookup": {Name: "lookup", SourceFile: "/tmp/copy.yaml"}}}
	tool, local, err := loadToolDAG(runctx.NewContext(context.Background(), parent, "run-1", "/tmp/log"), "lookup")
	require.NoError(t, err)
	assert.True(t, local)
	assert.Equal(t, "/dags/parent.yaml", tool.SourceFile)
}

// newRegistryOfDAGs builds the registry of a chat step that names the tool DAGs
// in the list form of tools.
func newRegistryOfDAGs(ctx context.Context, dagNames []string) (*ToolRegistry, error) {
	entries := make([]ir.ToolEntry, len(dagNames))
	for i, name := range dagNames {
		entries[i] = ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name, NameFromDAG: true}
	}
	return BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: entries})
}
