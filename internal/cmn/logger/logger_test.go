// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package logger

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestLogger_SourceLocation(t *testing.T) {
	tests := []struct {
		name          string
		logFunc       func(Logger)
		expectedInLog string
		shouldNotHave []string
	}{
		{
			name: "InfoMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Info("test message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "DebugMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Debug("debug message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "ErrorMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Error("error message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "WarnMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Warn("warn message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "InfofMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Infof("formatted %s", "message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "DebugfMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Debugf("debug %d", 42)
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "ErrorfMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Errorf("error %v", "test")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
		{
			name: "WarnfMethodShowsCorrectSource",
			logFunc: func(l Logger) {
				l.Warnf("warning %s", "test")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "slog-multi"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := NewLogger(
				WithDebug(),
				WithFormat("text"),
				WithWriter(&buf),
				WithQuiet(),
			)

			tt.logFunc(logger)

			output := buf.String()

			// Check that the expected source location is present
			if !strings.Contains(output, tt.expectedInLog) {
				t.Errorf("Expected log to contain %q, but got: %s", tt.expectedInLog, output)
			}

			// Check that unwanted locations are not present
			for _, shouldNotHave := range tt.shouldNotHave {
				if strings.Contains(output, shouldNotHave) {
					t.Errorf("Log should not contain %q, but got: %s", shouldNotHave, output)
				}
			}
		})
	}
}

func TestLogger_SourceLocationWithContext(t *testing.T) {
	tests := []struct {
		name          string
		logFunc       func(context.Context)
		expectedInLog string
		shouldNotHave []string
	}{
		{
			name: "ContextInfoShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Info(ctx, "context info message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextDebugShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Debug(ctx, "context debug message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextErrorShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Error(ctx, "context error message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextWarnShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Warn(ctx, "context warn message")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextInfofShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Infof(ctx, "formatted %s", "context")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextDebugfShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Debugf(ctx, "debug %d", 123)
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextErrorfShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Errorf(ctx, "error %v", "context")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
		{
			name: "ContextWarnfShowsCorrectSource",
			logFunc: func(ctx context.Context) {
				Warnf(ctx, "warning %s", "context")
			},
			expectedInLog: "logger_test.go:",
			shouldNotHave: []string{"internal/logger/logger.go", "internal/logger/context.go", "slog-multi"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := NewLogger(
				WithDebug(),
				WithFormat("text"),
				WithWriter(&buf),
				WithQuiet(),
			)

			ctx := WithLogger(context.Background(), logger)
			tt.logFunc(ctx)

			output := buf.String()

			// Check that the expected source location is present
			if !strings.Contains(output, tt.expectedInLog) {
				t.Errorf("Expected log to contain %q, but got: %s", tt.expectedInLog, output)
			}

			// Check that unwanted locations are not present
			for _, shouldNotHave := range tt.shouldNotHave {
				if strings.Contains(output, shouldNotHave) {
					t.Errorf("Log should not contain %q, but got: %s", shouldNotHave, output)
				}
			}
		})
	}
}

func TestLogger_SourceLocationWithNestedCalls(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(
		WithDebug(),
		WithFormat("text"),
		WithWriter(&buf),
		WithQuiet(),
	)

	// Helper function that logs
	logHelper := func(l Logger) {
		l.Info("from helper")
	}

	// Another level of nesting
	outerHelper := func(l Logger) {
		logHelper(l) // This calls the helper
	}

	// Call through nested functions
	outerHelper(logger)
	output := buf.String()

	// Should show the actual logging location in logHelper, not internal/logger/logger.go
	if strings.Contains(output, "internal/logger/logger.go") {
		t.Errorf("Log should not contain internal/logger/logger.go, but got: %s", output)
	}

	// Should contain logger_test.go (from the helper function)
	if !strings.Contains(output, "logger_test.go") {
		t.Errorf("Expected log to contain logger_test.go, but got: %s", output)
	}
}

func TestLogger_SourceLocationWithAttributes(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(
		WithDebug(),
		WithFormat("text"),
		WithWriter(&buf),
		WithQuiet(),
	)

	// Test with attributes
	logger.With(slog.String("key", "value")).Info("with attributes")

	output := buf.String()

	// Should not show internal logger location even with attributes
	if strings.Contains(output, "internal/logger/logger.go") {
		t.Errorf("Log should not contain internal/logger/logger.go, but got: %s", output)
	}

	// Should show this test file
	if !strings.Contains(output, "logger_test.go") {
		t.Errorf("Expected log to contain logger_test.go, but got: %s", output)
	}
}

func TestLogger_SourceLocationWithGroup(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(
		WithDebug(),
		WithFormat("text"),
		WithWriter(&buf),
		WithQuiet(),
	)

	// Test with group
	logger.WithGroup("test-group").Info("with group")

	output := buf.String()

	// Should not show internal logger location even with groups
	if strings.Contains(output, "internal/logger/logger.go") {
		t.Errorf("Log should not contain internal/logger/logger.go, but got: %s", output)
	}

	// Should show this test file
	if !strings.Contains(output, "logger_test.go") {
		t.Errorf("Expected log to contain logger_test.go, but got: %s", output)
	}
}

func TestLogger_RunWriterOmitsAmbientRunContext(t *testing.T) {
	baseContext := []slog.Attr{
		slog.String("dag", "daily-report"),
		slog.String("run-id", "run-1"),
		slog.String("worker-id", "worker-1"),
		slog.String("trace-id", "trace-1"),
		slog.String("span-id", "span-1"),
		slog.String("trace-flags", "01"),
		slog.String("root", "root-run"),
		slog.String("parent", "parent-run"),
	}
	runContext := append([]slog.Attr{}, baseContext...)
	runContext = append(runContext, slog.String("attempt-id", "attempt-1"))

	var runOutput bytes.Buffer
	runLogger := NewLogger(
		WithFormat("text"),
		WithRunWriter(&runOutput),
		WithQuiet(),
	)
	runLogger.With(runContext...).Info("Step started", slog.String("step", "collect_metrics"))
	runLogger.With(baseContext...).Info("DAG run started", slog.String("attempt-id", "attempt-1"))

	runLines := strings.Split(strings.TrimSpace(runOutput.String()), "\n")
	if len(runLines) != 2 {
		t.Fatalf("expected 2 run log lines, got %d: %s", len(runLines), runOutput.String())
	}
	for _, key := range []string{"dag=", "run-id=", "attempt-id=", "worker-id=", "trace-id=", "span-id=", "trace-flags=", "root=", "parent="} {
		if strings.Contains(runLines[0], key) {
			t.Errorf("step log contains ambient %s: %s", key, runLines[0])
		}
	}
	if !strings.Contains(runLines[0], "step=collect_metrics") {
		t.Errorf("step log is missing event context: %s", runLines[0])
	}
	if !strings.Contains(runLines[1], "attempt-id=attempt-1") {
		t.Errorf("attempt boundary is missing its attempt ID: %s", runLines[1])
	}

	var centralOutput bytes.Buffer
	centralLogger := NewLogger(
		WithFormat("text"),
		WithWriter(&centralOutput),
		WithQuiet(),
	)
	centralLogger.With(runContext...).Info("Step started", slog.String("step", "collect_metrics"))
	for _, key := range []string{"dag=daily-report", "run-id=run-1", "attempt-id=attempt-1", "worker-id=worker-1", "trace-id=trace-1", "span-id=span-1", "trace-flags=01", "root=root-run", "parent=parent-run"} {
		if !strings.Contains(centralOutput.String(), key) {
			t.Errorf("central log is missing %s: %s", key, centralOutput.String())
		}
	}
}

func TestLogger_SourceLocationDisabledInProduction(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(
		// No WithDebug() - production mode
		WithFormat("text"),
		WithWriter(&buf),
		WithQuiet(),
	)

	logger.Info("production mode")

	output := buf.String()

	// Should not contain source information in production mode
	if strings.Contains(output, "source=") {
		t.Errorf("Log should not contain source information in production mode, but got: %s", output)
	}
}

func TestLogger_JSONFormatSourceLocation(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(
		WithDebug(),
		WithFormat("json"),
		WithWriter(&buf),
		WithQuiet(),
	)

	logger.Info("json format test")

	output := buf.String()

	// JSON format should also not show internal logger location
	if strings.Contains(output, "internal/logger/logger.go") ||
		strings.Contains(output, "internal\\/logger\\/logger.go") {
		t.Errorf("JSON log should not contain internal/logger/logger.go, but got: %s", output)
	}

	// Should contain this test file
	if !strings.Contains(output, "logger_test.go") {
		t.Errorf("Expected JSON log to contain logger_test.go, but got: %s", output)
	}
}

// A logger built with WithConsoleFrom writes its console output to the
// console a test set in the context, beside its run writer, and not to
// stderr; without a test console it writes to stderr.
// It replaces os.Stderr, so it does not run in parallel.
func TestLogger_ConsoleFrom(t *testing.T) {
	var console, run bytes.Buffer
	ctx := WithTestConsole(context.Background(), &console)
	stderr := captureStderr(t, func() {
		NewLogger(WithRunWriter(&run), WithConsoleFrom(ctx)).Info("run started")
	})
	if !strings.Contains(console.String(), "run started") {
		t.Fatalf("console = %q, want the record", console.String())
	}
	if !strings.Contains(run.String(), "run started") {
		t.Fatalf("run writer = %q, want the record", run.String())
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want nothing", stderr)
	}

	stderr = captureStderr(t, func() {
		NewLogger(WithConsoleFrom(context.Background())).Info("run started")
	})
	if !strings.Contains(stderr, "run started") {
		t.Fatalf("stderr = %q, want the record", stderr)
	}
}

// captureStderr returns what fn writes to os.Stderr, which it points at a
// temporary file while fn runs.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = original }()
	fn()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A masked logger masks the message, attributes of every kind, attributes
// added with With, and free-form writes, in debug mode too.
func TestLogger_WithMasking(t *testing.T) {
	for _, debug := range []bool{false, true} {
		var output bytes.Buffer
		opts := []Option{WithFormat("text"), WithRunWriter(&output), WithQuiet()}
		if debug {
			opts = append(opts, WithDebug())
		}
		hide := func(secret string) func(string) string {
			return func(s string) string { return strings.ReplaceAll(s, secret, "*******") }
		}
		ctx := WithLogger(context.Background(), NewLogger(opts...))
		ctx = WithMasking(ctx, hide("s3cret"))
		ctx = WithValues(ctx, slog.String("step", "use s3cret"))
		// A run nested in another masks the secrets of both.
		ctx = WithMasking(ctx, hide("t0ken"))

		Info(ctx, "connect with s3cret",
			slog.Any("err", errors.New("dial s3cret")),
			slog.Group("conn", slog.String("dsn", "postgres://s3cret@db")),
			slog.Any("payload", []byte("body s3cret")),
			slog.Int("retry", 1),
		)
		FromContext(ctx).Write("raw s3cret t0ken")

		if strings.Contains(output.String(), "s3cret") || strings.Contains(output.String(), "t0ken") {
			t.Errorf("debug=%v: log holds a secret: %s", debug, output.String())
		}
		for _, want := range []string{"connect with *******", "dial *******", "postgres://*******@db", "use *******", "body *******", "retry=1", "raw ******* *******"} {
			if !strings.Contains(output.String(), want) {
				t.Errorf("debug=%v: log is missing %q: %s", debug, want, output.String())
			}
		}
	}
}
