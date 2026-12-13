// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package logpath

const (
	// AgentStreamSuffix ends the name of the stream file of an agent.run
	// step, which is the name of the step's stdout log with this suffix.
	AgentStreamSuffix = ".stream.jsonl"
	// AgentStreamCommitSuffix ends the name of the file, next to a stream
	// file that a coordinator keeps, that records the last record it added.
	AgentStreamCommitSuffix = ".commit"
)
