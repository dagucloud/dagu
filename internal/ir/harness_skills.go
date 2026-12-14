// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"fmt"
	"regexp"
	"strings"
)

// HarnessSkill names a complete skill directory in a GitHub repository.
type HarnessSkill struct {
	Source string
	Name   string
}

// HarnessSkillNodeVersion is the default Node.js release for the skills CLI.
const HarnessSkillNodeVersion = "v22.22.0"

var (
	harnessSkillSource = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_.][a-zA-Z0-9_.-]*$`)
	harnessSkillName   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	harnessSkillHex    = regexp.MustCompile(`^[a-fA-F0-9]+$`)
	harnessSkillTag    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]*(?:/[a-zA-Z0-9][a-zA-Z0-9_.+-]*)*$`)
)

// IsHarnessSkillCommitSHA reports whether a revision is a full Git commit SHA.
func IsHarnessSkillCommitSHA(revision string) bool {
	return len(revision) == 40 && harnessSkillHex.MatchString(revision)
}

// validHarnessSkillRevision accepts full SHAs and conservative literal tag
// names, not abbreviated hashes, ref expressions or refspecs.
func validHarnessSkillRevision(revision string) bool {
	if harnessSkillHex.MatchString(revision) {
		return IsHarnessSkillCommitSHA(revision)
	}
	return harnessSkillTag.MatchString(revision) && !strings.Contains(revision, "..") &&
		!strings.HasSuffix(revision, ".") && !strings.Contains(revision+"/", ".lock/")
}

// ParseHarnessSkills checks literal skill declarations at load and execution
// and returns the skills from GitHub. Skill names are checked only for
// duplicates; Step.HarnessSkills holds those skills.
func ParseHarnessSkills(raw any) ([]HarnessSkill, error) {
	var list []any
	switch v := raw.(type) {
	case []any:
		list = v
	case []map[string]any:
		for _, item := range v {
			list = append(list, item)
		}
	default:
		return nil, fmt.Errorf("skills must be an array of skill names and objects")
	}

	seen := make(map[string]bool)
	skills := make([]HarnessSkill, 0, len(list))
	for i, item := range list {
		// A string names a skill of the skills directory, which the loader
		// reads into Step.HarnessSkills.
		if name, ok := item.(string); ok {
			name = strings.TrimSpace(name)
			if seen[name] {
				return nil, fmt.Errorf("skills[%d] duplicates skill name %q", i, name)
			}
			seen[name] = true
			continue
		}
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("skills[%d] must be a skill name or an object", i)
		}
		for key := range entry {
			if key != "source" && key != "name" {
				return nil, fmt.Errorf("skills[%d] has unsupported field %q", i, key)
			}
		}
		source, _ := entry["source"].(string)
		name, _ := entry["name"].(string)
		repo, revision, versioned := strings.Cut(source, "@")
		if !harnessSkillSource.MatchString(repo) || strings.HasSuffix(repo, ".git") || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") ||
			(versioned && !validHarnessSkillRevision(revision)) {
			return nil, fmt.Errorf("skills[%d].source must be GitHub owner/repo, optionally followed by @<tag> or @<full commit SHA>", i)
		}
		if len(name) > 64 || !harnessSkillName.MatchString(name) {
			return nil, fmt.Errorf("skills[%d].name must be a lowercase skill name of at most 64 characters", i)
		}
		if seen[name] {
			return nil, fmt.Errorf("skills[%d] duplicates skill name %q", i, name)
		}
		seen[name] = true
		skills = append(skills, HarnessSkill{Source: source, Name: name})
	}
	return skills, nil
}

// HarnessSkillAgent maps built-in Dagu providers to their supported agent IDs
// in the pinned Vercel skills CLI. AiderDesk is not the Aider CLI.
func HarnessSkillAgent(provider string) (string, bool) {
	switch provider {
	case "claude":
		return "claude-code", true
	case "copilot":
		return "github-copilot", true
	case "gemini":
		return "gemini-cli", true
	case "kiro":
		return "kiro-cli", true
	case "qwen":
		return "qwen-code", true
	case "amp", "cline", "codex", "cursor", "droid", "goose", "kilo", "opencode", "pi":
		return provider, true
	default:
		return "", false
	}
}

// HarnessSkillRegistry returns a distinct standard-registry alias for inferred
// Node when the workflow's explicit tools use a non-standard registry.
// The reference is part of the alias so the toolset cache key includes it.
func HarnessSkillRegistry(registry *ToolRegistry) string {
	if registry == nil || strings.TrimSpace(registry.Type) == "" || strings.TrimSpace(registry.Type) == "standard" {
		return ""
	}
	name := "dagu-skills-standard-" + DefaultAquaStandardRegistryRef
	if strings.TrimSpace(registry.Name) == name {
		name += "-fallback"
	}
	return name
}
