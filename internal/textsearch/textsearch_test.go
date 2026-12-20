// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package textsearch

import (
	"bufio"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/require"
)

func TestGrep(t *testing.T) {
	t.Parallel()
	wd, _ := os.Getwd()
	dir := filepath.Join(wd, "/testdata")
	for _, tc := range []struct {
		Name    string
		File    string
		Pattern string
		Opts    GrepOptions
		Want    []*Match
		IsErr   bool
	}{
		{
			Name:    "simple",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "b",
			Want: []*Match{
				{
					LineNumber: 2,
					StartLine:  2,
					Line:       "bb",
				}},
		},
		{
			Name:    "regexp",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "^b.",
			Opts: GrepOptions{
				IsRegexp: true,
			},
			Want: []*Match{
				{
					LineNumber: 2,
					StartLine:  2,
					Line:       "bb",
				}},
		},
		{
			Name:    "before",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "b",
			Opts: GrepOptions{
				Before: 1,
			},
			Want: []*Match{
				{
					LineNumber: 2,
					StartLine:  1,
					Line:       "aa\nbb",
				}},
		},
		{
			Name:    "before+after",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "cc",
			Opts: GrepOptions{
				Before: 2,
				After:  2,
			},
			Want: []*Match{
				{
					LineNumber: 3,
					StartLine:  1,
					Line:       "aa\nbb\ncc\ndd\nee",
				}},
		},
		{
			Name:    "before+after,firstline",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "aa",
			Opts: GrepOptions{
				Before: 1,
				After:  1,
			},
			Want: []*Match{
				{
					LineNumber: 1,
					StartLine:  1,
					Line:       "aa\nbb",
				}},
		},
		{
			Name:    "before+after,lastline",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "ee",
			Opts: GrepOptions{
				Before: 1,
				After:  1,
			},
			Want: []*Match{
				{
					LineNumber: 5,
					StartLine:  4,
					Line:       "dd\nee",
				}},
		},
		{
			Name:    "no match",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "no match text",
			IsErr:   true,
		},
		{
			Name:    "no file",
			File:    filepath.Join(dir, "dummy.txt"),
			Pattern: "aa",
			IsErr:   true,
		},
		{
			Name:    "no pattern",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "",
			IsErr:   true,
		},
		{
			Name:    "invalid regexp",
			File:    filepath.Join(dir, "test.txt"),
			Pattern: "(aa",
			Opts: GrepOptions{
				IsRegexp: true,
			},
			IsErr: true,
		},
	} {
		t.Run(tc.Name, func(t *testing.T) {
			dat, _ := os.ReadFile(tc.File)
			ret, err := Grep(dat, tc.Pattern, tc.Opts)
			if tc.IsErr {
				require.Empty(t, ret)
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.Want, ret)
		})
	}
}

// Lines longer than bufio.Scanner's default 64 KiB limit must still be searched.
func TestGrep_LongLine(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 200*1024) + " needle"
	dat := []byte("first\n" + long + "\nlast\n")
	opts := GrepOptions{IsRegexp: false}

	matches, err := Grep(dat, "needle", opts)
	require.NoError(t, err)
	require.Len(t, matches, 1)
	require.Equal(t, 2, matches[0].LineNumber)

	window, err := GrepWindow(dat, "needle", opts)
	require.NoError(t, err)
	require.Len(t, window.Matches, 1)
	require.Equal(t, 2, window.Matches[0].LineNumber)
}

func TestGrepWindow(t *testing.T) {
	t.Parallel()

	dat := []byte("aa\nneedle 1\nbb\nneedle 2\ncc\nneedle 3\ndd")
	result, err := GrepWindow(dat, "needle", GrepOptions{
		Before: 1,
		After:  1,
		Limit:  2,
	})
	require.NoError(t, err)
	require.Len(t, result.Matches, 2)
	require.True(t, result.HasMore)
	require.Equal(t, 2, result.NextOffset)
	require.Equal(t, "aa\nneedle 1\nbb", result.Matches[0].Line)
	require.Equal(t, "bb\nneedle 2\ncc", result.Matches[1].Line)

	next, err := GrepWindow(dat, "needle", GrepOptions{
		Before: 1,
		After:  1,
		Offset: result.NextOffset,
		Limit:  2,
	})
	require.NoError(t, err)
	require.Len(t, next.Matches, 1)
	require.False(t, next.HasMore)
	require.Equal(t, "cc\nneedle 3\ndd", next.Matches[0].Line)
}

func TestGrepUnboundedLimitDoesNotOverflow(t *testing.T) {
	t.Parallel()

	dat := []byte("needle 1\nneedle 2\nneedle 3\n")
	// math.MaxInt is the unbounded sentinel GrepWindow accepts. Grep must
	// treat it the same way instead of overflowing start+Limit into a
	// negative slice bound.
	matches, err := Grep(dat, "needle", GrepOptions{Offset: 1, Limit: math.MaxInt})
	require.NoError(t, err)
	require.Len(t, matches, 2)
	require.Equal(t, 2, matches[0].LineNumber)
	require.Equal(t, 3, matches[1].LineNumber)
}

func TestGrepScannerError(t *testing.T) {
	t.Parallel()

	oversized := bytes.Repeat([]byte("a"), fileutil.ScannerMaxTokenSize+1)
	opts := GrepOptions{IsRegexp: false}

	_, err := Grep(oversized, "needle", opts)
	require.ErrorIs(t, err, bufio.ErrTooLong)

	_, _, err = GrepWithCount(oversized, "needle", opts)
	require.ErrorIs(t, err, bufio.ErrTooLong)

	_, err = GrepWindow(oversized, "needle", opts)
	require.ErrorIs(t, err, bufio.ErrTooLong)
}

func TestGrepNegativeContextClamped(t *testing.T) {
	t.Parallel()

	dat := []byte("aa\nbb\nneedle\ndd\nee\n")
	for _, opts := range []GrepOptions{
		{Before: -2, After: 0},
		{Before: 0, After: -2},
		{Before: -5, After: -3, Limit: 1},
	} {
		matches, total, err := GrepWithCount(dat, "needle", opts)
		require.NoError(t, err)
		require.Equal(t, 1, total)
		require.Len(t, matches, 1)
		require.Equal(t, 3, matches[0].LineNumber)
		require.Equal(t, 3, matches[0].StartLine)
		require.Equal(t, "needle", matches[0].Line)

		window, err := GrepWindow(dat, "needle", opts)
		require.NoError(t, err)
		require.Len(t, window.Matches, 1)
		require.Equal(t, 3, window.Matches[0].LineNumber)
		require.Equal(t, 3, window.Matches[0].StartLine)
		require.Equal(t, "needle", window.Matches[0].Line)
	}
}
