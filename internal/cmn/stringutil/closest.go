// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package stringutil

import (
	"slices"
	"unicode/utf8"
)

// maxClosestLen is the longest string that Closest matches, in bytes. It
// bounds the work, since the strings can come from a workflow file.
const maxClosestLen = 255

// Closest returns the string of known that s may mean: the one at the least
// Damerau-Levenshtein distance, at most 2 and at most a third of the length
// of s, and the first in lexicographic order on a tie. It returns "" when none
// is that close, or s is longer than 255 bytes.
func Closest(s string, known []string) string {
	if len(s) > maxClosestLen {
		return ""
	}
	best, bestDistance := "", 3
	length := utf8.RuneCountInString(s)
	for _, candidate := range slices.Sorted(slices.Values(known)) {
		// The distance is at least the difference of the lengths.
		if diff := utf8.RuneCountInString(candidate) - length; diff >= bestDistance || -diff >= bestDistance {
			continue
		}
		d := editDistance(s, candidate)
		if d < bestDistance && d*3 <= len(s) {
			best, bestDistance = candidate, d
		}
	}
	return best
}

// editDistance returns the Damerau-Levenshtein distance between a and b,
// counting an adjacent transposition as one edit (the optimal string
// alignment distance).
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}
