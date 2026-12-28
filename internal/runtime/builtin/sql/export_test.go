// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sql

// Export internal functions for testing.
// This file is only compiled during testing (due to _test.go suffix).

// SplitStatements exports splitStatements for testing, using the syntax of
// the dialect whose placeholder is placeholder.
func SplitStatements(script, placeholder string) []string {
	return splitStatements(script, syntaxFor(placeholder))
}

// IsSelectQuery exports isSelectQuery for testing, using the syntax of the
// dialect whose placeholder is placeholder.
func IsSelectQuery(query, placeholder string) bool {
	return isSelectQuery(query, syntaxFor(placeholder))
}

// HasStatement exports hasStatement for testing.
var HasStatement = hasStatement

// CommentSyntax and PostgresComments export the comment rules for testing.
type CommentSyntax = commentSyntax

var PostgresComments = postgresComments
