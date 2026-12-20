// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sql

// Export internal functions for testing.
// This file is only compiled during testing (due to _test.go suffix).

// SplitStatements exports splitStatements for testing.
var SplitStatements = splitStatements

// IsSelectQuery exports isSelectQuery for testing.
var IsSelectQuery = isSelectQuery

// HasStatement exports hasStatement for testing.
var HasStatement = hasStatement

// CommentSyntax and PostgresComments export the comment rules for testing.
type CommentSyntax = commentSyntax

var PostgresComments = postgresComments
