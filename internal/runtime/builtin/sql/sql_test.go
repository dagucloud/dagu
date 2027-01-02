// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sql_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sqlexec "github.com/dagucloud/dagu/v3/internal/runtime/builtin/sql"
	// Import drivers for testing
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/sql/drivers/postgres"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/sql/drivers/sqlite"
)

func TestParseConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		config  map[string]any
		wantErr bool
		check   func(*testing.T, *sqlexec.Config)
	}{
		{
			name: "basic config",
			config: map[string]any{
				"dsn": "postgres://localhost/test",
			},
			wantErr: false,
			check: func(t *testing.T, cfg *sqlexec.Config) {
				assert.Equal(t, "postgres://localhost/test", cfg.DSN)
				assert.Equal(t, "jsonl", cfg.OutputFormat)
				assert.Equal(t, 60, cfg.Timeout)
			},
		},
		{
			name: "full config",
			config: map[string]any{
				"dsn":             "postgres://localhost/test",
				"timeout":         120,
				"transaction":     true,
				"isolation_level": "serializable",
				"output_format":   "csv",
				"headers":         true,
				"max_rows":        1000,
			},
			wantErr: false,
			check: func(t *testing.T, cfg *sqlexec.Config) {
				assert.Equal(t, 120, cfg.Timeout)
				assert.True(t, cfg.Transaction)
				assert.Equal(t, "serializable", cfg.IsolationLevel)
				assert.Equal(t, "csv", cfg.OutputFormat)
				assert.True(t, cfg.Headers)
				assert.Equal(t, 1000, cfg.MaxRows)
			},
		},
		{
			name:    "missing dsn",
			config:  map[string]any{},
			wantErr: true,
		},
		{
			name: "invalid output format",
			config: map[string]any{
				"dsn":           "postgres://localhost/test",
				"output_format": "invalid",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := sqlexec.ParseConfig(context.Background(), tt.config)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tt.check != nil {
				tt.check(t, cfg)
			}
		})
	}
}

func TestConvertNamedToPositional(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		query       string
		params      map[string]any
		placeholder string
		wantQuery   string
		wantParams  []any
		wantErr     bool
	}{
		{
			name:        "single parameter",
			query:       "SELECT * FROM users WHERE id = :id",
			params:      map[string]any{"id": 123},
			placeholder: "$",
			wantQuery:   "SELECT * FROM users WHERE id = $1",
			wantParams:  []any{123},
			wantErr:     false,
		},
		{
			name:        "multiple parameters",
			query:       "SELECT * FROM users WHERE name = :name AND status = :status",
			params:      map[string]any{"name": "Alice", "status": "active"},
			placeholder: "$",
			wantQuery:   "SELECT * FROM users WHERE name = $1 AND status = $2",
			wantParams:  []any{"Alice", "active"},
			wantErr:     false,
		},
		{
			name:        "repeated parameter",
			query:       "SELECT * FROM users WHERE id = :id OR parent_id = :id",
			params:      map[string]any{"id": 123},
			placeholder: "$",
			wantQuery:   "SELECT * FROM users WHERE id = $1 OR parent_id = $1",
			wantParams:  []any{123},
			wantErr:     false,
		},
		{
			name:        "question mark placeholder",
			query:       "SELECT * FROM users WHERE id = :id",
			params:      map[string]any{"id": 123},
			placeholder: "?",
			wantQuery:   "SELECT * FROM users WHERE id = ?",
			wantParams:  []any{123},
			wantErr:     false,
		},
		{
			name:        "missing parameter",
			query:       "SELECT * FROM users WHERE id = :id",
			params:      map[string]any{"other": 123},
			placeholder: "$",
			wantErr:     true,
		},
		{
			name:        "no parameters in query",
			query:       "SELECT * FROM users",
			params:      map[string]any{"id": 123},
			placeholder: "$",
			wantQuery:   "SELECT * FROM users",
			wantParams:  nil,
			wantErr:     false,
		},
		{
			name:        "postgres type cast is not a parameter",
			query:       "SELECT id::text, created_at::timestamptz FROM users WHERE id = :id",
			params:      map[string]any{"id": 42},
			placeholder: "$",
			wantQuery:   "SELECT id::text, created_at::timestamptz FROM users WHERE id = $1",
			wantParams:  []any{42},
			wantErr:     false,
		},
		{
			name:        "colon inside string literal is preserved",
			query:       "SELECT * FROM events WHERE tag = 'env:prod' AND note = 'it''s :fine' AND id = :id",
			params:      map[string]any{"id": 42, "prod": "wrong", "fine": "wrong"},
			placeholder: "$",
			wantQuery:   "SELECT * FROM events WHERE tag = 'env:prod' AND note = 'it''s :fine' AND id = $1",
			wantParams:  []any{42},
			wantErr:     false,
		},
		{
			name:        "colon inside quoted identifier is preserved",
			query:       `SELECT "col:name" FROM events WHERE id = :id`,
			params:      map[string]any{"id": 42},
			placeholder: "$",
			wantQuery:   `SELECT "col:name" FROM events WHERE id = $1`,
			wantParams:  []any{42},
			wantErr:     false,
		},
		{
			name:        "colon inside line and block comments is ignored",
			query:       "SELECT * FROM users -- filter :note\n/* also :ignored */ WHERE id = :id",
			params:      map[string]any{"id": 42},
			placeholder: "$",
			wantQuery:   "SELECT * FROM users -- filter :note\n/* also :ignored */ WHERE id = $1",
			wantParams:  []any{42},
			wantErr:     false,
		},
		{
			name:        "postgres escape string",
			query:       `SELECT E'it\'s :x', :id`,
			params:      map[string]any{"id": 42},
			placeholder: "$",
			wantQuery:   `SELECT E'it\'s :x', $1`,
			wantParams:  []any{42},
		},
		{
			name:        "postgres dollar-quoted strings",
			query:       "SELECT $$ :x $$, $tag$ :y $tag$, :id",
			params:      map[string]any{"id": 42},
			placeholder: "$",
			wantQuery:   "SELECT $$ :x $$, $tag$ :y $tag$, $1",
			wantParams:  []any{42},
		},
		{
			name:        "sqlite bracket identifier",
			query:       "SELECT 1 AS [it's :x], :id",
			params:      map[string]any{"id": 42},
			placeholder: "?",
			wantQuery:   "SELECT 1 AS [it's :x], ?",
			wantParams:  []any{42},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotQuery, gotParams, err := sqlexec.ConvertNamedToPositional(tt.query, tt.params, tt.placeholder)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantQuery, gotQuery)
			assert.Equal(t, tt.wantParams, gotParams)
		})
	}
}

func TestExtractParamNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query string
		want  []string
	}{
		{
			name:  "single param",
			query: "SELECT * FROM users WHERE id = :id",
			want:  []string{"id"},
		},
		{
			name:  "multiple params",
			query: "SELECT * FROM users WHERE name = :name AND status = :status",
			want:  []string{"name", "status"},
		},
		{
			name:  "repeated params",
			query: "SELECT * FROM users WHERE id = :id OR parent_id = :id",
			want:  []string{"id"},
		},
		{
			name:  "no params",
			query: "SELECT * FROM users",
			want:  nil,
		},
		{
			name:  "ignores casts literals and comments",
			query: "SELECT id::text, 'a:b' /* :c */ FROM users -- :d\nWHERE id = :id",
			want:  []string{"id"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := sqlexec.ExtractParamNames(tt.query)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestJSONLWriter(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewJSONLWriter(&buf, "null")

	err := writer.WriteHeader([]string{"id", "name", "amount"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{1, "Alice", 100.5})
	require.NoError(t, err)

	err = writer.WriteRow([]any{2, "Bob", nil})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, `"id":1`)
	assert.Contains(t, output, `"name":"Alice"`)
	assert.Contains(t, output, `"amount":100.5`)
	assert.Contains(t, output, `"name":"Bob"`)
	assert.Contains(t, output, `"amount":null`)
}

func TestCSVWriter(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewCSVWriter(&buf, "NULL", true)

	err := writer.WriteHeader([]string{"id", "name"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{1, "Alice"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{2, nil})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "id,name")
	assert.Contains(t, output, "1,Alice")
	assert.Contains(t, output, "2,NULL")
}

func TestJSONWriter(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewJSONWriter(&buf, "null")

	err := writer.WriteHeader([]string{"id", "name"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{1, "Alice"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{2, "Bob"})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, `"id": 1`)
	assert.Contains(t, output, `"name": "Alice"`)
	assert.Contains(t, output, `"name": "Bob"`)
	// Should be an array
	assert.True(t, output[0] == '[')
}

// A value keeps &, < and > in json and jsonl output instead of being written
// as \u0026, \u003c and \u003e. The json array keeps its indented layout.
func TestJSONWritersKeepHTMLCharacters(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		new  func(*bytes.Buffer) sqlexec.ResultWriter
		want string
	}{
		{"JSON", func(b *bytes.Buffer) sqlexec.ResultWriter { return sqlexec.NewJSONWriter(b, "null") }, "[\n  {\n    \"note\": \"a&b <x>\"\n  }\n]\n"},
		{"JSONL", func(b *bytes.Buffer) sqlexec.ResultWriter { return sqlexec.NewJSONLWriter(b, "null") }, "{\"note\":\"a&b <x>\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			writer := tc.new(&buf)
			require.NoError(t, writer.WriteHeader([]string{"note"}))
			require.NoError(t, writer.WriteRow([]any{"a&b <x>"}))
			require.NoError(t, writer.Close())

			assert.Equal(t, tc.want, buf.String())
		})
	}
}

func TestDriverRegistry(t *testing.T) {
	t.Parallel()

	// Test that drivers are registered
	postgres, ok := sqlexec.GetDriver("postgres")
	assert.True(t, ok)
	assert.NotNil(t, postgres)
	assert.Equal(t, "postgres", postgres.Name())

	sqlite, ok := sqlexec.GetDriver("sqlite")
	assert.True(t, ok)
	assert.NotNil(t, sqlite)
	assert.Equal(t, "sqlite", sqlite.Name())

	// Test unknown driver
	_, ok = sqlexec.GetDriver("unknown")
	assert.False(t, ok)
}

func TestSanitizeIdentifier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input   string
		wantErr bool
	}{
		{"users", false},
		{"user_table", false},
		{"schema.table", false},
		{"Table123", false},
		{"123table", true},
		{"user-table", true},
		{"user;table", true},
		{"", true},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s_wantErr_%v", tt.input, tt.wantErr), func(t *testing.T) {
			t.Parallel()

			_, err := sqlexec.SanitizeIdentifier(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		query   string
		params  map[string]any
		wantErr bool
	}{
		{
			name:    "all params provided",
			query:   "SELECT * FROM users WHERE id = :id AND name = :name",
			params:  map[string]any{"id": 1, "name": "Alice"},
			wantErr: false,
		},
		{
			name:    "missing param",
			query:   "SELECT * FROM users WHERE id = :id AND name = :name",
			params:  map[string]any{"id": 1},
			wantErr: true,
		},
		{
			name:    "extra params ok",
			query:   "SELECT * FROM users WHERE id = :id",
			params:  map[string]any{"id": 1, "extra": "ignored"},
			wantErr: false,
		},
		{
			name:    "no params needed",
			query:   "SELECT * FROM users",
			params:  map[string]any{},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := sqlexec.ValidateParams(tt.query, tt.params)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// Helper function to create an executor via the registry
func newSQLiteExecutor(t *testing.T, ctx context.Context, step ir.Step) (executor.Executor, error) {
	t.Helper()

	exec, err := executor.NewExecutor(ctx, step)
	if err == nil {
		attachExecutorCleanup(t, exec)
	}
	return exec, err
}

func attachExecutorCleanup(t *testing.T, exec executor.Executor) {
	t.Helper()

	t.Cleanup(func() {
		require.NoError(t, executor.CloseExecutor(exec))
	})
}

func TestSQLiteExecutor_InMemory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Create a step with SQLite config
	step := ir.Step{
		Name: "test-sqlite",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": ":memory:",
			},
		},
		Script: `
			CREATE TABLE test (id INTEGER PRIMARY KEY, name TEXT);
			INSERT INTO test (name) VALUES ('Alice'), ('Bob');
			SELECT * FROM test;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exec.SetStdout(&stdout)
	exec.SetStderr(&stderr)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "Alice")
	assert.Contains(t, output, "Bob")
}

func TestSQLiteExecutor_FileDB(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// Create a step with SQLite file database
	step := ir.Step{
		Name: "test-sqlite-file",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": "file:" + dbPath + "?mode=rwc",
			},
		},
		Script: `
			CREATE TABLE IF NOT EXISTS counter (id INTEGER PRIMARY KEY, value INTEGER);
			INSERT INTO counter (value) VALUES (42);
			SELECT value FROM counter;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "42")

	// Verify file was created
	_, err = os.Stat(dbPath)
	assert.NoError(t, err)
}

func TestSQLiteExecutor_RelativeScriptFile(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "query.sql"), []byte("SELECT 42 AS value;"), 0o600))
	ctx := runtime.WithEnv(context.Background(), runtime.Env{WorkingDir: workDir})

	exec, err := newSQLiteExecutor(t, ctx, ir.Step{
		Name: "test-sqlite-script-file",
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "sqlite",
			Config: map[string]any{"dsn": ":memory:"},
		},
		Script: "file://query.sql",
	})
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	require.NoError(t, exec.Run(ctx))
	assert.Contains(t, stdout.String(), "42")
}

func TestSQLiteExecutor_Transaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	step := ir.Step{
		Name: "test-transaction",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":         ":memory:",
				"transaction": true,
			},
		},
		Script: `
			CREATE TABLE accounts (id INTEGER PRIMARY KEY, balance INTEGER);
			INSERT INTO accounts (balance) VALUES (100), (200);
			UPDATE accounts SET balance = balance - 50 WHERE id = 1;
			UPDATE accounts SET balance = balance + 50 WHERE id = 2;
			SELECT SUM(balance) as total FROM accounts;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// Total should be 300 (100 + 200, unchanged by transfer)
	output := stdout.String()
	assert.Contains(t, output, "300")
}

func TestSQLiteExecutor_OutputFormats(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	tests := []struct {
		name         string
		outputFormat string
		headers      bool
		contains     []string
		notContains  []string
	}{
		{
			name:         "jsonl",
			outputFormat: "jsonl",
			contains:     []string{`"id":1`, `"name":"Alice"`},
		},
		{
			name:         "csv with headers",
			outputFormat: "csv",
			headers:      true,
			contains:     []string{"id,name", "1,Alice"},
		},
		{
			name:         "csv without headers",
			outputFormat: "csv",
			headers:      false,
			contains:     []string{"1,Alice"},
			notContains:  []string{"id,name"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			step := ir.Step{
				Name: "test-format",
				ExecutorConfig: ir.ExecutorConfig{
					Type: "sqlite",
					Config: map[string]any{
						"dsn":           ":memory:",
						"output_format": tt.outputFormat,
						"headers":       tt.headers,
					},
				},
				Script: `
					CREATE TABLE test (id INTEGER, name TEXT);
					INSERT INTO test VALUES (1, 'Alice');
					SELECT * FROM test;
				`,
			}

			exec, err := newSQLiteExecutor(t, ctx, step)
			require.NoError(t, err)

			var stdout bytes.Buffer
			exec.SetStdout(&stdout)

			err = exec.Run(ctx)
			require.NoError(t, err)

			output := stdout.String()
			for _, s := range tt.contains {
				assert.Contains(t, output, s)
			}
			for _, s := range tt.notContains {
				assert.NotContains(t, output, s)
			}
		})
	}
}

// A timestamp must keep the fraction the database stored. A whole second has none.
func TestSQLiteExecutor_KeepsFractionalSeconds(t *testing.T) {
	t.Parallel()

	const script = `
CREATE TABLE events (created_at TIMESTAMP);
INSERT INTO events VALUES ('2024-01-15 10:30:00.123456'), ('2024-01-15 10:30:01');
SELECT created_at FROM events ORDER BY rowid;
`
	for format, want := range map[string]string{
		"jsonl": `{"created_at":"2024-01-15T10:30:00.123456Z"}
{"created_at":"2024-01-15T10:30:01Z"}
`,
		"json": `[
  {
    "created_at": "2024-01-15T10:30:00.123456Z"
  },
  {
    "created_at": "2024-01-15T10:30:01Z"
  }
]
`,
		"csv": "2024-01-15T10:30:00.123456Z\n2024-01-15T10:30:01Z\n",
	} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			exec, err := newSQLiteExecutor(t, ctx, ir.Step{
				Name: "step",
				ExecutorConfig: ir.ExecutorConfig{Type: "sqlite", Config: map[string]any{
					"dsn":           filepath.Join(t.TempDir(), "test.db"),
					"output_format": format,
				}},
				Script: script,
			})
			require.NoError(t, err)
			var stdout bytes.Buffer
			exec.SetStdout(&stdout)
			exec.SetStderr(io.Discard)
			require.NoError(t, exec.Run(ctx))

			assert.Equal(t, want, stdout.String())
		})
	}
}

// A RETURNING clause on its own line returns its rows like one on the same
// line.
func TestSQLiteExecutor_ReturningOnNewLine(t *testing.T) {
	t.Parallel()

	const insert = "INSERT INTO users (name) VALUES ('alice')\nRETURNING id, name"
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "test.db"))

	run := func(step ir.Step) string {
		step.ExecutorConfig = ir.ExecutorConfig{Type: "sqlite", Config: map[string]any{"dsn": dsn}}
		exec, err := newSQLiteExecutor(t, context.Background(), step)
		require.NoError(t, err)
		var stdout bytes.Buffer
		exec.SetStdout(&stdout)
		exec.SetStderr(io.Discard)
		require.NoError(t, exec.Run(context.Background()))
		return stdout.String()
	}

	assert.Equal(t, "{\"id\":1,\"name\":\"alice\"}\n",
		run(ir.Step{Name: "script", Script: "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);\n" + insert + ";"}))
	assert.Equal(t, "{\"id\":2,\"name\":\"alice\"}\n",
		run(ir.Step{Name: "query", Commands: []ir.CommandEntry{{CmdWithArgs: insert}}}))
}

// EXPLAIN prints the plan, and only describes the statement it names.
func TestSQLiteExecutor_Explain(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	exec, err := newSQLiteExecutor(t, ctx, ir.Step{
		Name:           "explain",
		ExecutorConfig: ir.ExecutorConfig{Type: "sqlite", Config: map[string]any{"dsn": ":memory:"}},
		Script: `CREATE TABLE users (id INTEGER);
INSERT INTO users VALUES (1);
EXPLAIN QUERY PLAN DELETE FROM users WHERE id = 1;
SELECT count(*) AS n FROM users;`,
	})
	require.NoError(t, err)
	var stdout bytes.Buffer
	exec.SetStdout(&stdout)
	exec.SetStderr(io.Discard)
	require.NoError(t, exec.Run(ctx))

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], `"detail":"SCAN users"`)
	assert.Equal(t, `{"n":1}`, lines[1])
}

func TestSQLiteExecutor_MaxRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	step := ir.Step{
		Name: "test-maxrows",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":      ":memory:",
				"max_rows": 2,
			},
		},
		Script: `
			CREATE TABLE numbers (n INTEGER);
			INSERT INTO numbers VALUES (1), (2), (3), (4), (5);
			SELECT n FROM numbers ORDER BY n;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	// Should only have 2 rows
	assert.Contains(t, output, `"n":1`)
	assert.Contains(t, output, `"n":2`)
	assert.NotContains(t, output, `"n":3`)
}

// --- Additional Unit Tests for Extended Coverage ---

func TestParseConfig_IsolationLevels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		level   string
		wantErr bool
	}{
		{"read_committed", "read_committed", false},
		{"repeatable_read", "repeatable_read", false},
		{"serializable", "serializable", false},
		{"default", "default", false},
		{"empty is valid", "", false},
		{"invalid", "invalid_level", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			config := map[string]any{
				"dsn":             "postgres://localhost/test",
				"isolation_level": tt.level,
			}
			_, err := sqlexec.ParseConfig(context.Background(), config)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestParseConfig_Streaming(t *testing.T) {
	t.Parallel()

	config := map[string]any{
		"dsn":         "postgres://localhost/test",
		"streaming":   true,
		"output_file": "/tmp/output.jsonl",
	}

	cfg, err := sqlexec.ParseConfig(context.Background(), config)
	require.NoError(t, err)
	assert.True(t, cfg.Streaming)
	assert.Equal(t, "/tmp/output.jsonl", cfg.OutputFile)
}

func TestParseConfig_AdvisoryLock(t *testing.T) {
	t.Parallel()

	config := map[string]any{
		"dsn":           "postgres://localhost/test",
		"advisory_lock": "my_pipeline_lock",
	}

	cfg, err := sqlexec.ParseConfig(context.Background(), config)
	require.NoError(t, err)
	assert.Equal(t, "my_pipeline_lock", cfg.AdvisoryLock)
}

func TestParseConfig_FileLock(t *testing.T) {
	t.Parallel()

	config := map[string]any{
		"dsn":       "file:./test.db",
		"file_lock": true,
	}

	cfg, err := sqlexec.ParseConfig(context.Background(), config)
	require.NoError(t, err)
	assert.True(t, cfg.FileLock)
}

func TestParseConfig_Import(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		config  map[string]any
		wantErr bool
		check   func(*testing.T, *sqlexec.Config)
	}{
		{
			name: "basic import config",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file": "/path/to/data.csv",
					"table":      "users",
				},
			},
			wantErr: false,
			check: func(t *testing.T, cfg *sqlexec.Config) {
				require.NotNil(t, cfg.Import)
				assert.Equal(t, "/path/to/data.csv", cfg.Import.InputFile)
				assert.Equal(t, "users", cfg.Import.Table)
				assert.Equal(t, "csv", cfg.Import.Format)       // auto-detected
				assert.Equal(t, 1000, cfg.Import.BatchSize)     // default
				assert.Equal(t, "error", cfg.Import.OnConflict) // default
			},
		},
		{
			name: "full import config",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file":  "/path/to/data.tsv",
					"table":       "users",
					"format":      "tsv",
					"has_header":  true,
					"delimiter":   "\t",
					"columns":     []string{"name", "age"},
					"null_values": []string{"NA", "N/A"},
					"batch_size":  500,
					"on_conflict": "ignore",
					"skip_rows":   1,
					"max_rows":    1000,
					"dry_run":     true,
				},
			},
			wantErr: false,
			check: func(t *testing.T, cfg *sqlexec.Config) {
				require.NotNil(t, cfg.Import)
				assert.Equal(t, "tsv", cfg.Import.Format)
				require.NotNil(t, cfg.Import.HasHeader)
				assert.True(t, *cfg.Import.HasHeader)
				assert.Equal(t, "\t", cfg.Import.Delimiter)
				assert.Equal(t, []string{"name", "age"}, cfg.Import.Columns)
				assert.Equal(t, []string{"NA", "N/A"}, cfg.Import.NullValues)
				assert.Equal(t, 500, cfg.Import.BatchSize)
				assert.Equal(t, "ignore", cfg.Import.OnConflict)
				assert.Equal(t, 1, cfg.Import.SkipRows)
				assert.Equal(t, 1000, cfg.Import.MaxRows)
				assert.True(t, cfg.Import.DryRun)
			},
		},
		{
			name: "import with jsonl format",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file": "/path/to/data.jsonl",
					"table":      "users",
				},
			},
			wantErr: false,
			check: func(t *testing.T, cfg *sqlexec.Config) {
				require.NotNil(t, cfg.Import)
				assert.Equal(t, "jsonl", cfg.Import.Format) // auto-detected
			},
		},
		{
			name: "missing input_file",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"table": "users",
				},
			},
			wantErr: true,
		},
		{
			name: "missing table",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file": "/path/to/data.csv",
				},
			},
			wantErr: true,
		},
		{
			name: "invalid format",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file": "/path/to/data.csv",
					"table":      "users",
					"format":     "xml",
				},
			},
			wantErr: true,
		},
		{
			name: "invalid on_conflict",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file":  "/path/to/data.csv",
					"table":       "users",
					"on_conflict": "crash",
				},
			},
			wantErr: true,
		},
		{
			name: "negative batch_size",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file": "/path/to/data.csv",
					"table":      "users",
					"batch_size": -1,
				},
			},
			wantErr: true,
		},
		{
			name: "on_conflict replace",
			config: map[string]any{
				"dsn": "file:./test.db",
				"import": map[string]any{
					"input_file":  "/path/to/data.csv",
					"table":       "users",
					"on_conflict": "replace",
				},
			},
			wantErr: false,
			check: func(t *testing.T, cfg *sqlexec.Config) {
				require.NotNil(t, cfg.Import)
				assert.Equal(t, "replace", cfg.Import.OnConflict)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := sqlexec.ParseConfig(context.Background(), tt.config)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tt.check != nil {
				tt.check(t, cfg)
			}
		})
	}
}

// --- Integration Tests for CSV/JSONL Import ---

func TestSQLiteExecutor_ImportCSV(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create CSV file
	csvPath := filepath.Join(tmpDir, "users.csv")
	csvContent := "name,age,city\nAlice,30,NYC\nBob,25,LA\nCharlie,35,Chicago\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	// Create database file
	dbPath := filepath.Join(tmpDir, "test.db")

	// First create the table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE users (name TEXT, age INTEGER, city TEXT);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Now import the CSV
	importStep := ir.Step{
		Name: "import-users",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file": csvPath,
					"table":      "users",
					"format":     "csv",
					"has_header": true,
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)

	err = importExec.Run(ctx)
	require.NoError(t, err)

	// Check metrics
	metricsOutput := stderr.String()
	assert.Contains(t, metricsOutput, `"rows_imported":3`)
	assert.Contains(t, metricsOutput, `"status":"completed"`)

	// Verify imported data
	verifyStep := ir.Step{
		Name: "verify",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "SELECT * FROM users ORDER BY name;",
	}

	verifyExec, err := newSQLiteExecutor(t, ctx, verifyStep)
	require.NoError(t, err)

	var stdout bytes.Buffer
	verifyExec.SetStdout(&stdout)
	require.NoError(t, verifyExec.Run(ctx))

	output := stdout.String()
	assert.Contains(t, output, "Alice")
	assert.Contains(t, output, "Bob")
	assert.Contains(t, output, "Charlie")
}

func TestSQLiteExecutor_ImportCSV_NoHeader(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create CSV file without header
	csvPath := filepath.Join(tmpDir, "data.csv")
	csvContent := "Alice,30,NYC\nBob,25,LA\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE users (name TEXT, age INTEGER, city TEXT);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Import with explicit columns
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file": csvPath,
					"table":      "users",
					"has_header": false,
					"columns":    []string{"name", "age", "city"},
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)
	require.NoError(t, importExec.Run(ctx))

	assert.Contains(t, stderr.String(), `"rows_imported":2`)
}

func TestSQLiteExecutor_ImportJSONL(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create JSONL file
	jsonlPath := filepath.Join(tmpDir, "users.jsonl")
	jsonlContent := `{"name":"Alice","age":30,"city":"NYC"}
{"name":"Bob","age":25,"city":"LA"}
`
	require.NoError(t, os.WriteFile(jsonlPath, []byte(jsonlContent), 0o644))

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE users (name TEXT, age INTEGER, city TEXT);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Import JSONL
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file": jsonlPath,
					"table":      "users",
					"columns":    []string{"name", "age", "city"},
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)
	require.NoError(t, importExec.Run(ctx))

	assert.Contains(t, stderr.String(), `"rows_imported":2`)
}

func TestSQLiteExecutor_ImportJSONLKeepsIntegers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	jsonlPath := filepath.Join(tmpDir, "users.jsonl")
	jsonlContent := `{"id":1234567890123456789,"code":12345,"score":1.5}
{"id":1234567890123456788,"code":67890,"score":2}
`
	require.NoError(t, os.WriteFile(jsonlPath, []byte(jsonlContent), 0o644))
	dbPath := filepath.Join(tmpDir, "test.db")

	run := func(script string, config map[string]any) string {
		config["dsn"] = dbPath
		exec, err := newSQLiteExecutor(t, ctx, ir.Step{
			Name:           "step",
			ExecutorConfig: ir.ExecutorConfig{Type: "sqlite", Config: config},
			Script:         script,
		})
		require.NoError(t, err)
		var stdout bytes.Buffer
		exec.SetStdout(&stdout)
		exec.SetStderr(io.Discard)
		require.NoError(t, exec.Run(ctx))
		return stdout.String()
	}

	run("CREATE TABLE users (id INTEGER, code TEXT, score REAL);", map[string]any{})
	run("", map[string]any{"import": map[string]any{"input_file": jsonlPath, "table": "users"}})
	got := run("SELECT id, code, score FROM users ORDER BY rowid;", map[string]any{"output_format": "csv"})

	assert.Equal(t, "1234567890123456789,12345,1.5\n1234567890123456788,67890,2\n", got)
}

func TestSQLiteExecutor_ImportWithTransaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create CSV file
	csvPath := filepath.Join(tmpDir, "data.csv")
	csvContent := "value\n1\n2\n3\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE numbers (value INTEGER);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Import with transaction
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":         dbPath,
				"transaction": true,
				"import": map[string]any{
					"input_file": csvPath,
					"table":      "numbers",
					"has_header": true,
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)
	require.NoError(t, importExec.Run(ctx))

	assert.Contains(t, stderr.String(), `"rows_imported":3`)
}

func TestSQLiteExecutor_ImportDryRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create CSV file
	csvPath := filepath.Join(tmpDir, "data.csv")
	csvContent := "name\nAlice\nBob\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE users (name TEXT);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Import with dry run
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file": csvPath,
					"table":      "users",
					"has_header": true,
					"dry_run":    true,
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)
	require.NoError(t, importExec.Run(ctx))

	// Should show rows imported (in dry run mode, counted but not inserted)
	assert.Contains(t, stderr.String(), `"rows_imported":2`)

	// Verify table is empty (dry run didn't insert)
	verifyStep := ir.Step{
		Name: "verify",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "SELECT COUNT(*) as cnt FROM users;",
	}

	verifyExec, err := newSQLiteExecutor(t, ctx, verifyStep)
	require.NoError(t, err)

	var stdout bytes.Buffer
	verifyExec.SetStdout(&stdout)
	require.NoError(t, verifyExec.Run(ctx))

	// Count should be 0 because dry run doesn't insert
	assert.Contains(t, stdout.String(), `"cnt":0`)
}

func TestSQLiteExecutor_ImportIgnoreConflict(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table with unique constraint
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: `
			CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);
			INSERT INTO users VALUES (1, 'Existing');
		`,
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Create CSV with conflicting id
	csvPath := filepath.Join(tmpDir, "data.csv")
	csvContent := "id,name\n1,Alice\n2,Bob\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	// Import with ignore
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file":  csvPath,
					"table":       "users",
					"has_header":  true,
					"on_conflict": "ignore",
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)
	require.NoError(t, importExec.Run(ctx))

	// Verify id=1 still has original name (Existing), and id=2 was inserted
	verifyStep := ir.Step{
		Name: "verify",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "SELECT * FROM users ORDER BY id;",
	}

	verifyExec, err := newSQLiteExecutor(t, ctx, verifyStep)
	require.NoError(t, err)

	var stdout bytes.Buffer
	verifyExec.SetStdout(&stdout)
	require.NoError(t, verifyExec.Run(ctx))

	output := stdout.String()
	assert.Contains(t, output, "Existing") // Original row preserved
	assert.Contains(t, output, "Bob")      // New row inserted
}

func TestSQLiteExecutor_ImportMaxRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create CSV file with many rows
	csvPath := filepath.Join(tmpDir, "data.csv")
	csvContent := "value\n1\n2\n3\n4\n5\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE numbers (value INTEGER);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Import with max_rows limit
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file": csvPath,
					"table":      "numbers",
					"has_header": true,
					"max_rows":   3,
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)
	require.NoError(t, importExec.Run(ctx))

	// Should only import 3 rows
	assert.Contains(t, stderr.String(), `"rows_imported":3`)
}

func TestSQLiteExecutor_ImportSkipRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create CSV file
	csvPath := filepath.Join(tmpDir, "data.csv")
	csvContent := "name\nAlice\nBob\nCharlie\n"
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent), 0o644))

	dbPath := filepath.Join(tmpDir, "test.db")

	// Create table
	setupStep := ir.Step{
		Name: "setup",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "CREATE TABLE users (name TEXT);",
	}

	setupExec, err := newSQLiteExecutor(t, ctx, setupStep)
	require.NoError(t, err)
	require.NoError(t, setupExec.Run(ctx))

	// Import with skip_rows
	importStep := ir.Step{
		Name: "import",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
				"import": map[string]any{
					"input_file": csvPath,
					"table":      "users",
					"has_header": true,
					"skip_rows":  1, // Skip first data row (Alice)
				},
			},
		},
	}

	importExec, err := newSQLiteExecutor(t, ctx, importStep)
	require.NoError(t, err)

	var stderr bytes.Buffer
	importExec.SetStderr(&stderr)
	require.NoError(t, importExec.Run(ctx))

	// Should import 2 rows (skipped 1)
	assert.Contains(t, stderr.String(), `"rows_imported":2`)
	assert.Contains(t, stderr.String(), `"rows_skipped":1`)

	// Verify Alice was skipped
	verifyStep := ir.Step{
		Name: "verify",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: "SELECT * FROM users ORDER BY name;",
	}

	verifyExec, err := newSQLiteExecutor(t, ctx, verifyStep)
	require.NoError(t, err)

	var stdout bytes.Buffer
	verifyExec.SetStdout(&stdout)
	require.NoError(t, verifyExec.Run(ctx))

	output := stdout.String()
	assert.NotContains(t, output, "Alice")
	assert.Contains(t, output, "Bob")
	assert.Contains(t, output, "Charlie")
}

// A full batch of a file with many columns holds more values than SQLite
// accepts in one statement (32766), so it takes several statements.
func TestSQLiteExecutor_ImportManyColumns(t *testing.T) {
	t.Parallel()

	const columnCount, rowCount = 40, 1000

	columns := make([]string, columnCount)
	for i := range columns {
		columns[i] = fmt.Sprintf("c%d", i)
	}
	var csvContent strings.Builder
	csvContent.WriteString(strings.Join(columns, ",") + "\n")
	for row := range rowCount {
		csvContent.WriteString(strconv.Itoa(row) + strings.Repeat(",x", columnCount-1) + "\n")
	}

	tmpDir := t.TempDir()
	csvPath := filepath.Join(tmpDir, "data.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(csvContent.String()), 0o600))
	dbPath := filepath.Join(tmpDir, "test.db")

	run := func(script string, importCfg map[string]any) string {
		config := map[string]any{"dsn": dbPath}
		if importCfg != nil {
			config["import"] = importCfg
		}
		exec, err := newSQLiteExecutor(t, context.Background(), ir.Step{
			Name:           "step",
			ExecutorConfig: ir.ExecutorConfig{Type: "sqlite", Config: config},
			Script:         script,
		})
		require.NoError(t, err)
		var stdout bytes.Buffer
		exec.SetStdout(&stdout)
		exec.SetStderr(&bytes.Buffer{})
		require.NoError(t, exec.Run(context.Background()))
		return stdout.String()
	}

	run("CREATE TABLE wide ("+strings.Join(columns, ", ")+");", nil)
	run("", map[string]any{"input_file": csvPath, "table": "wide"})
	assert.JSONEq(t, `{"n":1000,"last":999}`,
		run("SELECT COUNT(DISTINCT c0) AS n, MAX(CAST(c0 AS INTEGER)) AS last FROM wide WHERE c39 = 'x';", nil))
}

func TestNewResultWriter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		format string
	}{
		{"jsonl format", "jsonl"},
		{"json format", "json"},
		{"csv format", "csv"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			writer := sqlexec.NewResultWriter(&buf, tt.format, "null", true)
			require.NotNil(t, writer)

			err := writer.WriteHeader([]string{"col1", "col2"})
			require.NoError(t, err)

			err = writer.WriteRow([]any{1, "test"})
			require.NoError(t, err)

			err = writer.Close()
			require.NoError(t, err)

			assert.NotEmpty(t, buf.String())
		})
	}
}

func TestCSVWriter_SpecialCharacters(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewCSVWriter(&buf, "NULL", true)

	err := writer.WriteHeader([]string{"id", "description"})
	require.NoError(t, err)

	// Test with comma in value
	err = writer.WriteRow([]any{1, "Hello, World"})
	require.NoError(t, err)

	// Test with newline in value
	err = writer.WriteRow([]any{2, "Line1\nLine2"})
	require.NoError(t, err)

	// Test with quote in value
	err = writer.WriteRow([]any{3, `Say "Hello"`})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	// CSV should properly escape these
	assert.Contains(t, output, "id,description")
}

func TestJSONLWriter_AllTypes(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewJSONLWriter(&buf, "null")

	err := writer.WriteHeader([]string{"int_col", "float_col", "bool_col", "str_col", "nil_col"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{42, 3.14, true, "hello", nil})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, `"int_col":42`)
	assert.Contains(t, output, `"float_col":3.14`)
	assert.Contains(t, output, `"bool_col":true`)
	assert.Contains(t, output, `"str_col":"hello"`)
	assert.Contains(t, output, `"nil_col":null`)
}

func TestSQLiteExecutor_NamedParams(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Named params work with single queries (command), not multi-statement scripts
	step := ir.Step{
		Name: "test-named-params",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": ":memory:",
				"params": map[string]any{
					"value1": 42,
					"value2": 100,
				},
			},
		},
		Commands: []ir.CommandEntry{
			{Command: "SELECT :value1 as v1, :value2 as v2"},
		},
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, `"v1":42`)
	assert.Contains(t, output, `"v2":100`)
}

func TestSQLiteExecutor_Command(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	step := ir.Step{
		Name: "test-command",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": ":memory:",
			},
		},
		Commands: []ir.CommandEntry{
			{Command: "SELECT 1 as result, 'hello' as message"},
		},
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, `"result":1`)
	assert.Contains(t, output, `"message":"hello"`)
}

func TestSQLiteExecutor_NullHandling(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "null_handling.db")

	step := ir.Step{
		Name: "test-null-handling",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":         dbPath,
				"null_string": "NULL",
			},
		},
		Script: `
			CREATE TABLE test (id INTEGER, nullable_int INTEGER, nullable_text TEXT);
			INSERT INTO test VALUES (1, NULL, NULL);
			INSERT INTO test VALUES (2, 42, 'hello');
			SELECT * FROM test ORDER BY id;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, `"nullable_int":null`)
	assert.Contains(t, output, `"nullable_text":null`)
	assert.Contains(t, output, `"nullable_int":42`)
	assert.Contains(t, output, `"nullable_text":"hello"`)
}

func TestSQLiteExecutor_Timeout(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	step := ir.Step{
		Name: "test-timeout",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":     ":memory:",
				"timeout": 30,
			},
		},
		Script: "SELECT 1 as result;",
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, `"result":1`)
}

func TestSQLiteExecutor_Pragma(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	step := ir.Step{
		Name: "test-pragma",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": ":memory:",
			},
		},
		Script: "PRAGMA table_info('sqlite_master');",
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// PRAGMA should return table structure info
	output := stdout.String()
	assert.NotEmpty(t, output)
}

func TestSQLiteExecutor_EmptyResult(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	step := ir.Step{
		Name: "test-empty-result",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": ":memory:",
			},
		},
		Script: `
			CREATE TABLE empty_table (id INTEGER);
			SELECT * FROM empty_table;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// Empty result should not have any rows
	output := stdout.String()
	assert.Empty(t, output)
}

func TestSQLiteExecutor_InsertReturnsAffected(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "insert_affected.db")

	step := ir.Step{
		Name: "test-insert",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": dbPath,
			},
		},
		Script: `
			CREATE TABLE test (id INTEGER PRIMARY KEY);
			INSERT INTO test VALUES (1), (2), (3);
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exec.SetStdout(&stdout)
	exec.SetStderr(&stderr)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// Metrics should show rows_affected
	metrics := stderr.String()
	assert.Contains(t, metrics, `"rows_affected":3`)
}

// --- Connection Manager Tests ---

func closeManager(t *testing.T, cm *sqlexec.ConnectionManager) {
	t.Helper()
	require.NoError(t, cm.Close())
}

func TestConnectionManager_NewAndClose(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn":             ":memory:",
		"maxOpenConns":    5,
		"maxIdleConns":    2,
		"connMaxLifetime": 300,
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	require.NotNil(t, driver)

	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)
	require.NotNil(t, cm)

	// Verify accessors
	assert.NotNil(t, cm.DB())
	assert.NotNil(t, cm.Driver())
	assert.NotNil(t, cm.Config())
	assert.Equal(t, "sqlite", cm.Driver().Name())

	// Close should succeed
	err = cm.Close()
	assert.NoError(t, err)
}

func TestConnectionManager_RefCounting(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": ":memory:",
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	require.NotNil(t, driver)

	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)

	// Initial refCount is 1

	// Acquire twice (refCount = 3)
	cm.Acquire()
	cm.Acquire()

	// First release (refCount = 2)
	err = cm.Release()
	assert.NoError(t, err)

	// Connection should still be usable
	_, err = cm.DB().ExecContext(ctx, "SELECT 1")
	assert.NoError(t, err)

	// Second release (refCount = 1)
	err = cm.Release()
	assert.NoError(t, err)

	// Still usable
	_, err = cm.DB().ExecContext(ctx, "SELECT 1")
	assert.NoError(t, err)

	// Third release (refCount = 0) - connection closed
	err = cm.Release()
	assert.NoError(t, err)

	// Connection should now be closed
	err = cm.DB().PingContext(ctx)
	assert.Error(t, err) // Should fail because connection is closed
}

func TestConnectionManager_AcquireRelease_Concurrent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": ":memory:",
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)

	// Simulate concurrent acquire/release
	var wg sync.WaitGroup
	numGoroutines := 10

	for range numGoroutines {
		wg.Go(func() {
			cm.Acquire()
			// Intentional sleep to simulate concurrent work under contention.
			time.Sleep(10 * time.Millisecond)
			_ = cm.Release()
		})
	}

	wg.Wait()

	// Final release for the initial refCount
	err = cm.Release()
	assert.NoError(t, err)
}

func TestTransaction_BeginCommitRollback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "transaction.db")

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": dbPath,
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)
	defer closeManager(t, cm)

	db := cm.DB()

	// Create a table
	_, err = db.ExecContext(ctx, "CREATE TABLE test (id INTEGER PRIMARY KEY, value INTEGER)")
	require.NoError(t, err)

	// Test commit
	t.Run("commit", func(t *testing.T) {
		tx, err := sqlexec.BeginTransaction(ctx, db, "")
		require.NoError(t, err)
		require.NotNil(t, tx)
		require.NotNil(t, tx.Tx())

		_, err = tx.Tx().ExecContext(ctx, "INSERT INTO test (value) VALUES (100)")
		require.NoError(t, err)

		err = tx.Commit()
		require.NoError(t, err)

		// Verify committed
		var value int
		err = db.QueryRowContext(ctx, "SELECT value FROM test WHERE value = 100").Scan(&value)
		assert.NoError(t, err)
		assert.Equal(t, 100, value)
	})

	// Test rollback
	t.Run("rollback", func(t *testing.T) {
		tx, err := sqlexec.BeginTransaction(ctx, db, "")
		require.NoError(t, err)

		_, err = tx.Tx().ExecContext(ctx, "INSERT INTO test (value) VALUES (999)")
		require.NoError(t, err)

		err = tx.Rollback()
		require.NoError(t, err)

		// Verify rolled back
		var count int
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM test WHERE value = 999").Scan(&count)
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})
}

func TestTransaction_IsolationLevels(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": ":memory:",
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)
	defer closeManager(t, cm)

	db := cm.DB()

	tests := []struct {
		name    string
		level   string
		wantErr bool
	}{
		{"empty", "", false},
		{"default", "default", false},
		{"read_committed", "read_committed", false},
		{"repeatable_read", "repeatable_read", false},
		{"serializable", "serializable", false},
		{"invalid", "invalid_level", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx, err := sqlexec.BeginTransaction(ctx, db, tt.level)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, tx)

			// Clean up
			_ = tx.Rollback()
		})
	}
}

func TestGetQueryExecutor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": ":memory:",
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)
	defer closeManager(t, cm)

	db := cm.DB()

	t.Run("without transaction", func(t *testing.T) {
		qe := sqlexec.GetQueryExecutor(db, nil)
		require.NotNil(t, qe)

		// Should be able to execute queries
		rows, err := qe.QueryContext(ctx, "SELECT 1")
		require.NoError(t, err)
		require.NoError(t, rows.Close())
	})

	t.Run("with transaction", func(t *testing.T) {
		tx, err := sqlexec.BeginTransaction(ctx, db, "")
		require.NoError(t, err)

		qe := sqlexec.GetQueryExecutor(db, tx)
		require.NotNil(t, qe)

		// Should be able to execute queries
		rows, err := qe.QueryContext(ctx, "SELECT 1")
		require.NoError(t, err)
		require.NoError(t, rows.Close())

		_ = tx.Rollback()
	})
}

func TestConnectionManager_FixedConnectionPoolDefaults(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Connection pool settings are now fixed defaults (not configurable per-step)
	// In non-worker mode: 1 connection per step
	// In worker mode: global pool manager handles pooling
	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": ":memory:",
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)
	defer closeManager(t, cm)

	// Verify db stats show fixed defaults are applied
	stats := cm.DB().Stats()
	assert.Equal(t, 1, stats.MaxOpenConnections, "should use fixed default of 1 max open connection")

	// Connection should be usable
	_, err = cm.DB().ExecContext(ctx, "SELECT 1")
	assert.NoError(t, err)
}

func TestConnectionManager_DoubleClose(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn": ":memory:",
	})
	require.NoError(t, err)

	driver, ok := sqlexec.GetDriver("sqlite")
	require.True(t, ok)
	cm, err := sqlexec.NewConnectionManager(ctx, driver, cfg)
	require.NoError(t, err)

	// First close
	err = cm.Close()
	assert.NoError(t, err)

	// Second close - should not panic
	// Note: SQLite in-memory DB may not return error on double close
	// The important thing is that it doesn't panic
	_ = cm.Close()
}

// --- Additional Coverage Tests for Result Writers and Params ---

func TestConvertPositionalParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		query       string
		params      []any
		placeholder string
		wantErr     bool
	}{
		{
			name:        "nil params",
			query:       "SELECT * FROM users",
			params:      nil,
			placeholder: "?",
			wantErr:     false,
		},
		{
			name:        "correct count with ?",
			query:       "SELECT * FROM users WHERE id = ? AND name = ?",
			params:      []any{1, "Alice"},
			placeholder: "?",
			wantErr:     false,
		},
		{
			name:        "correct count with $N",
			query:       "SELECT * FROM users WHERE id = $1 AND name = $2",
			params:      []any{1, "Alice"},
			placeholder: "$",
			wantErr:     false,
		},
		{
			name:        "mismatch count with ?",
			query:       "SELECT * FROM users WHERE id = ?",
			params:      []any{1, 2}, // Too many params
			placeholder: "?",
			wantErr:     true,
		},
		{
			name:        "mismatch count with $N",
			query:       "SELECT * FROM users WHERE id = $1 AND name = $2",
			params:      []any{1}, // Not enough params
			placeholder: "$",
			wantErr:     true,
		},
		{
			name:        "? in literals and comments",
			query:       "SELECT * FROM links WHERE url = 'https://example.com?a=1' /* ? */ -- ?\nAND id = ?",
			params:      []any{42},
			placeholder: "?",
		},
		{
			name:        "$N in literals and comments",
			query:       "SELECT '$100', \"$99\", $$ $3 $$ /* $50 */ -- $20\nFROM items WHERE id = $1",
			params:      []any{42},
			placeholder: "$",
		},
		{
			name:        "postgres escape string",
			query:       `SELECT E'it\'s $2', $1`,
			params:      []any{42},
			placeholder: "$",
		},
		{
			name:        "postgres dollar sign inside identifier",
			query:       "SELECT foo$bar$ FROM t WHERE id = $1",
			params:      []any{42},
			placeholder: "$",
		},
		{
			name:        "postgres nested block comment",
			query:       "SELECT 1 /* outer /* inner */ $2 */, $1",
			params:      []any{42},
			placeholder: "$",
		},
		{
			name:        "sqlite block comments do not nest",
			query:       "SELECT 1 /* outer /* inner */, ?",
			params:      []any{42},
			placeholder: "?",
		},
		{
			name:        "sqlite line comment ends only at newline",
			query:       "SELECT ? -- note\r?\n",
			params:      []any{42},
			placeholder: "?",
		},
		{
			name:        "sqlite bracket and backtick identifiers",
			query:       "SELECT 1 AS [it's], 2 AS `why?`, ?",
			params:      []any{42},
			placeholder: "?",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := sqlexec.ConvertPositionalParams(tt.query, tt.params, tt.placeholder)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tt.params != nil {
				assert.Equal(t, tt.params, result)
			}
		})
	}
}

func TestResultWriter_JSONTypes(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewJSONLWriter(&buf, "null")

	err := writer.WriteHeader([]string{"bytes", "time", "null_str", "null_int", "null_float", "null_bool", "null_time"})
	require.NoError(t, err)

	// Test all type branches in convertValue
	testTime := time.Date(2024, 1, 15, 10, 30, 0, 123456000, time.UTC)
	err = writer.WriteRow([]any{
		[]byte("byte data"),
		testTime,
		sqlNullString("valid string"),
		sqlNullInt64(42),
		sqlNullFloat64(3.14),
		sqlNullBool(true),
		sqlNullTime(testTime),
	})
	require.NoError(t, err)

	// Test invalid (null) values for sql.Null types
	err = writer.WriteRow([]any{
		nil,
		nil,
		sqlNullStringInvalid(),
		sqlNullInt64Invalid(),
		sqlNullFloat64Invalid(),
		sqlNullBoolInvalid(),
		sqlNullTimeInvalid(),
	})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, `"bytes":"byte data"`)
	assert.Contains(t, output, `"time":"2024-01-15T10:30:00.123456Z"`)
	assert.Contains(t, output, `"null_time":"2024-01-15T10:30:00.123456Z"`)
	assert.Contains(t, output, `"null_str":"valid string"`)
	assert.Contains(t, output, `"null_int":42`)
	assert.Contains(t, output, `"null_float":3.14`)
	assert.Contains(t, output, `"null_bool":true`)
	assert.Contains(t, output, `:null`)
}

func TestResultWriter_CSVTypes(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewCSVWriter(&buf, "NULL", true)

	err := writer.WriteHeader([]string{"int", "int64", "float", "bool", "time", "bytes", "str"})
	require.NoError(t, err)

	testTime := time.Date(2024, 1, 15, 10, 30, 0, 123456000, time.UTC)
	err = writer.WriteRow([]any{
		int(42),
		int64(123456),
		float64(3.14159),
		true,
		testTime,
		[]byte("bytes"),
		"string",
	})
	require.NoError(t, err)

	// Test sql.Null* types for CSV
	err = writer.WriteRow([]any{
		sqlNullInt64(99),
		sqlNullInt64Invalid(),
		sqlNullFloat64(2.71),
		sqlNullBool(false),
		sqlNullTime(testTime),
		sqlNullString("null str"),
		sqlNullStringInvalid(),
	})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "42")
	assert.Contains(t, output, "123456")
	assert.Contains(t, output, "3.14159")
	assert.Contains(t, output, "true")
	assert.Contains(t, output, "NULL")
	assert.Contains(t, output, "true,2024-01-15T10:30:00.123456Z,bytes")
	assert.Contains(t, output, "false,2024-01-15T10:30:00.123456Z,null str")
}

func TestResultWriter_JSONWriter(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := sqlexec.NewJSONWriter(&buf, "null")

	err := writer.WriteHeader([]string{"id", "name"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{1, "Alice"})
	require.NoError(t, err)

	err = writer.WriteRow([]any{2, "Bob"})
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	output := buf.String()
	// JSON array format (pretty printed with spaces)
	assert.Contains(t, output, "[")
	assert.Contains(t, output, "]")
	assert.Contains(t, output, `"id": 1`)
	assert.Contains(t, output, `"name": "Alice"`)
}

func TestSanitizeIdentifier_Extended(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		identifier string
		wantErr    bool
	}{
		{"valid simple", "users", false},
		{"valid with underscore", "user_table", false},
		{"valid with dot", "schema.table", false},
		{"valid mixed case", "UserTable", false},
		{"valid alphanumeric", "user123", false},
		{"empty string", "", true},
		{"starts with digit", "123table", true},
		{"contains space", "user table", true},
		{"contains hyphen", "user-table", true},
		{"contains semicolon", "users;", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := sqlexec.SanitizeIdentifier(tt.identifier)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.identifier, result)
		})
	}
}

func TestGetPositionalParams(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Test with positional params
	cfg, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn":    ":memory:",
		"params": []any{1, 2, 3},
	})
	require.NoError(t, err)

	params, ok := cfg.GetPositionalParams()
	assert.True(t, ok)
	assert.Equal(t, []any{1, 2, 3}, params)

	// Test when params is not positional
	cfg2, err := sqlexec.ParseConfig(ctx, map[string]any{
		"dsn":    ":memory:",
		"params": map[string]any{"id": 1},
	})
	require.NoError(t, err)

	_, ok = cfg2.GetPositionalParams()
	assert.False(t, ok)
}

// Helper functions to create sql.Null* types
func sqlNullString(s string) any {
	return sql.NullString{String: s, Valid: true}
}

func sqlNullStringInvalid() any {
	return sql.NullString{Valid: false}
}

func sqlNullInt64(i int64) any {
	return sql.NullInt64{Int64: i, Valid: true}
}

func sqlNullInt64Invalid() any {
	return sql.NullInt64{Valid: false}
}

func sqlNullFloat64(f float64) any {
	return sql.NullFloat64{Float64: f, Valid: true}
}

func sqlNullFloat64Invalid() any {
	return sql.NullFloat64{Valid: false}
}

func sqlNullBool(b bool) any {
	return sql.NullBool{Bool: b, Valid: true}
}

func sqlNullBoolInvalid() any {
	return sql.NullBool{Valid: false}
}

func sqlNullTime(t time.Time) any {
	return sql.NullTime{Time: t, Valid: true}
}

func sqlNullTimeInvalid() any {
	return sql.NullTime{Valid: false}
}

// TestSQLiteExecutor_StreamingOutput tests streaming query results to a file.
func TestSQLiteExecutor_StreamingOutput(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	outputFile := filepath.Join(tmpDir, "output.jsonl")

	step := ir.Step{
		Name: "test-streaming",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":           ":memory:",
				"streaming":     true,
				"output_file":   outputFile,
				"output_format": "jsonl",
			},
		},
		Script: `
			CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);
			INSERT INTO users (name) VALUES ('Alice'), ('Bob'), ('Charlie');
			SELECT * FROM users ORDER BY id;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// Verify output file was created and contains data
	content, err := os.ReadFile(outputFile)
	require.NoError(t, err)

	output := string(content)
	assert.Contains(t, output, `"name":"Alice"`)
	assert.Contains(t, output, `"name":"Bob"`)
	assert.Contains(t, output, `"name":"Charlie"`)
}

// TestSQLiteExecutor_StreamingOutputPreservedOnError verifies that a mid-stream
// query failure cleans up the temp file and does not create or overwrite output_file.
func TestSQLiteExecutor_StreamingOutputPreservedOnError(t *testing.T) {
	t.Parallel()

	// Row 2 fails json() after row 1 has already been written to the temp file.
	runFailingQuery := func(t *testing.T, outputFile string) {
		t.Helper()

		ctx := context.Background()
		step := ir.Step{
			Name: "test-streaming-error",
			ExecutorConfig: ir.ExecutorConfig{
				Type: "sqlite",
				Config: map[string]any{
					"dsn":           ":memory:",
					"streaming":     true,
					"output_file":   outputFile,
					"output_format": "jsonl",
				},
			},
			Script: `
				CREATE TABLE items (id INTEGER PRIMARY KEY, payload TEXT);
				INSERT INTO items (id, payload) VALUES (1, '{"ok":true}'), (2, 'not-json');
				SELECT id, json(payload) FROM items ORDER BY id;
			`,
		}

		exec, err := newSQLiteExecutor(t, ctx, step)
		require.NoError(t, err)

		var stdout bytes.Buffer
		exec.SetStdout(&stdout)

		require.Error(t, exec.Run(ctx))

		_, statErr := os.Stat(outputFile + ".tmp")
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	}

	t.Run("PreservesExistingOutputFile", func(t *testing.T) {
		t.Parallel()

		outputFile := filepath.Join(t.TempDir(), "output.jsonl")
		const previous = "{\"previous\":true}\n"
		require.NoError(t, os.WriteFile(outputFile, []byte(previous), 0o600))

		runFailingQuery(t, outputFile)

		content, err := fileutil.ReadFile(outputFile)
		require.NoError(t, err)
		assert.Equal(t, previous, string(content))
	})

	t.Run("DoesNotCreateMissingOutputFile", func(t *testing.T) {
		t.Parallel()

		outputFile := filepath.Join(t.TempDir(), "missing.jsonl")

		runFailingQuery(t, outputFile)

		_, err := os.Stat(outputFile)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

// TestSQLiteExecutor_StreamingOutputCSV tests streaming CSV output to a file.
func TestSQLiteExecutor_StreamingOutputCSV(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	outputFile := filepath.Join(tmpDir, "output.csv")

	step := ir.Step{
		Name: "test-streaming-csv",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":           ":memory:",
				"streaming":     true,
				"output_file":   outputFile,
				"output_format": "csv",
				"headers":       true,
			},
		},
		Script: `
			CREATE TABLE data (id INTEGER, value TEXT);
			INSERT INTO data VALUES (1, 'one'), (2, 'two');
			SELECT * FROM data ORDER BY id;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	err = exec.Run(ctx)
	require.NoError(t, err)

	content, err := os.ReadFile(outputFile)
	require.NoError(t, err)

	output := string(content)
	assert.Contains(t, output, "id,value")
	assert.Contains(t, output, "1,one")
	assert.Contains(t, output, "2,two")
}

// TestSQLiteExecutor_StreamingOutputSubdir tests streaming to a file in a subdirectory.
func TestSQLiteExecutor_StreamingOutputSubdir(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	// Create path in non-existent subdirectory
	outputFile := filepath.Join(tmpDir, "subdir", "nested", "output.jsonl")

	step := ir.Step{
		Name: "test-streaming-subdir",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":           ":memory:",
				"streaming":     true,
				"output_file":   outputFile,
				"output_format": "jsonl",
			},
		},
		Script: `SELECT 1 as value;`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// Verify subdirectories were created and file exists
	content, err := os.ReadFile(outputFile)
	require.NoError(t, err)
	assert.Contains(t, string(content), `"value":1`)
}

// TestSQLiteExecutor_FileLock tests file locking for exclusive access.
func TestSQLiteExecutor_FileLock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "locked.db")

	step := ir.Step{
		Name: "test-filelock",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":       dbPath,
				"file_lock": true,
			},
		},
		Script: `
			CREATE TABLE test (id INTEGER PRIMARY KEY);
			INSERT INTO test VALUES (1);
			SELECT * FROM test;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	// Verify data was written (lock was acquired and released successfully)
	assert.Contains(t, stdout.String(), `"id":1`)

	// The lock file may or may not exist after release (flock doesn't delete the file,
	// it just releases the lock). What matters is that the execution succeeded.
}

// TestSQLiteExecutor_SharedMemory tests shared memory mode for in-memory databases.
func TestSQLiteExecutor_SharedMemory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tableName := fmt.Sprintf("shared_test_%d", time.Now().UnixNano())

	// First step creates the table with shared memory
	step1 := ir.Step{
		Name: "test-shared-memory-create",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":           ":memory:",
				"shared_memory": true,
			},
		},
		Script: fmt.Sprintf(`
			CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY, value TEXT);
			DELETE FROM %s;
			INSERT INTO %s VALUES (1, 'shared');
		`, tableName, tableName, tableName),
	}

	exec1, err := newSQLiteExecutor(t, ctx, step1)
	require.NoError(t, err)

	err = exec1.Run(ctx)
	require.NoError(t, err)

	// Note: In a real DAG scenario, multiple steps would share the connection.
	// This test verifies the shared_memory config is properly processed.
}

// TestSQLiteExecutor_ScriptFile tests reading SQL from a file using file:// prefix.
func TestSQLiteExecutor_ScriptFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()

	// Create a SQL script file
	scriptFile := filepath.Join(tmpDir, "script.sql")
	scriptContent := `
		CREATE TABLE from_file (id INTEGER, name TEXT);
		INSERT INTO from_file VALUES (1, 'from file');
		SELECT * FROM from_file;
	`
	err := os.WriteFile(scriptFile, []byte(scriptContent), 0644)
	require.NoError(t, err)

	step := ir.Step{
		Name: "test-script-file",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn": ":memory:",
			},
		},
		// Use file:// prefix to load SQL from external file
		Script: "file://" + scriptFile,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)

	err = exec.Run(ctx)
	require.NoError(t, err)

	assert.Contains(t, stdout.String(), `"name":"from file"`)
}

// TestSplitStatements tests the SQL statement splitting function.
func TestSplitStatements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "single statement",
			input:    "SELECT 1",
			expected: []string{"SELECT 1"},
		},
		{
			name:     "multiple statements",
			input:    "SELECT 1; SELECT 2; SELECT 3",
			expected: []string{"SELECT 1", "SELECT 2", "SELECT 3"},
		},
		{
			name:     "statement with string containing semicolon",
			input:    "INSERT INTO t VALUES ('a;b'); SELECT 1",
			expected: []string{"INSERT INTO t VALUES ('a;b')", "SELECT 1"},
		},
		{
			name:     "statement with double-quoted string",
			input:    `INSERT INTO t VALUES ("test;value"); SELECT 2`,
			expected: []string{`INSERT INTO t VALUES ("test;value")`, "SELECT 2"},
		},
		{
			name:     "empty statements filtered",
			input:    "SELECT 1;; ; SELECT 2",
			expected: []string{"SELECT 1", "SELECT 2"},
		},
		{
			name:     "multiline script",
			input:    "CREATE TABLE t (id INT);\nINSERT INTO t VALUES (1);\nSELECT * FROM t;",
			expected: []string{"CREATE TABLE t (id INT)", "INSERT INTO t VALUES (1)", "SELECT * FROM t"},
		},
		{
			name:     "postgres dollar-quoted string",
			input:    "SELECT $tag$hello;world$tag$; SELECT 1",
			expected: []string{"SELECT $tag$hello;world$tag$", "SELECT 1"},
		},
		{
			name:     "escaped single quote",
			input:    "INSERT INTO t VALUES ('it''s a test'); SELECT 1",
			expected: []string{"INSERT INTO t VALUES ('it''s a test')", "SELECT 1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := sqlexec.SplitStatements(tt.input, "$")
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestIsSelectQuery tests the SELECT query detection function.
func TestIsSelectQuery(t *testing.T) {
	t.Parallel()

	const sqlite, postgres = "?", "$"
	tests := []struct {
		query       string
		placeholder string
		expected    bool
	}{
		{"SELECT * FROM users", sqlite, true},
		{"  SELECT id FROM users", sqlite, true},
		{"\n\tSELECT 1", sqlite, true},
		{"select lower", sqlite, true},
		{"INSERT INTO users VALUES (1)", sqlite, false},
		{"UPDATE users SET name = 'test'", sqlite, false},
		{"DELETE FROM users", sqlite, false},
		{"CREATE TABLE users (id INT)", sqlite, false},
		{"INSERT INTO users VALUES (1) RETURNING id", sqlite, true},
		{"INSERT INTO users VALUES (1) RETURNING", sqlite, true},
		{"INSERT INTO users VALUES (1)\nRETURNING id", sqlite, true},
		{"insert into users values (1)\r\n\treturning\n\tid", postgres, true},
		{"DELETE FROM users WHERE (id = 1)RETURNING(id)", postgres, true},
		{"UPDATE users SET note = 'now RETURNING home'", sqlite, false},
		{"DELETE FROM users -- no RETURNING here", postgres, false},
		{"UPDATE users SET returning_at = 1", sqlite, false},
		{"UPDATE users SET returning$flag = 1", sqlite, false},
		{"UPDATE users SET returningé = 1", sqlite, false},
		{"WITH cte AS (SELECT 1) SELECT * FROM cte", sqlite, true},
		{"  WITH RECURSIVE cte AS (SELECT 1) SELECT * FROM cte", sqlite, true},
		{"-- list numbers\nSELECT 1", sqlite, true},
		{"/* header */ SELECT 1", sqlite, true},
		{"-- one\n/* two\nlines */\n  -- three\nselect 1", sqlite, true},
		{"--\r\nSELECT 1", sqlite, true},
		{"-- SELECT 1\nDELETE FROM users", sqlite, false},
		{"/* SELECT 1 */ DELETE FROM users", sqlite, false},
		{"-- only a comment", sqlite, false},
		{"/* unterminated SELECT 1", sqlite, false},
		// SQLite ends a line comment only at a newline; PostgreSQL also at a
		// carriage return.
		{"-- header\rSELECT 1", sqlite, false},
		{"-- header\rSELECT 1", postgres, true},
		// PostgreSQL block comments nest; SQLite's end at the first */.
		{"/* a /* b */ c */ SELECT 1", postgres, true},
		{"/* a /* b */ c */ SELECT 1", sqlite, false},
		{"/* a /* b */ SELECT 1", sqlite, true},
		{"/* a /* b */ SELECT 1", postgres, false},
		// A WITH statement is decided by the statement after its CTE list.
		{"WITH x AS (SELECT 1) DELETE FROM t", sqlite, false},
		{"with x as (select 1) update t set id = 1", sqlite, false},
		{"WITH x AS (SELECT 1) INSERT INTO t SELECT * FROM x", sqlite, false},
		{"WITH x AS (SELECT 1) REPLACE INTO t SELECT * FROM x", sqlite, false},
		{"WITH x AS (SELECT 1) MERGE INTO t USING x ON true WHEN MATCHED THEN DELETE", postgres, false},
		{"WITH x AS (SELECT 1) DELETE FROM t RETURNING id", sqlite, true},
		{"WITH x AS (SELECT 1)\nDELETE FROM t\nRETURNING\nid", postgres, true},
		{"WITH x AS (SELECT 1) VALUES (1)", sqlite, true},
		{"WITH x AS (SELECT 1) TABLE x", postgres, true},
		{"WITH x AS (SELECT 1) (SELECT * FROM x)", postgres, true},
		{"WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c WHERE n < 3) DELETE FROM t", sqlite, false},
		{"WITH a AS (SELECT 1), b(id) AS NOT MATERIALIZED (SELECT (2)) SELECT * FROM b", sqlite, true},
		{"WITH a AS (SELECT 1), b AS (SELECT 2) DELETE FROM t", sqlite, false},
		{"WITH delete AS (SELECT 1), update AS (SELECT 2) SELECT * FROM delete", sqlite, true},
		// returning$col is one identifier, not the RETURNING keyword.
		{"WITH x AS (SELECT 1) UPDATE t SET returning$col = 1", postgres, false},
		{"WITH x AS (SELECT 1) UPDATE t SET returning$col = 1", sqlite, false},
		// The columns SEARCH and CYCLE set are names, not the main statement.
		{"WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM x WHERE n<2) SEARCH DEPTH FIRST BY n SET replace SELECT n FROM x", postgres, true},
		{"WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM x WHERE n<2) CYCLE n SET update USING delete SELECT n FROM x", postgres, true},
		{"WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM x WHERE n<2) SEARCH DEPTH FIRST BY n SET seq DELETE FROM t", postgres, false},
		{"WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM x WHERE n<2) SEARCH DEPTH FIRST BY n SET \"seq\" DELETE FROM t", postgres, false},
		{"WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM x WHERE n<2) CYCLE n SET c USING \"path\" DELETE FROM t", postgres, false},
		{"WITH RECURSIVE x(n) AS (SELECT 1) SEARCH DEPTH FIRST BY n SET \"seq\" (SELECT * FROM x) ORDER BY replace", postgres, true},
		{"WITH \"x\"(n) AS (SELECT 1) DELETE FROM t", postgres, false},
		// A parenthesized main query is a query, whatever follows it.
		{"WITH x AS (SELECT 1 AS replace) (SELECT * FROM x) ORDER BY replace", postgres, true},
		{"WITH RECURSIVE x(n) AS (SELECT 1) SEARCH DEPTH FIRST BY n SET seq (SELECT * FROM x) ORDER BY seq", postgres, true},
		{"WITH x AS (SELECT 'DELETE') SELECT * FROM x", sqlite, true},
		{"WITH x AS (SELECT ')' AS c) DELETE FROM t", sqlite, false},
		{"WITH x AS (SELECT 1 /* ) SELECT */) DELETE FROM t", sqlite, false},
		{"WITH x AS (SELECT 1 -- ) SELECT\n) -- SELECT\nDELETE FROM t", sqlite, false},
		{"WITH x AS (SELECT $$)$$) DELETE FROM t", postgres, false},
		{"WITH x AS (SELECT 1 AS [)]) DELETE FROM t", sqlite, false},
		{"WITH d AS (DELETE FROM t RETURNING *) INSERT INTO a SELECT * FROM d", postgres, false},
		{"WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d", postgres, true},
		{"WITH x AS (SELECT 1) UPDATE t SET note = ' RETURNING '", sqlite, false},
		{"EXPLAIN QUERY PLAN SELECT * FROM users", sqlite, true},
		{"-- plan\nexplain analyze DELETE FROM users", postgres, true},
		{"SHOW server_version", postgres, true},
		{"FETCH ALL FROM c", postgres, true},
		{"(SELECT 1) UNION ALL (SELECT 2)", postgres, true},
		{"/* both */ ((SELECT 1))", postgres, true},
	}

	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			t.Parallel()
			result := sqlexec.IsSelectQuery(tt.query, tt.placeholder)
			assert.Equal(t, tt.expected, result, "query: %s", tt.query)
		})
	}
}

// A WITH ... DELETE reports the rows it removed and leaves the output file of
// an earlier SELECT in place.
func TestSQLiteExecutor_WithDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	outputFile := filepath.Join(t.TempDir(), "rows.jsonl")
	step := ir.Step{
		Name: "with-delete-sqlite",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":         ":memory:",
				"streaming":   true,
				"output_file": outputFile,
			},
		},
		Script: `CREATE TABLE t (id INTEGER);
INSERT INTO t VALUES (1), (2);
SELECT id FROM t ORDER BY id;
WITH x AS (SELECT 1) DELETE FROM t;`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stderr bytes.Buffer
	exec.SetStdout(io.Discard)
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(ctx))

	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	require.Len(t, lines, 4)
	assert.Contains(t, lines[3], `"rows_affected":2`)

	output, err := fileutil.ReadFile(outputFile)
	require.NoError(t, err)
	assert.Equal(t, "{\"id\":1}\n{\"id\":2}\n", string(output))
}

// A query or script statement that holds only comments or empty statements
// runs as a no-op. The SQLite driver returns no result for such input.
func TestSQLiteExecutor_CommentOnlyQuery(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tests := []struct {
		name    string
		command string
		script  string
	}{
		{name: "line comment", command: "-- nothing to run yet"},
		{name: "block comment", command: "  /* comment only */  "},
		{name: "unclosed block comment", command: "/* runs to the end of input"},
		{name: "empty statement", command: "-- nothing\n;"},
		{name: "script trailing comment", script: "CREATE TABLE t (id INTEGER);\n-- done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			step := ir.Step{
				Name: "comment-only-sqlite",
				ExecutorConfig: ir.ExecutorConfig{
					Type: "sqlite",
					Config: map[string]any{
						"dsn": ":memory:",
					},
				},
				Script: tt.script,
			}
			if tt.command != "" {
				step.Commands = []ir.CommandEntry{{CmdWithArgs: tt.command}}
			}

			exec, err := newSQLiteExecutor(t, ctx, step)
			require.NoError(t, err)

			var stdout, stderr bytes.Buffer
			exec.SetStdout(&stdout)
			exec.SetStderr(&stderr)

			require.NoError(t, exec.Run(ctx))
			assert.Empty(t, stdout.String())
		})
	}
}

// PostgreSQL rejects a /* comment without its */, so such a query still
// reaches the server; SQLite reads it as a comment to the end of the input.
func TestHasStatement(t *testing.T) {
	t.Parallel()

	sqlite := sqlexec.CommentSyntax{}
	postgres := sqlexec.PostgresComments
	tests := []struct {
		query    string
		syntax   sqlexec.CommentSyntax
		expected bool
	}{
		{"SELECT 1", sqlite, true},
		{"-- note\nDELETE FROM users", sqlite, true},
		{"; DELETE FROM users", sqlite, true},
		{"  -- note\n; /* note */ ;", sqlite, false},
		{"-- note", postgres, false},
		{"/* unclosed SELECT 1", sqlite, false},
		{"/* unclosed SELECT 1", postgres, true},
		{"/* a /* b */ SELECT 1", postgres, true},
	}

	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, sqlexec.HasStatement(tt.query, tt.syntax))
		})
	}
}

func TestSplitStatements_CommentsAndDialects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		placeholder string
		script      string
		expected    []string
	}{
		{
			name:        "SemicolonInsideLineComment",
			placeholder: "$",
			script:      "-- setup; step 1\nSELECT 1;",
			expected:    []string{"-- setup; step 1\nSELECT 1"},
		},
		{
			name:        "ApostropheInsideLineComment",
			placeholder: "$",
			script:      "-- user's query\nSELECT 1; SELECT 2;",
			expected:    []string{"-- user's query\nSELECT 1", "SELECT 2"},
		},
		{
			name:        "SemicolonInsideBlockComment",
			placeholder: "$",
			script:      "/* a; b */ SELECT 1; SELECT 2;",
			expected:    []string{"/* a; b */ SELECT 1", "SELECT 2"},
		},
		{
			name:        "NestedBlockCommentPostgres",
			placeholder: "$",
			script:      "/* outer /* inner; */ still; outer */ SELECT 1;",
			expected:    []string{"/* outer /* inner; */ still; outer */ SELECT 1"},
		},
		{
			name:        "PostgresEscapeString",
			placeholder: "$",
			script:      "SELECT E'it\\'s; fine'; SELECT 2;",
			expected:    []string{"SELECT E'it\\'s; fine'", "SELECT 2"},
		},
		{
			name:        "SQLiteBracketAndBacktickIdents",
			placeholder: "?",
			script:      "SELECT [a;b], `c;d` FROM t; SELECT 2;",
			expected:    []string{"SELECT [a;b], `c;d` FROM t", "SELECT 2"},
		},
		{
			name:        "TrailingCommentIgnored",
			placeholder: "?",
			script:      "SELECT 1; -- trailing comment\n/* block end */",
			expected:    []string{"SELECT 1"},
		},
		{
			// PostgreSQL rejects an unclosed block comment, so the server reports it.
			name:        "UnclosedBlockCommentKeptForPostgres",
			placeholder: "$",
			script:      "SELECT 1; /* unclosed",
			expected:    []string{"SELECT 1", "/* unclosed"},
		},
		{
			// SQLite reads an unclosed block comment to the end of input.
			name:        "UnclosedBlockCommentDroppedForSQLite",
			placeholder: "?",
			script:      "SELECT 1; /* unclosed",
			expected:    []string{"SELECT 1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := sqlexec.SplitStatements(tt.script, tt.placeholder)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestSQLiteExecutor_MultiStatementWithComments(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	step := ir.Step{
		Name: "sqlite-comments",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "sqlite",
			Config: map[string]any{
				"dsn":           ":memory:",
				"output_format": "json",
			},
		},
		Script: `
			-- user's setup; note semicolon and apostrophe
			CREATE TABLE notes (id INTEGER PRIMARY KEY, [body;text] TEXT);
			/* insert; comment with 'quote' */
			INSERT INTO notes (id, [body;text]) VALUES (1, 'ok;yes');
			SELECT id, [body;text] FROM notes;
			-- trailing comment after final semicolon
			/* unclosed trailing comment
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)
	require.NoError(t, exec.Run(ctx))
	assert.Contains(t, stdout.String(), `"ok;yes"`)
}

func TestSplitStatements_CreateBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		placeholder string
		statements  []string
	}{
		{
			name:        "SQLiteTrigger",
			placeholder: "?",
			statements: []string{
				"CREATE TRIGGER a AFTER INSERT ON t BEGIN INSERT INTO log VALUES (1); DELETE FROM u; END",
				"SELECT 1",
			},
		},
		{
			name:        "SQLiteTempTriggerInLowerCase",
			placeholder: "?",
			statements: []string{
				"create temp trigger if not exists a after insert on t begin select 1; end",
				"SELECT 1",
			},
		},
		{
			// Neither the END of a CASE nor one in a comment ends the body.
			name:        "SQLiteTriggerWithOtherEnds",
			placeholder: "?",
			statements: []string{
				"CREATE TRIGGER a AFTER INSERT ON t BEGIN\n" +
					"UPDATE t SET n = CASE WHEN n > 1 THEN 1 ELSE 0 END; -- END\n" +
					"SELECT 1; /* done */ END",
				"SELECT 1",
			},
		},
		{
			name:        "SQLiteTransactionAndTableNamedTrigger",
			placeholder: "?",
			statements: []string{
				"BEGIN",
				"CREATE TABLE trigger (id INTEGER)",
				"INSERT INTO trigger VALUES (1)",
				"END",
				"SELECT 1",
			},
		},
		{
			name:        "PostgresAtomicFunction",
			placeholder: "$",
			statements: []string{
				"CREATE OR REPLACE FUNCTION f(n int) RETURNS int BEGIN ATOMIC SELECT 1; SELECT CASE WHEN n > 1 THEN 1 END; END",
				"SELECT f(2)",
			},
		},
		{
			name:        "PostgresEmptyAtomicProcedure",
			placeholder: "$",
			statements:  []string{"CREATE PROCEDURE p() BEGIN ATOMIC END", "CALL p()"},
		},
		{
			// The END of a CASE that follows a column named atomic does not
			// end the body.
			name:        "PostgresAtomicFunctionWithColumnNamedAtomic",
			placeholder: "$",
			statements: []string{
				"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN atomic END FROM t; END",
				"SELECT f()",
			},
		},
		{
			// A parameter named begin of the type atomic opens no body.
			name:        "PostgresParameterNamedBegin",
			placeholder: "$",
			statements: []string{
				"CREATE FUNCTION f(begin atomic) RETURNS int LANGUAGE SQL RETURN 1",
				"SELECT f(1)",
			},
		},
		{
			// A PostgreSQL trigger calls a function and has no body.
			name:        "PostgresTrigger",
			placeholder: "$",
			statements: []string{
				"CREATE TRIGGER a AFTER INSERT ON t EXECUTE FUNCTION f()",
				"SELECT 1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			script := strings.Join(tt.statements, ";\n") + ";"
			assert.Equal(t, tt.statements, sqlexec.SplitStatements(script, tt.placeholder))
		})
	}
}

func TestSQLiteExecutor_CreateTrigger(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	step := ir.Step{
		Name: "sqlite-trigger",
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "sqlite",
			Config: map[string]any{"dsn": ":memory:"},
		},
		Script: `
			CREATE TABLE orders (id INTEGER PRIMARY KEY);
			CREATE TABLE audit (order_id INTEGER, note TEXT);
			CREATE TRIGGER orders_audit AFTER INSERT ON orders
			BEGIN
				INSERT INTO audit VALUES (new.id, 'created');
				UPDATE audit SET note = CASE WHEN order_id > 5 THEN 'large' ELSE note END;
			END;
			INSERT INTO orders VALUES (7);
			SELECT order_id, note FROM audit;
		`,
	}

	exec, err := newSQLiteExecutor(t, ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	exec.SetStdout(&stdout)
	require.NoError(t, exec.Run(ctx))
	assert.JSONEq(t, `{"order_id":7,"note":"large"}`, stdout.String())
}
