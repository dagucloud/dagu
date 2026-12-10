// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withFiles is a skill with a reference and a script, as the loader keeps it.
func withFiles() ir.SkillEntry {
	e := skillEntry("guide", "Read the references.")
	e.Hash = strings.Repeat("a", 64)
	e.Files = []ir.SkillFile{
		{Path: "references/a.md", Size: 4, Text: new("# A\n")},
		{Path: "scripts/run.sh", Size: 8, Text: new("echo hi\n")},
	}
	return e
}

func TestReadSkillFileToolExistsOnlyWhenAFileIsReadable(t *testing.T) {
	t.Parallel()

	plain, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{skillEntry("refund", "Body")}})
	require.NoError(t, err)
	assert.Equal(t, []string{"load_skill"}, toolNames(plain))

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{withFiles()}})
	require.NoError(t, err)
	assert.Equal(t, []string{"load_skill", "read_skill_file"}, toolNames(registry))
}

// Spec 090: read_skill_file takes a place in the catalog.
func TestBuildToolRegistryReadSkillFileCountsAgainstMaxTools(t *testing.T) {
	t.Parallel()

	limit := 1
	_, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{
		Skills:   []ir.SkillEntry{withFiles()},
		MaxTools: &limit,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 tools, above max_tools 1")
}

func TestExecutor_LoadSkillListsTheFilesAndKeepsAHashFreeCatalog(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{withFiles()}})
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")
	got := callSkillTool(t, exec, "load_skill", `{"name":"guide"}`)
	assert.Empty(t, got.Error)
	assert.True(t, strings.HasPrefix(got.Content, "<skill_content name=\"guide\">\nRead the references."), got.Content)
	assert.Contains(t, got.Content, "<file>references/a.md</file>")
	assert.Contains(t, got.Content, "<file>scripts/run.sh</file>")
	assert.True(t, strings.HasSuffix(got.Content, "</skill_content>"))

	// The catalog never changes: no hash, no count, no time.
	assert.NotContains(t, registry.SkillSet().systemText(), strings.Repeat("a", 64))
}

func TestExecutor_ReadSkillFile(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{withFiles()}})
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")

	ok := callSkillTool(t, exec, "read_skill_file", `{"name":"guide","path":"references/a.md"}`)
	assert.Empty(t, ok.Error)
	assert.Equal(t, "# A\n", ok.Content)
	ok = callSkillTool(t, exec, "read_skill_file", `{"name":"guide","path":"scripts/run.sh"}`)
	assert.Equal(t, "echo hi\n", ok.Content)

	for _, tc := range []struct{ args, want string }{
		{`{"name":"guide","path":"assets/logo.bin"}`, "has no file"},
		{`{"name":"guide","path":"SKILL.md"}`, "has no file"},
		{`{"name":"guide","path":"../../etc/passwd"}`, "has no file"},
		{`{"name":"guide","path":"/etc/passwd"}`, "has no file"},
		{`{"name":"guide","path":"references/missing.md"}`, "references/a.md"},
		{`{"name":"other","path":"references/a.md"}`, `skill "other" is not available`},
		{`{"name":"guide"}`, "has no file"},
	} {
		got := callSkillTool(t, exec, "read_skill_file", tc.args)
		assert.Empty(t, got.Content, tc.args)
		assert.Contains(t, got.Error, tc.want, tc.args)
	}
}

func TestReadSkillFileRefusesALargeFile(t *testing.T) {
	t.Parallel()

	e := withFiles()
	e.Files = append(e.Files, ir.SkillFile{Path: "references/big.md", Size: 256*1024 + 1})
	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{e}})
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")
	got := callSkillTool(t, exec, "read_skill_file", `{"name":"guide","path":"references/big.md"}`)
	assert.Contains(t, got.Error, `the file "references/big.md" of the skill "guide" is 262145 bytes; the limit of read_skill_file is 262144 bytes`)
	listed := callSkillTool(t, exec, "load_skill", `{"name":"guide"}`)
	assert.NotContains(t, listed.Content, "big.md", "load_skill lists only the files that the model can read")

	only := skillEntry("large", "Only a large file.")
	only.Files = []ir.SkillFile{{Path: "references/big.md", Size: 256*1024 + 1}}
	registry, err = BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{only}})
	require.NoError(t, err)
	got = callSkillTool(t, NewToolExecutor(registry, ""), "read_skill_file", `{"name":"large","path":"references/a.md"}`)
	assert.True(t, strings.HasSuffix(got.Error, "the files that you can read: none"), got.Error)
}

// Both lists of files stop at 100 paths and tell the model how many are left.
func TestSkillFileListsAreCut(t *testing.T) {
	t.Parallel()

	e := skillEntry("guide", "Read the references.")
	for i := range 101 {
		e.Files = append(e.Files, ir.SkillFile{Path: fmt.Sprintf("references/r%03d.md", i), Size: 1, Text: new("x")})
	}
	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{e}})
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")

	loaded := callSkillTool(t, exec, "load_skill", `{"name":"guide"}`)
	assert.Contains(t, loaded.Content, "<file>references/r099.md</file>\n  <!-- 1 more files not listed -->")
	assert.NotContains(t, loaded.Content, "r100.md")

	missing := callSkillTool(t, exec, "read_skill_file", `{"name":"guide","path":"references/none.md"}`)
	assert.True(t, strings.HasSuffix(missing.Error, "references/r099.md and 1 more"), missing.Error)
	assert.NotContains(t, missing.Error, "r100.md")

	// A file past the list stays readable.
	last := callSkillTool(t, exec, "read_skill_file", `{"name":"guide","path":"references/r100.md"}`)
	assert.Equal(t, "x", last.Content)
}
