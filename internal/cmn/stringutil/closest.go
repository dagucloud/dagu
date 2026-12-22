// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package stringutil

import "slices"

// Closest returns the string of known that s may mean: the one at the least
// Damerau-Levenshtein distance, at most 2 and at most a third of the length
// of s, and the first in lexicographic order on a tie. It returns "" when none
// is that close.
func Closest(s string, known []string) string {
	best, bestDistance := "", 3
	for _, candidate := range slices.Sorted(slices.Values(known)) {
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
