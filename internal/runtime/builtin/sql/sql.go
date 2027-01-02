// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sql provides SQL executor capabilities for PostgreSQL and SQLite databases.
package sql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/executor/registry"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/workpath"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// File system constants
const defaultDirPermissions = 0o755

var (
	_ executor.Executor = (*sqlExecutor)(nil)
	_ io.Closer         = (*sqlExecutor)(nil)
)

// sqlExecutor implements the Executor interface for SQL operations.
type sqlExecutor struct {
	mu              sync.Mutex
	step            ir.Step
	workDir         string // base for a relative script file
	cfg             *Config
	driver          Driver
	connMgr         *ConnectionManager
	poolManager     *GlobalPoolManager // Reference for cleanup in worker mode
	stdout          io.Writer
	stderr          io.Writer
	cancelFunc      context.CancelFunc
	advisoryRelease func() error
	useGlobalPool   bool // true if using global pool manager
	closed          bool // guard against double-close
}

// ExecutionMetrics holds metrics from SQL execution.
type ExecutionMetrics struct {
	QueryHash    string    `json:"query_hash"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
	DurationMs   int64     `json:"duration_ms"`
	RowsAffected int64     `json:"rows_affected,omitempty"`
	RowsReturned int64     `json:"rows_returned,omitempty"`
	Status       string    `json:"status"`
	Error        string    `json:"error,omitempty"`
}

// newSQLExecutor creates a new SQL executor for the given driver type.
func newSQLExecutor(ctx context.Context, step ir.Step, driverName string) (executor.Executor, error) {
	driver, ok := GetDriver(driverName)
	if !ok {
		return nil, fmt.Errorf("sql driver %q not found", driverName)
	}

	cfg, err := ParseConfig(ctx, step.ExecutorConfig.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to parse sql config: %w", err)
	}
	workDir := runtime.GetEnv(ctx).WorkingDir
	cfg.OutputFile = workpath.Resolve(workDir, cfg.OutputFile)
	if cfg.Import != nil {
		cfg.Import.InputFile = workpath.Resolve(workDir, cfg.Import.InputFile)
	}
	if driverName == "sqlite" {
		if cfg.DSN, err = resolveSQLiteDSN(workDir, cfg.DSN); err != nil {
			return nil, fmt.Errorf("failed to resolve sqlite dsn: %w", err)
		}
	}

	var connMgr *ConnectionManager
	var poolManager *GlobalPoolManager
	var useGlobalPool bool

	if pm := GetPoolManager(ctx); pm != nil && driverName == "postgres" {
		db, err := pm.GetOrCreatePool(ctx, driver, cfg)
		if err != nil {
			return nil, fmt.Errorf("failed to get pool from global manager: %w", err)
		}
		// Create a connection manager that wraps the global pool's db
		// We don't set cleanup since the global pool manages the lifecycle
		connMgr = &ConnectionManager{
			db:       db,
			driver:   driver,
			cfg:      cfg,
			refCount: 1,
		}
		poolManager = pm
		useGlobalPool = true
	} else {
		// Use per-step connection manager (non-distributed mode or SQLite)
		connMgr, err = NewConnectionManager(ctx, driver, cfg)
		if err != nil {
			return nil, fmt.Errorf("failed to create connection manager: %w", err)
		}
	}

	return &sqlExecutor{
		step:          step,
		workDir:       workDir,
		cfg:           cfg,
		driver:        driver,
		connMgr:       connMgr,
		poolManager:   poolManager,
		useGlobalPool: useGlobalPool,
		stdout:        os.Stdout,
		stderr:        os.Stderr,
	}, nil
}

// resolveSQLiteDSN resolves a relative database file in a SQLite DSN, such as
// data.db or file:./data.db?mode=ro, under workDir. In-memory databases,
// absolute paths, and query parameters are kept as written.
func resolveSQLiteDSN(workDir, dsn string) (string, error) {
	isURI, rest := false, dsn
	if after, ok := strings.CutPrefix(dsn, "file:"); ok {
		isURI, rest = true, after
	}
	// The driver, like SQLite, ends the database name at the first '?'.
	name, query, hasQuery := strings.Cut(rest, "?")
	if name == ":memory:" || isSQLiteMemoryMode(query) {
		return dsn, nil
	}
	resolved := workpath.Resolve(workDir, name)
	if resolved == name {
		// Absolute, rooted, or empty names, or no working directory.
		return dsn, nil
	}

	if isURI {
		// SQLite decodes %XX in a file: URI and ends the path at '?' or '#',
		// so the working directory is escaped; the authored name keeps its
		// own escapes.
		// A root directory already ends in a slash; another would read as
		// the start of a URI authority.
		resolved = "file:" + strings.TrimSuffix(sqliteURIPath(filepath.ToSlash(workDir)), "/") + "/" + strings.TrimPrefix(name, "./")
	} else if strings.Contains(workDir, "?") {
		// The driver would end the plain name at this '?'.
		return "", fmt.Errorf("cannot resolve relative dsn %q: working directory %q contains '?'; use an absolute file: URI", dsn, workDir)
	}
	if hasQuery {
		resolved += "?" + query
	}
	return resolved, nil
}

// sqliteURIPathEscaper escapes the characters that change the meaning of a
// path in a SQLite file: URI.
var sqliteURIPathEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

// sqliteURIPath writes an absolute slash-separated directory as the path of
// a SQLite file: URI. A Windows drive path gains a leading slash, as in
// file:/C:/data, and a UNC path an empty authority, as in
// file:////server/share, so SQLite reads either as an absolute path.
func sqliteURIPath(dir string) string {
	switch {
	case strings.HasPrefix(dir, "//"):
		dir = "//" + dir
	case len(dir) >= 2 && dir[1] == ':' && isASCIILetter(dir[0]):
		dir = "/" + dir
	}
	return sqliteURIPathEscaper.Replace(dir)
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isSQLiteMemoryMode reports whether a DSN query selects an in-memory database.
func isSQLiteMemoryMode(query string) bool {
	values, err := url.ParseQuery(query)
	return err == nil && values.Get("mode") == "memory"
}

// newPostgresExecutor creates a new PostgreSQL executor.
func newPostgresExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	return newSQLExecutor(ctx, step, "postgres")
}

// newSQLiteExecutor creates a new SQLite executor.
func newSQLiteExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	return newSQLExecutor(ctx, step, "sqlite")
}

// SetStdout sets the stdout writer.
func (e *sqlExecutor) SetStdout(out io.Writer) {
	e.stdout = out
}

// SetStderr sets the stderr writer.
func (e *sqlExecutor) SetStderr(out io.Writer) {
	e.stderr = out
}

// Kill cancels the execution.
func (e *sqlExecutor) Kill(_ os.Signal) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.cancelFunc != nil {
		e.cancelFunc()
	}
	return nil
}

// Close releases resources held by the SQL executor.
// In worker mode (global pool), releases the connection back to the pool.
// In non-worker mode, closes the connection.
// Implements io.Closer.
func (e *sqlExecutor) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Guard against double-close
	if e.closed {
		return nil
	}
	e.closed = true

	if e.connMgr == nil {
		return nil
	}

	var err error

	if e.useGlobalPool && e.poolManager != nil {
		// Worker mode: release connection back to pool
		// The pool manages the actual connection lifecycle
		e.poolManager.ReleasePool(e.cfg.DSN)
		// Don't close the connection - pool owns it
	} else {
		// Non-worker mode: close the connection
		err = e.connMgr.Close()
	}

	// Clear references to prevent misuse
	e.connMgr = nil
	e.poolManager = nil
	return err
}

// Run executes the SQL query or script.
func (e *sqlExecutor) Run(ctx context.Context) error {
	// Create cancellable context
	ctx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	e.cancelFunc = cancel
	e.mu.Unlock()
	defer cancel()

	// Apply timeout if configured
	if e.cfg.Timeout > 0 {
		var timeoutCancel context.CancelFunc
		ctx, timeoutCancel = context.WithTimeout(ctx, time.Duration(e.cfg.Timeout)*time.Second)
		defer timeoutCancel()
	}

	// Acquire advisory lock if configured
	if e.cfg.AdvisoryLock != "" && e.driver.SupportsAdvisoryLock() {
		release, err := e.driver.AcquireAdvisoryLock(ctx, e.connMgr.DB(), e.cfg.AdvisoryLock)
		if err != nil {
			return err
		}
		e.advisoryRelease = release
		defer func() {
			if e.advisoryRelease != nil {
				if err := e.advisoryRelease(); err != nil {
					logger.Warn(ctx, "failed to release advisory lock", tag.Error(err))
				}
			}
		}()
	}

	// Check if this is an import operation
	if e.cfg.Import != nil {
		return e.executeImport(ctx)
	}

	// Get the query to execute
	query, err := e.getQuery()
	if err != nil {
		return err
	}

	// Execute based on whether it's a script or single query
	if e.step.Script != "" {
		return e.executeScript(ctx, query)
	}
	return e.executeQuery(ctx, query)
}

// executeImport handles data import from CSV/TSV/JSONL files.
func (e *sqlExecutor) executeImport(ctx context.Context) error {
	db := e.connMgr.DB()
	var tx *Transaction
	var err error

	// Begin transaction if configured
	if e.cfg.Transaction {
		tx, err = BeginTransaction(ctx, db, e.cfg.IsolationLevel)
		if err != nil {
			return err
		}
		defer func() {
			if tx != nil {
				_ = tx.Rollback()
			}
		}()
	}

	// Create importer with optional transaction
	var sqlTx *sql.Tx
	if tx != nil {
		sqlTx = tx.Tx()
	}
	importer := NewImporter(db, sqlTx, e.driver, e.cfg.Import)

	// Execute import
	metrics, err := importer.Import(ctx)

	// Write metrics to stderr
	e.writeImportMetrics(metrics)

	if err != nil {
		return err
	}

	// Commit transaction if we started one
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit transaction: %w", err)
		}
		tx = nil
	}

	return nil
}

// writeImportMetrics writes import metrics to stderr.
func (e *sqlExecutor) writeImportMetrics(metrics *ImportMetrics) {
	if metrics == nil {
		return
	}
	data, err := json.Marshal(metrics)
	if err != nil {
		return
	}
	_, _ = e.stderr.Write(append(data, '\n'))
}

// getQuery extracts the SQL query from the step configuration.
func (e *sqlExecutor) getQuery() (string, error) {
	// Check for script content
	if e.step.Script != "" {
		// Handle file:// prefix for external SQL files
		if after, ok := strings.CutPrefix(e.step.Script, "file://"); ok {
			filePath := workpath.Resolve(e.workDir, after)
			content, err := fileutil.ReadFile(filePath)
			if err != nil {
				return "", fmt.Errorf("failed to read sql file %q: %w", filePath, err)
			}
			return string(content), nil
		}
		return e.step.Script, nil
	}

	// Check for command - prefer CmdWithArgs (full command string) over Command
	// (which may be split by cmdutil.SplitCommand for shell commands)
	if len(e.step.Commands) > 0 {
		cmd := e.step.Commands[0]
		if cmd.CmdWithArgs != "" {
			return cmd.CmdWithArgs, nil
		}
		if cmd.Command != "" {
			return cmd.Command, nil
		}
	}

	return "", fmt.Errorf("no sql query provided")
}

// executeQuery executes a single SQL query.
func (e *sqlExecutor) executeQuery(ctx context.Context, query string) error {
	metrics := &ExecutionMetrics{
		QueryHash: hashQuery(query),
		StartedAt: time.Now(),
	}

	defer func() {
		metrics.FinishedAt = time.Now()
		metrics.DurationMs = metrics.FinishedAt.Sub(metrics.StartedAt).Milliseconds()
		e.writeMetrics(metrics)
	}()

	// Prepare parameters
	convertedQuery, params, err := PrepareParams(query, e.cfg, e.driver)
	if err != nil {
		metrics.Status = "error"
		metrics.Error = err.Error()
		return err
	}

	db := e.connMgr.DB()
	var tx *Transaction

	// Begin transaction if configured
	if e.cfg.Transaction {
		tx, err = BeginTransaction(ctx, db, e.cfg.IsolationLevel)
		if err != nil {
			metrics.Status = "error"
			metrics.Error = err.Error()
			return err
		}
		defer func() {
			if tx != nil {
				_ = tx.Rollback()
			}
		}()
	}

	qe := GetQueryExecutor(db, tx)

	// Determine if query returns rows
	if isSelectQuery(convertedQuery, e.syntax()) {
		rowCount, err := e.executeSelectQuery(ctx, qe, convertedQuery, params)
		if err != nil {
			metrics.Status = "error"
			metrics.Error = err.Error()
			return err
		}
		metrics.RowsReturned = rowCount
	} else {
		affected, err := e.executeExecQuery(ctx, qe, convertedQuery, params)
		if err != nil {
			metrics.Status = "error"
			metrics.Error = err.Error()
			return err
		}
		metrics.RowsAffected = affected
	}

	// Commit transaction if we started one
	if tx != nil {
		if err := tx.Commit(); err != nil {
			metrics.Status = "error"
			metrics.Error = err.Error()
			return fmt.Errorf("failed to commit transaction: %w", err)
		}
		tx = nil
	}

	metrics.Status = "success"
	return nil
}

// executeScript executes a SQL script with multiple statements.
func (e *sqlExecutor) executeScript(ctx context.Context, script string) error {
	statements := splitStatements(script, syntaxFor(e.driver.PlaceholderFormat()))
	if len(statements) == 0 {
		return nil
	}

	db := e.connMgr.DB()
	var tx *Transaction
	var err error

	// Begin transaction if configured
	if e.cfg.Transaction {
		tx, err = BeginTransaction(ctx, db, e.cfg.IsolationLevel)
		if err != nil {
			return err
		}
		defer func() {
			if tx != nil {
				_ = tx.Rollback()
			}
		}()
	}

	qe := GetQueryExecutor(db, tx)

	for i, stmt := range statements {
		if err := e.executeStatement(ctx, qe, stmt, i+1); err != nil {
			return err
		}
	}

	// Commit transaction if we started one
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit transaction: %w", err)
		}
		tx = nil
	}

	return nil
}

// executeStatement executes a single statement with metrics tracking.
func (e *sqlExecutor) executeStatement(ctx context.Context, qe QueryExecutor, stmt string, stmtNum int) error {
	metrics := &ExecutionMetrics{
		QueryHash: hashQuery(stmt),
		StartedAt: time.Now(),
	}

	defer func() {
		metrics.FinishedAt = time.Now()
		metrics.DurationMs = metrics.FinishedAt.Sub(metrics.StartedAt).Milliseconds()
		e.writeMetrics(metrics)
	}()

	convertedStmt, params, err := PrepareParams(stmt, e.cfg, e.driver)
	if err != nil {
		metrics.Status = "error"
		metrics.Error = err.Error()
		return err
	}

	if isSelectQuery(convertedStmt, e.syntax()) {
		rowCount, err := e.executeSelectQuery(ctx, qe, convertedStmt, params)
		if err != nil {
			metrics.Status = "error"
			metrics.Error = err.Error()
			return fmt.Errorf("statement %d failed: %w", stmtNum, err)
		}
		metrics.RowsReturned = rowCount
	} else {
		affected, err := e.executeExecQuery(ctx, qe, convertedStmt, params)
		if err != nil {
			metrics.Status = "error"
			metrics.Error = err.Error()
			return fmt.Errorf("statement %d failed: %w", stmtNum, err)
		}
		metrics.RowsAffected = affected
	}

	metrics.Status = "success"
	return nil
}

// executeSelectQuery executes a SELECT query and writes results.
func (e *sqlExecutor) executeSelectQuery(ctx context.Context, qe QueryExecutor, query string, params []any) (rowCount int64, err error) {
	rows, err := qe.QueryContext(ctx, query, params...)
	if err != nil {
		return 0, err
	}
	defer func() {
		// Read failures surface through rows.Err. Close does work only after an
		// early stop, such as max_rows, so its error is logged, not returned.
		if closeErr := rows.Close(); closeErr != nil {
			logger.Warn(ctx, "failed to close query rows", tag.Error(closeErr))
		}
	}()

	columns, err := rows.Columns()
	if err != nil {
		return 0, fmt.Errorf("failed to get columns: %w", err)
	}

	// Determine output destination
	output := e.stdout
	var outputFile *os.File

	if e.cfg.Streaming && e.cfg.OutputFile != "" {
		// Ensure directory exists
		if err := os.MkdirAll(filepath.Dir(e.cfg.OutputFile), defaultDirPermissions); err != nil {
			return 0, fmt.Errorf("failed to create output directory: %w", err)
		}

		// Write to temp file first for atomic operation
		tmpFile := e.cfg.OutputFile + ".tmp"
		outputFile, err = os.Create(tmpFile) //nolint:gosec // tmpFile sits beside the step's configured output_file
		if err != nil {
			return 0, fmt.Errorf("failed to create output file: %w", err)
		}
		defer func() {
			// Close the file first
			closeErr := outputFile.Close()
			if err != nil {
				// Discard partial temp file when the query or write failed
				_ = fileutil.Remove(tmpFile)
				return
			}
			if closeErr != nil {
				err = fmt.Errorf("failed to close output file: %w", closeErr)
				// Try to remove temp file on close failure
				_ = fileutil.Remove(tmpFile)
				return
			}
			// Atomic rename only if query and close succeeded
			if renameErr := fileutil.ReplaceFile(tmpFile, e.cfg.OutputFile); renameErr != nil {
				err = fmt.Errorf("failed to rename output file: %w", renameErr)
				// Try to remove temp file on rename failure
				_ = fileutil.Remove(tmpFile)
			}
		}()
		output = outputFile
	}

	writer := NewResultWriter(output, e.cfg.OutputFormat, e.cfg.NullString, e.cfg.Headers)
	if err := writer.WriteHeader(columns); err != nil {
		return 0, fmt.Errorf("failed to write header: %w", err)
	}

	for rows.Next() {
		if e.cfg.MaxRows > 0 && rowCount >= int64(e.cfg.MaxRows) {
			break
		}

		values, err := ScanRow(rows, columns)
		if err != nil {
			return rowCount, fmt.Errorf("failed to scan row: %w", err)
		}

		if err := writer.WriteRow(values); err != nil {
			return rowCount, fmt.Errorf("failed to write row: %w", err)
		}

		rowCount++
	}

	if err := rows.Err(); err != nil {
		return rowCount, fmt.Errorf("row iteration error: %w", err)
	}

	if err := writer.Flush(); err != nil {
		return rowCount, fmt.Errorf("failed to flush writer: %w", err)
	}

	if err := writer.Close(); err != nil {
		return rowCount, fmt.Errorf("failed to close writer: %w", err)
	}

	return rowCount, nil
}

// executeExecQuery executes a non-SELECT query (INSERT, UPDATE, DELETE, etc.).
func (e *sqlExecutor) executeExecQuery(ctx context.Context, qe QueryExecutor, query string, params []any) (int64, error) {
	// The SQLite driver returns no result for a query without a statement,
	// and RowsAffected on that result panics.
	if !hasStatement(query, e.syntax().commentSyntax) {
		return 0, nil
	}
	result, err := qe.ExecContext(ctx, query, params...)
	if err != nil {
		return 0, err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		// Some drivers don't support RowsAffected, log and continue
		logger.Debug(ctx, "failed to get rows affected (driver may not support it)", tag.Error(err))
		return 0, nil
	}
	return affected, nil
}

// writeMetrics writes execution metrics to stderr.
func (e *sqlExecutor) writeMetrics(metrics *ExecutionMetrics) {
	data, err := json.Marshal(metrics)
	if err != nil {
		return
	}
	_, _ = e.stderr.Write(append(data, '\n'))
}

// isSelectQuery reports whether a statement returns rows, as SELECT does.
func isSelectQuery(query string, syntax sqlSyntax) bool {
	statement := trimLeadingComments(query, syntax.commentSyntax)

	// A WITH statement is decided by what follows its CTE list, so this comes
	// before the RETURNING check, which would also match inside a CTE body.
	if strings.HasPrefix(strings.ToUpper(statement), "WITH") {
		return withReturnsRows(statement, syntax)
	}

	// Check for RETURNING clause (PostgreSQL/SQLite)
	// INSERT/UPDATE/DELETE with RETURNING returns rows like SELECT
	if hasReturning(query, syntax) {
		return true
	}

	trimmed := strings.ToUpper(trimLeadingComments(query, syntax.commentSyntax))

	// Standard select-like statements
	return strings.HasPrefix(trimmed, "SELECT") ||
		strings.HasPrefix(trimmed, "TABLE") ||
		strings.HasPrefix(trimmed, "VALUES") ||
		strings.HasPrefix(trimmed, "PRAGMA") ||
		strings.HasPrefix(trimmed, "EXPLAIN") ||
		strings.HasPrefix(trimmed, "SHOW") ||
		strings.HasPrefix(trimmed, "FETCH") ||
		strings.HasPrefix(trimmed, "(") // only a query can start with one
}

// hasReturning reports whether query has the keyword RETURNING, next to any
// whitespace or punctuation, outside string literals, quoted identifiers, and
// comments.
func hasReturning(query string, syntax sqlSyntax) bool {
	found := false
	scanSQLCode(query, syntax, func(i int) int {
		if !isParamStart(query[i]) {
			return i + 1
		}
		end := i + 1
		for end < len(query) && followsIdentChar(query, end+1) {
			end++
		}
		if !followsIdentChar(query, i) && strings.EqualFold(query[i:end], "RETURNING") {
			found = true
			return len(query)
		}
		return end
	})
	return found
}

// withReturnsRows reports whether a statement that starts with WITH returns
// rows: its main statement is not INSERT, UPDATE, DELETE, REPLACE, or MERGE,
// or has a RETURNING clause. Only code outside parentheses is read, which
// leaves out the CTE bodies.
func withReturnsRows(query string, syntax sqlSyntax) bool {
	var (
		depth           int
		previous        string // last word or symbol outside parentheses
		main            string // keyword that starts the main statement
		returningClause bool
	)
	// readWord takes a word outside parentheses. DELETE and the like are also
	// valid CTE names, and so are the columns that SEARCH ... SET and
	// CYCLE ... SET ... USING name.
	readWord := func(word string) {
		setsColumn := previous == "SET" || previous == "USING"
		isName := previous == "WITH" || previous == "RECURSIVE" || previous == "," || setsColumn
		switch word {
		case "SELECT", "VALUES", "TABLE", "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE":
			if main == "" && !isName {
				main = word
			}
		case "RETURNING":
			if !isName {
				returningClause = true
			}
		}
		previous = word
		if setsColumn {
			previous = "name"
		}
	}
	for i := 0; i < len(query); {
		if end := nonCodeEnd(query, i, syntax); end > i {
			// A quoted identifier is a word that matches no keyword. String
			// literals and comments are skipped.
			if depth == 0 && strings.IndexByte("\"`[", query[i]) >= 0 {
				readWord(query[i:end])
			}
			i = end
			continue
		}
		next := i + 1
		switch c := query[i]; {
		case c == '(':
			// A parenthesized main query: it follows the last CTE, or the
			// column a SEARCH or CYCLE clause sets.
			if depth == 0 && main == "" && (previous == ")" || previous == "name") {
				main = "("
			}
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				previous = ")"
			}
		case depth != 0 || strings.IndexByte(" \t\r\n\f", c) >= 0:
		case isParamStart(c) && !followsIdentChar(query, i):
			// A word ends where hasReturning's does, so returning$col is one word.
			for next < len(query) && followsIdentChar(query, next+1) {
				next++
			}
			readWord(strings.ToUpper(query[i:next]))
		default:
			previous = string(c)
		}
		i = next
	}
	switch main {
	case "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE":
		return returningClause
	default:
		// Includes a main statement in parentheses, which is a query.
		return true
	}
}

// commentSyntax is how a SQL dialect ends its comments.
type commentSyntax struct {
	// lineEndsAtCR ends a -- comment at a carriage return as well as a newline.
	lineEndsAtCR bool
	// nestedBlocks lets /* */ comments nest.
	nestedBlocks bool
	// blockNeedsClose makes a /* comment without its */ a syntax error
	// instead of a comment to the end of the input.
	blockNeedsClose bool
}

// postgresComments follows the PostgreSQL lexer. The zero commentSyntax
// follows SQLite, which ends a line comment only at a newline, does not nest
// block comments, and ends an unclosed block comment at the end of the input.
var postgresComments = commentSyntax{lineEndsAtCR: true, nestedBlocks: true, blockNeedsClose: true}

// syntax returns the lexical rules of the executor's dialect.
func (e *sqlExecutor) syntax() sqlSyntax {
	return syntaxFor(e.driver.PlaceholderFormat())
}

// hasStatement reports whether query holds a statement, not only whitespace,
// comments, and empty statements.
func hasStatement(query string, syntax commentSyntax) bool {
	for {
		query = trimLeadingComments(query, syntax)
		rest, empty := strings.CutPrefix(query, ";")
		if !empty {
			return query != ""
		}
		query = rest
	}
}

// trimLeadingComments returns query without the whitespace, line comments,
// and block comments before its first keyword. A block comment that the
// dialect requires to be closed stays when it is not.
func trimLeadingComments(query string, syntax commentSyntax) string {
	for {
		query = strings.TrimSpace(query)
		switch {
		case strings.HasPrefix(query, "--"):
			end := strings.IndexByte(query, '\n')
			if syntax.lineEndsAtCR {
				end = strings.IndexAny(query, "\r\n")
			}
			if end < 0 {
				return ""
			}
			query = query[end+1:]
		case strings.HasPrefix(query, "/*"):
			end := blockCommentEnd(query, syntax.nestedBlocks)
			if end < 0 {
				if syntax.blockNeedsClose {
					return query
				}
				return ""
			}
			query = query[end:]
		default:
			return query
		}
	}
}

// blockCommentEnd returns the index just past the block comment query starts
// with, or -1 when the comment is not closed.
func blockCommentEnd(query string, nested bool) int {
	if !nested {
		end := strings.Index(query[2:], "*/")
		if end < 0 {
			return -1
		}
		return 2 + end + 2
	}
	depth := 0
	for i := 0; i+1 < len(query); i++ {
		switch query[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// splitStatements splits a SQL script at the semicolons that syntax reads
// as code, except those in the body of a CREATE statement. Segments that hold
// only whitespace and comments are dropped.
func splitStatements(script string, syntax sqlSyntax) []string {
	var statements []string
	start := 0
	add := func(seg string) {
		if hasStatement(seg, syntax.commentSyntax) {
			statements = append(statements, strings.TrimSpace(seg))
		}
	}
	var body createBody
	scanSQLCode(script, syntax, func(i int) int {
		c := script[i]
		if c == ';' && !body.open {
			add(script[start:i])
			start = i + 1
			body = createBody{}
			return i + 1
		}
		if strings.IndexByte(" \t\r\n\f", c) >= 0 {
			return i + 1
		}
		end := i + 1
		if isParamStart(c) {
			for end < len(script) && followsIdentChar(script, end+1) {
				end++
			}
		}
		body.read(strings.ToUpper(script[i:end]), syntax)
		return end
	})
	add(script[start:])
	return statements
}

// createBody follows the words and symbols of one statement to tell whether
// the scan is inside a list of statements that a CREATE statement holds: the
// body of a SQLite trigger, or the BEGIN ATOMIC body of a PostgreSQL function
// or procedure. PostgreSQL writes every other body as a string.
type createBody struct {
	open     bool
	first    string // first word of the statement
	kind     string // kind of object, such as TRIGGER
	previous string // last word or symbol, or ";" where a body opens empty
	depth    int    // parentheses open before the body
}

// read takes the next word, in upper case, or symbol of the statement.
func (b *createBody) read(token string, syntax sqlSyntax) {
	previous := b.previous
	b.previous = token
	switch {
	case b.open:
		// Each statement of a body ends in a semicolon, so the END of a CASE
		// expression never follows one.
		b.open = token != "END" || previous != ";"
	case previous == "":
		b.first = token
	case b.first == "CREATE" && b.kind == "":
		switch token {
		case "OR", "REPLACE", "TEMP", "TEMPORARY":
		default:
			b.kind = token
			// SQLite has no trigger without a body.
			b.open = token == "TRIGGER" && !syntax.dollarQuotes
		}
	case token == "(":
		b.depth++
	case token == ")":
		b.depth--
	case previous == "BEGIN" && token == "ATOMIC" && b.depth == 0:
		// In parentheses, BEGIN ATOMIC names a parameter and its type.
		b.open = syntax.dollarQuotes && (b.kind == "FUNCTION" || b.kind == "PROCEDURE")
		if b.open {
			// A PostgreSQL body can be empty.
			b.previous = ";"
		}
	}
}

// hashQuery creates a hash of the query for metrics.
func hashQuery(query string) string {
	// Simple hash for identification, not security
	var h uint64
	for _, c := range query {
		h = h*31 + uint64(c) //nolint:gosec // ranging over a string yields non-negative runes
	}
	return fmt.Sprintf("%016x", h)
}

func init() {
	// Register PostgreSQL executor
	executor.RegisterExecutor(
		"postgres",
		newPostgresExecutor,
		nil,
		registry.ExecutorCapabilities{
			Command:    true,
			Script:     true,
			PathInputs: []string{"output_file", "import.input_file"},
		},
	)

	// Register SQLite executor
	executor.RegisterExecutor(
		"sqlite",
		newSQLiteExecutor,
		nil,
		registry.ExecutorCapabilities{
			Command:    true,
			Script:     true,
			PathInputs: []string{"dsn", "output_file", "import.input_file"},
		},
	)
}
