// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package llm

import "strings"

const sseDataPrefix = "data:"

// ParseSSEDataLine extracts the payload from an SSE data field line.
// Per the WHATWG Server-Sent Events specification, a single leading U+0020
// space after the colon is optional and stripped when present.
func ParseSSEDataLine(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, sseDataPrefix)
	if !ok {
		return "", false
	}
	return strings.TrimPrefix(rest, " "), true
}
