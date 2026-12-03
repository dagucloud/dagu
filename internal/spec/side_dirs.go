// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"path/filepath"
	"slices"
	"sort"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// sideFileCollector records the side files (the files of the skills) that the
// build of one file reads and the version of each skill. It is shared by every
// document of the file.
type sideFileCollector struct {
	paths []string
	refs  []ir.SkillRef
}

// addSkill records the version of a skill once.
func (c *sideFileCollector) addSkill(ref ir.SkillRef) {
	if c == nil {
		return
	}
	for _, r := range c.refs {
		if r.Name == ref.Name && r.Dir == ref.Dir {
			return
		}
	}
	c.refs = append(c.refs, ref)
}

// skillRefs returns the recorded skill versions, sorted by name.
func (c *sideFileCollector) skillRefs() []ir.SkillRef {
	if c == nil || len(c.refs) == 0 {
		return nil
	}
	out := slices.Clone(c.refs)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// add records the absolute path of a side file once. A nil collector ignores it.
func (c *sideFileCollector) add(path string) {
	if c == nil {
		return
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if !slices.Contains(c.paths, path) {
		c.paths = append(c.paths, path)
	}
}

// list returns the recorded paths, sorted.
func (c *sideFileCollector) list() []string {
	if c == nil || len(c.paths) == 0 {
		return nil
	}
	out := slices.Clone(c.paths)
	sort.Strings(out)
	return out
}
