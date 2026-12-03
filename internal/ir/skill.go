// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// SkillEntry is one skill of a chat step, after the loader has read and
// checked its folder (Spec 096). The entry is a snapshot of one version of the
// skill: the run keeps it, so an edit of the folder, or a failover to another
// instance, does not change what the run received.
type SkillEntry struct {
	// Name is the name of the skill folder.
	Name string `json:"name"`
	// Description is the description of the front matter, on one line.
	Description string `json:"description"`
	// Body is the Markdown of SKILL.md after the front matter.
	Body string `json:"body"`
	// Hash identifies the version of the skill. It is the hash of Spec 096,
	// "The hash".
	Hash string `json:"hash,omitempty"`
	// Files lists the files that read_skill_file serves, sorted by path: the
	// files of references/ and scripts/.
	Files []SkillFile `json:"files,omitempty"`
}

// SkillFile is one file of a skill.
type SkillFile struct {
	// Path is relative to the skill folder, with / separators.
	Path string `json:"path"`
	Size int64  `json:"size"`
	// SHA256 is the SHA-256 of the content, in lower case hexadecimal.
	SHA256 string `json:"sha256"`
	// Text is the content of the file. It is nil for a file above the size
	// that read_skill_file returns.
	Text *string `json:"text,omitempty"`
}

// SkillDefinition is a skill that the effective catalog of a step offered. It
// is the record of the skill for the run.
type SkillDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Hash is the hash of the version of the skill that the step received.
	Hash string `json:"hash,omitempty"`
}
