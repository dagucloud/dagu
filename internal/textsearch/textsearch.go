// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package textsearch

import (
	"bufio"
	"bytes"
	"errors"
	"math"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

var (
	// ErrNoMatch is returned when no match is found.
	ErrNoMatch = errors.New("no match found")
	// ErrEmptyPattern is returned when pattern is empty.
	ErrEmptyPattern = errors.New("empty pattern")
)

// Matcher is the interface for matching lines.
type Matcher interface {
	// Match returns true if the given line matches.
	Match(line string) bool
}

// GrepOptions represents grep options.
// If IsRegexp is true, the pattern is treated as a regular expression.
// Before and After are the number of lines before and after the matched line.
type GrepOptions struct {
	IsRegexp bool
	Before   int
	After    int
	Offset   int
	Limit    int
	Matcher  Matcher
}

var DefaultGrepOptions = GrepOptions{
	IsRegexp: true,
	Before:   2,
	After:    2,
}

// WindowResult contains a bounded snippet window and its continuation state.
type WindowResult struct {
	Matches    []*Match
	HasMore    bool
	NextOffset int
}

// Match contains a matching line and its surrounding text.
type Match struct {
	Line       string
	LineNumber int
	StartLine  int
}

// Grep reads data and returns lines that match the given pattern.
// If opts is nil, default options will be used.
func Grep(dat []byte, pattern string, opts GrepOptions) ([]*Match, error) {
	matches, _, err := GrepWithCount(dat, pattern, opts)
	return matches, err
}

// GrepWithCount reads data and returns matching snippets and the total match count.
func GrepWithCount(dat []byte, pattern string, opts GrepOptions) ([]*Match, int, error) {
	if pattern == "" {
		return nil, 0, ErrEmptyPattern
	}

	matcher, err := getMatcher(pattern, opts)
	if err != nil {
		return nil, 0, err
	}

	lines, matches, err := scanLines(dat, matcher)
	if err != nil {
		return nil, 0, err
	}

	return buildMatches(lines, matches, opts), len(matches), nil
}

// GrepWindow returns at most opts.Limit snippets after opts.Offset matches.
// It stops once it can determine whether a continuation page exists.
func GrepWindow(dat []byte, pattern string, opts GrepOptions) (*WindowResult, error) {
	if pattern == "" {
		return nil, ErrEmptyPattern
	}

	matcher, err := getMatcher(pattern, opts)
	if err != nil {
		return nil, err
	}

	before := max(opts.Before, 0)
	after := max(opts.After, 0)
	offset := max(opts.Offset, 0)
	limit := opts.Limit
	if limit <= 0 {
		limit = math.MaxInt
	}

	type pendingMatch struct {
		match          *Match
		lines          []string
		afterRemaining int
	}

	finalizePending := func(pending []*pendingMatch, force bool, out []*Match) ([]*pendingMatch, []*Match) {
		next := pending[:0]
		for _, item := range pending {
			if force || item.afterRemaining == 0 {
				item.match.Line = strings.Join(item.lines, "\n")
				out = append(out, item.match)
				continue
			}
			next = append(next, item)
		}
		return next, out
	}

	scanner := bufio.NewScanner(bytes.NewReader(dat))
	fileutil.ConfigureScanner(scanner)
	beforeBuf := make([]string, 0, before)
	results := make([]*Match, 0, min(limit, 8))
	pending := make([]*pendingMatch, 0, min(limit, 4))
	lineNumber := 0
	matchedCount := 0
	anyMatch := false
	stopCollecting := false
	hasMore := false

	for scanner.Scan() {
		line := scanner.Text()
		lineNumber++

		for _, item := range pending {
			if item.afterRemaining > 0 && lineNumber > item.match.LineNumber {
				item.lines = append(item.lines, line)
				item.afterRemaining--
			}
		}
		pending, results = finalizePending(pending, false, results)

		if !stopCollecting && matcher.Match(line) {
			anyMatch = true

			switch {
			case matchedCount < offset:
				matchedCount++
			case len(results)+len(pending) < limit:
				contextLines := append([]string(nil), beforeBuf...)
				contextLines = append(contextLines, line)
				item := &pendingMatch{
					match: &Match{
						StartLine:  lineNumber - len(beforeBuf),
						LineNumber: lineNumber,
					},
					lines:          contextLines,
					afterRemaining: after,
				}
				pending = append(pending, item)
				pending, results = finalizePending(pending, false, results)
				matchedCount++
			default:
				hasMore = true
				stopCollecting = true
			}
		}

		if before > 0 {
			if len(beforeBuf) == before {
				beforeBuf = append(beforeBuf[1:], line)
			} else {
				beforeBuf = append(beforeBuf, line)
			}
		}

		if stopCollecting && len(pending) == 0 {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	_, results = finalizePending(pending, true, results)
	if !anyMatch {
		return nil, ErrNoMatch
	}

	nextOffset := 0
	if hasMore {
		nextOffset = offset + len(results)
	}

	return &WindowResult{
		Matches:    results,
		HasMore:    hasMore,
		NextOffset: nextOffset,
	}, nil
}

// getMatcher returns a matcher based on the pattern and options.
func getMatcher(pattern string, opts GrepOptions) (Matcher, error) {
	if opts.Matcher != nil {
		return opts.Matcher, nil
	}
	return defaultMatcher(pattern, opts)
}

// scanLines scans through data and returns lines and their matched indices.
func scanLines(dat []byte, matcher Matcher) ([]string, []int, error) {
	scanner := bufio.NewScanner(bytes.NewReader(dat))
	fileutil.ConfigureScanner(scanner)
	var lines []string
	var matches []int
	var idx int

	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		if matcher.Match(line) {
			matches = append(matches, idx)
		}
		idx++
	}

	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}
	if len(matches) == 0 {
		return nil, nil, ErrNoMatch
	}
	return lines, matches, nil
}

// buildMatches constructs Match objects from matched line indices.
func buildMatches(lines []string, matches []int, opts GrepOptions) []*Match {
	var ret []*Match
	start := max(opts.Offset, 0)
	end := len(matches)
	// Compare against the remaining length instead of adding Limit to start:
	// math.MaxInt (the unbounded sentinel GrepWindow uses) would overflow
	// start+Limit into a negative slice bound.
	if opts.Limit > 0 && opts.Limit < end-start {
		end = start + opts.Limit
	}
	if start >= len(matches) {
		return ret
	}

	before := max(opts.Before, 0)
	after := max(opts.After, 0)
	for _, m := range matches[start:end] {
		low := max(0, m-before)
		high := min(len(lines), m+after+1)
		matchText := strings.Join(lines[low:high], "\n")

		ret = append(ret, &Match{
			StartLine:  low + 1,
			LineNumber: m + 1,
			Line:       matchText,
		})
	}
	return ret
}

func defaultMatcher(pattern string, opts GrepOptions) (Matcher, error) {
	if opts.IsRegexp {
		reg, err := regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
		return &regexpMatcher{
			Regexp: reg,
		}, nil
	}
	return &simpleMatcher{
		Pattern: pattern,
	}, nil
}

var _ Matcher = (*regexpMatcher)(nil)

type regexpMatcher struct {
	Regexp *regexp.Regexp
}

func (rm *regexpMatcher) Match(line string) bool {
	return rm.Regexp.MatchString(line)
}

var _ Matcher = (*simpleMatcher)(nil)

type simpleMatcher struct {
	Pattern string
}

func (rm *simpleMatcher) Match(line string) bool {
	return strings.Contains(line, rm.Pattern)
}
