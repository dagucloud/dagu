// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"regexp"
	"strings"
	"unicode"
)

// DAGNameMaxLen is the maximum supported DAG name length.
const DAGNameMaxLen = 40

var dagNameRegex = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

// ValidateDAGName validates a DAG name according to shared rules.
// Empty name is allowed because callers may provide one from context.
func ValidateDAGName(name string) error {
	if name == "" {
		return nil
	}
	if name == "." || name == ".." {
		return ErrNameInvalidChars
	}
	if len(name) > DAGNameMaxLen {
		return ErrNameTooLong
	}
	if !dagNameRegex.MatchString(name) {
		return ErrNameInvalidChars
	}
	return nil
}

// ValidateQueueName reports whether name can name a queue. A queue name is
// not "." or "..", holds no path separator or control character, and has no
// unresolved "${" reference. An empty name is valid: the queue defaults to
// the DAG name.
func ValidateQueueName(name string) error {
	if name == "." || name == ".." {
		return ErrQueueNameInvalidChars
	}
	if strings.ContainsFunc(name, func(r rune) bool {
		return r == '/' || r == '\\' || unicode.IsControl(r)
	}) {
		return ErrQueueNameInvalidChars
	}
	if strings.Contains(name, "${") {
		return ErrQueueNameUnresolved
	}
	return nil
}
