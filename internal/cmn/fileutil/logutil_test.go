// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

func TestReadLogLines(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Create a test log file with known content
	testLogPath := filepath.Join(tempDir, "test.log")
	testContent := []string{
		"Line 1",
		"Line 2",
		"Line 3",
		"Line 4",
		"Line 5",
		"Line 6",
		"Line 7",
		"Line 8",
		"Line 9",
		"Line 10",
	}
	err := os.WriteFile(testLogPath, []byte(strings.Join(testContent, "\n")), 0600)
	if err != nil {
		t.Fatalf("Failed to create test log file: %v", err)
	}

	// Create an empty log file for testing
	emptyLogPath := filepath.Join(tempDir, "empty.log")
	err = os.WriteFile(emptyLogPath, []byte(""), 0600)
	if err != nil {
		t.Fatalf("Failed to create empty log file: %v", err)
	}

	tests := []struct {
		name          string
		filePath      string
		options       LogReadOptions
		expectedLines []string
		expectedCount int
		expectedTotal int
		expectedMore  bool
		expectError   bool
	}{
		{
			name:          "ReadEntireFile",
			filePath:      testLogPath,
			options:       LogReadOptions{},
			expectedLines: testContent,
			expectedCount: 10,
			expectedTotal: 10,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "ReadWithHeadOption",
			filePath:      testLogPath,
			options:       LogReadOptions{Head: 3},
			expectedLines: testContent[:3],
			expectedCount: 3,
			expectedTotal: 10,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ReadWithTailOption",
			filePath:      testLogPath,
			options:       LogReadOptions{Tail: 3},
			expectedLines: testContent[7:],
			expectedCount: 3,
			expectedTotal: 10,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ReadWithOffsetAndLimit",
			filePath:      testLogPath,
			options:       LogReadOptions{Offset: 4, Limit: 3},
			expectedLines: testContent[3:6],
			expectedCount: 3,
			expectedTotal: 10,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ReadWithOffsetBeyondFileSize",
			filePath:      testLogPath,
			options:       LogReadOptions{Offset: 20},
			expectedLines: []string{},
			expectedCount: 0,
			expectedTotal: 10,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "ReadWithHeadLargerThanFile",
			filePath:      testLogPath,
			options:       LogReadOptions{Head: 20},
			expectedLines: testContent,
			expectedCount: 10,
			expectedTotal: 10,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "ReadWithTailLargerThanFile",
			filePath:      testLogPath,
			options:       LogReadOptions{Tail: 20},
			expectedLines: testContent,
			expectedCount: 10,
			expectedTotal: 10,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "ReadEmptyFile",
			filePath:      emptyLogPath,
			options:       LogReadOptions{},
			expectedLines: []string{},
			expectedCount: 0,
			expectedTotal: 0,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "ReadNonExistentFile",
			filePath:      filepath.Join(tempDir, "nonexistent.log"),
			options:       LogReadOptions{},
			expectedLines: nil,
			expectedCount: 0,
			expectedTotal: 0,
			expectedMore:  false,
			expectError:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ReadLogLines(tt.filePath, tt.options)

			// Check error expectation
			if (err != nil) != tt.expectError {
				t.Errorf("ReadLogLines() error = %v, expectError %v", err, tt.expectError)
				return
			}

			if tt.expectError {
				return // No need to check the result if we expected an error
			}

			// Check result
			if result.LineCount != tt.expectedCount {
				t.Errorf("ReadLogLines() LineCount = %v, want %v", result.LineCount, tt.expectedCount)
			}

			if result.TotalLines != tt.expectedTotal {
				t.Errorf("ReadLogLines() TotalLines = %v, want %v", result.TotalLines, tt.expectedTotal)
			}

			if result.HasMore != tt.expectedMore {
				t.Errorf("ReadLogLines() HasMore = %v, want %v", result.HasMore, tt.expectedMore)
			}

			if len(result.Lines) != len(tt.expectedLines) {
				t.Errorf("ReadLogLines() returned %v lines, want %v", len(result.Lines), len(tt.expectedLines))
				return
			}

			for i, line := range result.Lines {
				if line != tt.expectedLines[i] {
					t.Errorf("ReadLogLines() line %d = %q, want %q", i, line, tt.expectedLines[i])
				}
			}
		})
	}
}

func TestReadLogContent(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Create a test log file with known content
	testLogPath := filepath.Join(tempDir, "test.log")
	testContent := []string{
		"Line 1",
		"Line 2",
		"Line 3",
		"Line 4",
		"Line 5",
	}
	err := os.WriteFile(testLogPath, []byte(strings.Join(testContent, "\n")), 0600)
	if err != nil {
		t.Fatalf("Failed to create test log file: %v", err)
	}

	tests := []struct {
		name             string
		filePath         string
		options          LogReadOptions
		expectedString   string
		expectedCount    int
		expectedTotal    int
		expectedMore     bool
		expectedEstimate bool
		expectError      bool
	}{
		{
			name:             "ReadEntireFile",
			filePath:         testLogPath,
			options:          LogReadOptions{},
			expectedString:   strings.Join(testContent, "\n"),
			expectedCount:    5,
			expectedTotal:    5,
			expectedMore:     false,
			expectedEstimate: false,
			expectError:      false,
		},
		{
			name:             "ReadWithHeadOption",
			filePath:         testLogPath,
			options:          LogReadOptions{Head: 2},
			expectedString:   strings.Join(testContent[:2], "\n"),
			expectedCount:    2,
			expectedTotal:    5,
			expectedMore:     true,
			expectedEstimate: false,
			expectError:      false,
		},
		{
			name:             "ReadWithTailOption",
			filePath:         testLogPath,
			options:          LogReadOptions{Tail: 2},
			expectedString:   strings.Join(testContent[3:], "\n"),
			expectedCount:    2,
			expectedTotal:    5,
			expectedMore:     true,
			expectedEstimate: false,
			expectError:      false,
		},
		{
			name:             "ReadNonExistentFile",
			filePath:         filepath.Join(tempDir, "nonexistent.log"),
			options:          LogReadOptions{},
			expectedString:   "",
			expectedCount:    0,
			expectedTotal:    0,
			expectedMore:     false,
			expectedEstimate: false,
			expectError:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content, lineCount, totalLines, hasMore, isEstimate, err := ReadLogContent(tt.filePath, tt.options)

			// Check error expectation
			if (err != nil) != tt.expectError {
				t.Errorf("ReadLogContent() error = %v, expectError %v", err, tt.expectError)
				return
			}

			if tt.expectError {
				return // No need to check the result if we expected an error
			}

			// Check result
			if content != tt.expectedString {
				t.Errorf("ReadLogContent() content = %q, want %q", content, tt.expectedString)
			}

			if lineCount != tt.expectedCount {
				t.Errorf("ReadLogContent() lineCount = %v, want %v", lineCount, tt.expectedCount)
			}

			if totalLines != tt.expectedTotal {
				t.Errorf("ReadLogContent() totalLines = %v, want %v", totalLines, tt.expectedTotal)
			}

			if hasMore != tt.expectedMore {
				t.Errorf("ReadLogContent() hasMore = %v, want %v", hasMore, tt.expectedMore)
			}

			if isEstimate != tt.expectedEstimate {
				t.Errorf("ReadLogContent() isEstimate = %v, want %v", isEstimate, tt.expectedEstimate)
			}
		})
	}
}

func TestCountLinesExact(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Create test files with different line counts
	testCases := []struct {
		name      string
		content   string
		lineCount int
	}{
		{
			name:      "EmptyFile",
			content:   "",
			lineCount: 0,
		},
		{
			name:      "SingleLine",
			content:   "Line 1",
			lineCount: 1,
		},
		{
			name:      "MultipleLines",
			content:   "Line 1\nLine 2\nLine 3",
			lineCount: 3,
		},
		{
			name:      "LinesWithEmptyLines",
			content:   "Line 1\n\nLine 3",
			lineCount: 3,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create test file
			testFilePath := filepath.Join(tempDir, tc.name+".log")
			err := os.WriteFile(testFilePath, []byte(tc.content), 0600)
			if err != nil {
				t.Fatalf("Failed to create test file: %v", err)
			}

			// Count lines
			count, err := countLinesExact(testFilePath)
			if err != nil {
				t.Fatalf("countLines() error = %v", err)
			}

			// Check result
			if count != tc.lineCount {
				t.Errorf("countLines() = %v, want %v", count, tc.lineCount)
			}
		})
	}

	// Test non-existent file
	t.Run("NonExistentFile", func(t *testing.T) {
		_, err := countLinesExact(filepath.Join(tempDir, "nonexistent.log"))
		if err == nil {
			t.Errorf("countLines() expected error for non-existent file, got nil")
		}
	})
}

func TestReadFirstLines(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Create a test log file with known content
	testLogPath := filepath.Join(tempDir, "test.log")
	testContent := []string{
		"Line 1",
		"Line 2",
		"Line 3",
		"Line 4",
		"Line 5",
	}
	err := os.WriteFile(testLogPath, []byte(strings.Join(testContent, "\n")), 0600)
	if err != nil {
		t.Fatalf("Failed to create test log file: %v", err)
	}

	tests := []struct {
		name          string
		filePath      string
		n             int
		totalLines    int
		expectedLines []string
		expectedCount int
		expectedMore  bool
		expectError   bool
	}{
		{
			name:          "ReadFirst3Lines",
			filePath:      testLogPath,
			n:             3,
			totalLines:    5,
			expectedLines: testContent[:3],
			expectedCount: 3,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ReadMoreLinesThanFileHas",
			filePath:      testLogPath,
			n:             10,
			totalLines:    5,
			expectedLines: testContent,
			expectedCount: 5,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "Read0Lines",
			filePath:      testLogPath,
			n:             0,
			totalLines:    5,
			expectedLines: []string{},
			expectedCount: 0,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "NonExistentFile",
			filePath:      filepath.Join(tempDir, "nonexistent.log"),
			n:             3,
			totalLines:    0,
			expectedLines: nil,
			expectedCount: 0,
			expectedMore:  false,
			expectError:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := readFirstLines(tt.filePath, tt.n, tt.totalLines, lineDecoder{})

			// Check error expectation
			if (err != nil) != tt.expectError {
				t.Errorf("readFirstLines() error = %v, expectError %v", err, tt.expectError)
				return
			}

			if tt.expectError {
				return // No need to check the result if we expected an error
			}

			// Check result
			if result.LineCount != tt.expectedCount {
				t.Errorf("readFirstLines() LineCount = %v, want %v", result.LineCount, tt.expectedCount)
			}

			if result.TotalLines != tt.totalLines {
				t.Errorf("readFirstLines() TotalLines = %v, want %v", result.TotalLines, tt.totalLines)
			}

			if result.HasMore != tt.expectedMore {
				t.Errorf("readFirstLines() HasMore = %v, want %v", result.HasMore, tt.expectedMore)
			}

			if len(result.Lines) != len(tt.expectedLines) {
				t.Errorf("readFirstLines() returned %v lines, want %v", len(result.Lines), len(tt.expectedLines))
				return
			}

			for i, line := range result.Lines {
				if line != tt.expectedLines[i] {
					t.Errorf("readFirstLines() line %d = %q, want %q", i, line, tt.expectedLines[i])
				}
			}
		})
	}
}

func TestReadLastLines(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Create a test log file with known content
	testLogPath := filepath.Join(tempDir, "test.log")
	testContent := []string{
		"Line 1",
		"Line 2",
		"Line 3",
		"Line 4",
		"Line 5",
	}
	err := os.WriteFile(testLogPath, []byte(strings.Join(testContent, "\n")), 0600)
	if err != nil {
		t.Fatalf("Failed to create test log file: %v", err)
	}

	tests := []struct {
		name          string
		filePath      string
		n             int
		totalLines    int
		expectedLines []string
		expectedCount int
		expectedMore  bool
		expectError   bool
	}{
		{
			name:          "ReadLast3Lines",
			filePath:      testLogPath,
			n:             3,
			totalLines:    5,
			expectedLines: testContent[2:],
			expectedCount: 3,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ReadMoreLinesThanFileHas",
			filePath:      testLogPath,
			n:             10,
			totalLines:    5,
			expectedLines: testContent,
			expectedCount: 5,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "Read0Lines",
			filePath:      testLogPath,
			n:             0,
			totalLines:    5,
			expectedLines: []string{},
			expectedCount: 0,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "NonExistentFile",
			filePath:      filepath.Join(tempDir, "nonexistent.log"),
			n:             3,
			totalLines:    0,
			expectedLines: nil,
			expectedCount: 0,
			expectedMore:  false,
			expectError:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := readLastLines(tt.filePath, tt.n, tt.totalLines, lineDecoder{})

			// Check error expectation
			if (err != nil) != tt.expectError {
				t.Errorf("readLastLines() error = %v, expectError %v", err, tt.expectError)
				return
			}

			if tt.expectError {
				return // No need to check the result if we expected an error
			}

			// Check result
			if result.LineCount != tt.expectedCount {
				t.Errorf("readLastLines() LineCount = %v, want %v", result.LineCount, tt.expectedCount)
			}

			if result.TotalLines != tt.totalLines {
				t.Errorf("readLastLines() TotalLines = %v, want %v", result.TotalLines, tt.totalLines)
			}

			if result.HasMore != tt.expectedMore {
				t.Errorf("readLastLines() HasMore = %v, want %v", result.HasMore, tt.expectedMore)
			}

			if len(result.Lines) != len(tt.expectedLines) {
				t.Errorf("readLastLines() returned %v lines, want %v", len(result.Lines), len(tt.expectedLines))
				return
			}

			for i, line := range result.Lines {
				if line != tt.expectedLines[i] {
					t.Errorf("readLastLines() line %d = %q, want %q", i, line, tt.expectedLines[i])
				}
			}
		})
	}
}

// A tail must return the end of the file even when the sampled line count
// underestimates it, as it does when long lines open the file.
func TestReadLogLinesTailWithUnderestimatedCount(t *testing.T) {
	var b strings.Builder
	for range 1000 {
		b.WriteString(strings.Repeat("h", 1000))
		b.WriteByte('\n')
	}
	for i := range 20000 {
		fmt.Fprintf(&b, "line-%d\n", i)
	}
	path := filepath.Join(t.TempDir(), "skewed.log")
	require.NoError(t, os.WriteFile(path, []byte(b.String()), 0o600))

	result, err := ReadLogLines(path, LogReadOptions{Tail: 10000})

	require.NoError(t, err)
	require.Equal(t, 10000, len(result.Lines))
	require.Equal(t, "line-10000", result.Lines[0])
	require.Equal(t, "line-19999", result.Lines[9999])
	require.True(t, result.HasMore)
	require.GreaterOrEqual(t, result.TotalLines, result.LineCount+1)
}

// Reading by page must reach the last line even when the sampled line count
// underestimates the file, and the page that ends the file has counted it.
func TestReadLogLinesRangeWithUnderestimatedCount(t *testing.T) {
	var skewed strings.Builder
	for range 1000 {
		skewed.WriteString(strings.Repeat("h", 1000))
		skewed.WriteByte('\n')
	}
	for i := range 20000 {
		fmt.Fprintf(&skewed, "line-%d\n", i)
	}

	tests := []struct {
		name      string
		content   string
		options   LogReadOptions
		wantCount int
		wantLast  string
		wantMore  bool
		wantTotal int // Exact total, checked when wantMore is false
	}{
		{
			name:      "NoTrailingNewline",
			content:   strings.Repeat("x", 20*1024) + "\nresult",
			wantCount: 2,
			wantLast:  "result",
			wantTotal: 2,
		},
		{
			name:      "HeadNoTrailingNewline",
			content:   strings.Repeat("x", 20*1024) + "\nresult",
			options:   LogReadOptions{Head: 1},
			wantCount: 1,
			wantLast:  strings.Repeat("x", 20*1024),
			wantMore:  true,
		},
		{
			name:      "MiddlePage",
			content:   skewed.String(),
			options:   LogReadOptions{Offset: 15001, Limit: 1000},
			wantCount: 1000,
			wantLast:  "line-14999",
			wantMore:  true,
		},
		{
			name:      "LastPage",
			content:   skewed.String(),
			options:   LogReadOptions{Offset: 20001, Limit: 1000},
			wantCount: 1000,
			wantLast:  "line-19999",
			wantTotal: 21000,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "range.log")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))

			result, err := ReadLogLines(path, tt.options)

			require.NoError(t, err)
			require.Len(t, result.Lines, tt.wantCount)
			require.Equal(t, tt.wantLast, result.Lines[tt.wantCount-1])
			require.Equal(t, tt.wantMore, result.HasMore)
			if tt.wantMore {
				require.Greater(t, result.TotalLines, max(tt.options.Offset, 1)+tt.wantCount-1)
				return
			}
			require.Equal(t, tt.wantTotal, result.TotalLines)
			require.False(t, result.IsEstimate)
		})
	}
}

// A line too long to read must not hide the page before it.
func TestReadLogLinesRangeBeforeTooLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "toolong.log")
	content := "a\nb\n" + strings.Repeat("x", ScannerMaxTokenSize+1) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	result, err := ReadLogLines(path, LogReadOptions{Offset: 1, Limit: 2})

	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, result.Lines)
	require.True(t, result.HasMore)
}

// failingTransformer copies its input up to a '!' and fails there.
type failingTransformer struct {
	transform.NopResetter
	err error
}

func (f failingTransformer) Transform(dst, src []byte, _ bool) (int, int, error) {
	if before, _, ok := bytes.Cut(src, []byte{'!'}); ok {
		n := copy(dst, before)
		return n, n, f.err
	}
	n := copy(dst, src)
	return n, n, nil
}

// A read error after a full page does not show that another line exists.
func TestReadLinesRangeReadErrorAfterPage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.log")
	require.NoError(t, os.WriteFile(path, []byte("a\nb\n!"), 0o600))
	wantErr := errors.New("read failed")
	decoder := lineDecoder{stream: &encoding.Decoder{Transformer: failingTransformer{err: wantErr}}}

	_, err := readLinesRange(path, 1, 2, 3, decoder)

	require.ErrorIs(t, err, wantErr)
}

func TestReadLogLinesTailLineEndings(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		tail      int
		wantLines []string
		wantMore  bool
	}{
		{name: "TrailingNewline", content: "a\nb\nc\n", tail: 2, wantLines: []string{"b", "c"}, wantMore: true},
		{name: "NoTrailingNewline", content: "a\nb\nc", tail: 2, wantLines: []string{"b", "c"}, wantMore: true},
		{name: "CRLF", content: "a\r\nb\r\nc\r\n", tail: 2, wantLines: []string{"b", "c"}, wantMore: true},
		{name: "EmptyLastLine", content: "a\n\n", tail: 1, wantLines: []string{""}, wantMore: true},
		{name: "ExactlyAllLines", content: "a\nb\n", tail: 2, wantLines: []string{"a", "b"}, wantMore: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "endings.log")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))

			result, err := ReadLogLines(path, LogReadOptions{Tail: tt.tail})

			require.NoError(t, err)
			require.Equal(t, tt.wantLines, result.Lines)
			require.Equal(t, tt.wantMore, result.HasMore)
		})
	}
}

func TestReadLinesRange(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Create a test log file with known content
	testLogPath := filepath.Join(tempDir, "test.log")
	testContent := []string{
		"Line 1",
		"Line 2",
		"Line 3",
		"Line 4",
		"Line 5",
	}
	err := os.WriteFile(testLogPath, []byte(strings.Join(testContent, "\n")), 0600)
	if err != nil {
		t.Fatalf("Failed to create test log file: %v", err)
	}

	tests := []struct {
		name          string
		filePath      string
		offset        int
		limit         int
		totalLines    int
		expectedLines []string
		expectedCount int
		expectedMore  bool
		expectError   bool
	}{
		{
			name:          "ReadLines24",
			filePath:      testLogPath,
			offset:        2,
			limit:         3,
			totalLines:    5,
			expectedLines: testContent[1:4],
			expectedCount: 3,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ReadBeyondFileEnd",
			filePath:      testLogPath,
			offset:        4,
			limit:         10,
			totalLines:    5,
			expectedLines: testContent[3:],
			expectedCount: 2,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "OffsetBeyondFileSize",
			filePath:      testLogPath,
			offset:        10,
			limit:         5,
			totalLines:    5,
			expectedLines: []string{},
			expectedCount: 0,
			expectedMore:  false,
			expectError:   false,
		},
		{
			name:          "NegativeOffset",
			filePath:      testLogPath,
			offset:        -1,
			limit:         3,
			totalLines:    5,
			expectedLines: testContent[:3],
			expectedCount: 3,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "ZeroLimit",
			filePath:      testLogPath,
			offset:        2,
			limit:         0,
			totalLines:    5,
			expectedLines: []string{},
			expectedCount: 0,
			expectedMore:  true,
			expectError:   false,
		},
		{
			name:          "NonExistentFile",
			filePath:      filepath.Join(tempDir, "nonexistent.log"),
			offset:        1,
			limit:         5,
			totalLines:    0,
			expectedLines: nil,
			expectedCount: 0,
			expectedMore:  false,
			expectError:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := readLinesRange(tt.filePath, tt.offset, tt.limit, tt.totalLines, lineDecoder{})

			// Check error expectation
			if (err != nil) != tt.expectError {
				t.Errorf("readLinesRange() error = %v, expectError %v", err, tt.expectError)
				return
			}

			if tt.expectError {
				return // No need to check the result if we expected an error
			}

			// Check result
			if result.LineCount != tt.expectedCount {
				t.Errorf("readLinesRange() LineCount = %v, want %v", result.LineCount, tt.expectedCount)
			}

			if result.TotalLines != tt.totalLines {
				t.Errorf("readLinesRange() TotalLines = %v, want %v", result.TotalLines, tt.totalLines)
			}

			if result.HasMore != tt.expectedMore {
				t.Errorf("readLinesRange() HasMore = %v, want %v", result.HasMore, tt.expectedMore)
			}

			if len(result.Lines) != len(tt.expectedLines) {
				t.Errorf("readLinesRange() returned %v lines, want %v", len(result.Lines), len(tt.expectedLines))
				return
			}

			for i, line := range result.Lines {
				if line != tt.expectedLines[i] {
					t.Errorf("readLinesRange() line %d = %q, want %q", i, line, tt.expectedLines[i])
				}
			}
		})
	}
}

func TestEstimateLineCount(t *testing.T) {
	// Create a temporary directory for test files
	tempDir := t.TempDir()

	// Test cases
	tests := []struct {
		name             string
		content          string
		expectedCount    int
		expectedEstimate bool
		fileSize         int // in KB
	}{
		{
			name:             "SmallFileExactCount",
			content:          strings.Repeat("Line content\n", 100),
			expectedCount:    100,
			expectedEstimate: false,
			fileSize:         1, // 1KB
		},
		{
			name:             "MediumFileEstimatedCount",
			content:          strings.Repeat("Medium line content for testing estimation\n", 5000),
			expectedCount:    5000,
			expectedEstimate: true,
			fileSize:         200, // 200KB
		},
		{
			name:             "FileWithVaryingLineLengths",
			content:          generateVaryingLineLengths(5000),
			expectedCount:    5000,
			expectedEstimate: true,
			fileSize:         150, // 150KB
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create test file with specified content
			testFilePath := filepath.Join(tempDir, tt.name+".log")

			// For small files, write the exact content
			if tt.fileSize <= 10 {
				err := os.WriteFile(testFilePath, []byte(tt.content), 0600)
				if err != nil {
					t.Fatalf("Failed to create test file: %v", err)
				}
			} else {
				// For larger files, generate content to match the specified size
				// This is more efficient than generating a huge string in memory
				file, err := os.Create(testFilePath)
				if err != nil {
					t.Fatalf("Failed to create test file: %v", err)
				}
				defer func() {
					_ = file.Close()
				}()

				// Write content in chunks to reach desired file size
				contentBytes := []byte(tt.content)
				targetSize := tt.fileSize * 1024
				written := 0

				for written < targetSize {
					n, err := file.Write(contentBytes)
					if err != nil {
						t.Fatalf("Failed to write to test file: %v", err)
					}
					written += n
				}
			}

			// Get actual line count for verification
			actualLines, err := countLinesExact(testFilePath)
			if err != nil {
				t.Fatalf("Failed to count lines: %v", err)
			}

			// Test the estimateLineCount function
			count, isEstimate, err := estimateLineCount(testFilePath)
			if err != nil {
				t.Fatalf("estimateLineCount() error = %v", err)
			}

			// For small files, we expect exact counts
			if tt.fileSize < 10 {
				if isEstimate {
					t.Errorf("estimateLineCount() isEstimate = %v, want %v", isEstimate, false)
				}

				if count != actualLines {
					t.Errorf("estimateLineCount() count = %v, want %v", count, actualLines)
				}
			} else {
				// For large files, we expect estimates
				if !isEstimate {
					t.Errorf("estimateLineCount() isEstimate = %v, want %v", isEstimate, true)
				}

				// The estimate should be within 10% of the actual count
				errorMargin := float64(actualLines) * 0.1
				if float64(count) < float64(actualLines)-errorMargin || float64(count) > float64(actualLines)+errorMargin {
					t.Errorf("estimateLineCount() count = %v, actual = %v, outside 10%% error margin", count, actualLines)
				}
			}
		})
	}
}

// Helper function to generate content with varying line lengths
func generateVaryingLineLengths(lineCount int) string {
	var builder strings.Builder
	for i := range lineCount {
		// Vary line length between 10 and 100 characters
		lineLength := 10 + (i % 91)
		line := strings.Repeat("x", lineLength) + "\n"
		builder.WriteString(line)
	}
	return builder.String()
}

// A non-UTF-8 charset decodes only the lines that are not already UTF-8, so a
// log that mixes UTF-8 and code page output stays readable.
func TestReadLogLinesEncoding(t *testing.T) {
	encode := func(enc encoding.Encoding, s string) []byte {
		b, err := enc.NewEncoder().Bytes([]byte(s))
		if err != nil {
			t.Fatalf("Failed to encode %q: %v", s, err)
		}
		return b
	}
	mixed := slices.Concat(
		[]byte("開始\r\n"),
		encode(japanese.ShiftJIS, "こんにちは\r\n"),
		[]byte("done\r\n終了\r\n"),
	)

	tests := []struct {
		name    string
		content []byte
		options LogReadOptions
		want    []string
	}{
		{
			name:    "UTF8UnderShiftJIS",
			content: []byte("日本語の出力テスト\r\n"),
			options: LogReadOptions{Encoding: "shift_jis"},
			want:    []string{"日本語の出力テスト"},
		},
		{
			name:    "ShiftJIS",
			content: encode(japanese.ShiftJIS, "こんにちは\n"),
			options: LogReadOptions{Encoding: "shift_jis"},
			want:    []string{"こんにちは"},
		},
		{
			name:    "MixedHead",
			content: mixed,
			options: LogReadOptions{Encoding: "shift_jis", Head: 2},
			want:    []string{"開始", "こんにちは"},
		},
		{
			name:    "MixedTail",
			content: mixed,
			options: LogReadOptions{Encoding: "shift_jis", Tail: 3},
			want:    []string{"こんにちは", "done", "終了"},
		},
		{
			name:    "MixedRange",
			content: mixed,
			options: LogReadOptions{Encoding: "shift_jis", Offset: 2, Limit: 3},
			want:    []string{"こんにちは", "done", "終了"},
		},
		{
			// ISO-2022-JP text is 7-bit, which is also valid UTF-8.
			name:    "ISO2022JP",
			content: encode(japanese.ISO2022JP, "日本語\n"),
			options: LogReadOptions{Encoding: "iso-2022-jp"},
			want:    []string{"日本語"},
		},
		{
			// "~" before a newline continues the line in HZ-GB2312.
			name:    "HZGB2312Continuation",
			content: []byte("foo~\nbar\n"),
			options: LogReadOptions{Encoding: "hz-gb-2312"},
			want:    []string{"foobar"},
		},
		{
			name:    "UTF16LE",
			content: encode(unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM), "A\n日本\n"),
			options: LogReadOptions{Encoding: "utf-16le"},
			want:    []string{"A", "日本"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "step.out")
			if err := os.WriteFile(path, tt.content, 0600); err != nil {
				t.Fatalf("Failed to create test log file: %v", err)
			}

			result, err := ReadLogLines(path, tt.options)
			if err != nil {
				t.Fatalf("ReadLogLines() error = %v", err)
			}
			if !slices.Equal(result.Lines, tt.want) {
				t.Errorf("ReadLogLines() lines = %q, want %q", result.Lines, tt.want)
			}
		})
	}
}

func TestDecodeString(t *testing.T) {
	tests := []struct {
		name     string
		charset  string
		input    []byte
		expected string
	}{
		{
			name:     "EmptyInput",
			charset:  "utf-8",
			input:    []byte{},
			expected: "",
		},
		{
			name:     "UTF8NoDecoding",
			charset:  "utf-8",
			input:    []byte("Hello, World!"),
			expected: "Hello, World!",
		},
		{
			name:     "EmptyCharset",
			charset:  "",
			input:    []byte("Hello, World!"),
			expected: "Hello, World!",
		},
		{
			name:     "UnknownCharset",
			charset:  "unknown-charset-xyz",
			input:    []byte("Hello, World!"),
			expected: "Hello, World!",
		},
		{
			name:    "ShiftJIS",
			charset: "shift_jis",
			// "こんにちは" in Shift_JIS encoding
			input:    []byte{0x82, 0xb1, 0x82, 0xf1, 0x82, 0xc9, 0x82, 0xbf, 0x82, 0xcd},
			expected: "こんにちは",
		},
		{
			name:    "EUCJP",
			charset: "euc-jp",
			// "日本語" in EUC-JP encoding
			input:    []byte{0xc6, 0xfc, 0xcb, 0xdc, 0xb8, 0xec},
			expected: "日本語",
		},
		{
			name:    "ISO88591Latin1",
			charset: "iso-8859-1",
			// "café" with é as 0xe9 in ISO-8859-1
			input:    []byte{0x63, 0x61, 0x66, 0xe9},
			expected: "café",
		},
		{
			name:    "Windows1252",
			charset: "windows-1252",
			// "naïve" with ï as 0xef in Windows-1252
			input:    []byte{0x6e, 0x61, 0xef, 0x76, 0x65},
			expected: "naïve",
		},
		{
			name:    "GBK",
			charset: "gbk",
			// "中文" in GBK encoding
			input:    []byte{0xd6, 0xd0, 0xce, 0xc4},
			expected: "中文",
		},
		{
			name:    "Big5",
			charset: "big5",
			// "台" in Big5 encoding
			input:    []byte{0xa5, 0x78},
			expected: "台",
		},
		{
			name:    "EUCKR",
			charset: "euc-kr",
			// "한글" in EUC-KR encoding
			input:    []byte{0xc7, 0xd1, 0xb1, 0xdb},
			expected: "한글",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DecodeString(tt.charset, tt.input)
			if result != tt.expected {
				t.Errorf("DecodeString(%q, %v) = %q, want %q", tt.charset, tt.input, result, tt.expected)
			}
		})
	}
}

// Lines longer than bufio.Scanner's default 64 KiB limit must still be read.
func TestReadLogLinesLongLine(t *testing.T) {
	tempDir := t.TempDir()

	longLine := strings.Repeat("x", 200*1024)
	testLogPath := filepath.Join(tempDir, "long.log")
	content := "Line 1\n" + longLine + "\nLine 3\n"
	if err := os.WriteFile(testLogPath, []byte(content), 0600); err != nil {
		t.Fatalf("Failed to create test log file: %v", err)
	}

	tests := []struct {
		name    string
		options LogReadOptions
	}{
		{name: "Range", options: LogReadOptions{Offset: 1, Limit: 10}},
		{name: "Head", options: LogReadOptions{Head: 3}},
		{name: "Tail", options: LogReadOptions{Tail: 3}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ReadLogLines(testLogPath, tt.options)
			if err != nil {
				t.Fatalf("ReadLogLines() error = %v", err)
			}
			if result.LineCount != 3 || len(result.Lines) != 3 {
				t.Fatalf("ReadLogLines() LineCount = %v, want 3", result.LineCount)
			}
			if result.Lines[1] != longLine {
				t.Errorf("ReadLogLines() long line length = %d, want %d", len(result.Lines[1]), len(longLine))
			}
		})
	}
}

func TestDecodeStringCharsetNormalization(t *testing.T) {
	// Test that charset names are properly normalized
	// "こんにちは" in Shift_JIS encoding
	shiftJISInput := []byte{0x82, 0xb1, 0x82, 0xf1, 0x82, 0xc9, 0x82, 0xbf, 0x82, 0xcd}
	expected := "こんにちは"

	charsetVariations := []string{
		"shift_jis",
		"shift-jis",
		"shiftjis",
		"sjis",
		"s-jis",
	}

	for _, charset := range charsetVariations {
		t.Run(charset, func(t *testing.T) {
			result := DecodeString(charset, shiftJISInput)
			if result != expected {
				t.Errorf("DecodeString(%q, input) = %q, want %q", charset, result, expected)
			}
		})
	}
}

// BenchmarkReadLogLinesTail measures a live-viewer tail of a large log.
func BenchmarkReadLogLinesTail(b *testing.B) {
	path := filepath.Join(b.TempDir(), "large.log")
	file, err := os.Create(path)
	require.NoError(b, err)
	line := strings.Repeat("x", 120) + "\n"
	for range 1_000_000 {
		_, err = file.WriteString(line)
		require.NoError(b, err)
	}
	require.NoError(b, file.Close())

	b.ResetTimer()
	for b.Loop() {
		_, err := ReadLogLines(path, LogReadOptions{Tail: 1000})
		require.NoError(b, err)
	}
}
