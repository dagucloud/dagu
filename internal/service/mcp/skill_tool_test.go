// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/skill"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const testSkillMarkdown = "---\nname: refund-policy\ndescription: Decide refunds by the policy.\n---\n# Refund policy\n\nRefund within 30 days.\n"

// An agent creates a skill, gives it a file, reads both back, and removes
// them, each write previewed before it applies.
func TestSkillChangeLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session, skillsDir := newSkillMCPTest(t, true)
	skillDir := filepath.Join(skillsDir, "refund-policy")

	create := map[string]any{"type": changeTypeUpsertSkill, "name": "refund-policy", "content": testSkillMarkdown}
	preview := structuredMap(t, callTool(t, ctx, session, toolChange, create))
	assert.Equal(t, true, preview["valid"])
	assert.Equal(t, false, preview["applied"])
	assert.Equal(t, true, preview["created"])
	assert.NoDirExists(t, skillDir)

	create["mode"] = changeModeApply
	applied := structuredMap(t, callTool(t, ctx, session, toolChange, create))
	assert.Equal(t, true, applied["applied"])
	assert.Equal(t, true, applied["skill"].(map[string]any)["valid"])

	guide := map[string]any{"mode": changeModeApply, "type": changeTypeUpsertSkillFile, "name": "refund-policy", "path": "references/guide.md", "content": "# Guide\n"}
	assert.Equal(t, true, structuredMap(t, callTool(t, ctx, session, toolChange, guide))["created"])

	read := readSkillTarget(t, ctx, session, map[string]any{"target": readTargetSkill, "name": "refund-policy"})
	assert.Equal(t, testSkillMarkdown, read["content"])
	assert.Equal(t, true, read["valid"])
	assert.Len(t, read["files"], 2)
	file := readSkillTarget(t, ctx, session, map[string]any{"target": readTargetSkillFile, "name": "refund-policy", "path": "references/guide.md"})
	assert.Equal(t, "# Guide\n", file["content"])
	assert.Equal(t, read["hash"], file["hash"])
	list := readSkillTarget(t, ctx, session, map[string]any{"target": readTargetSkills})
	require.Len(t, list["items"], 1)
	assert.Equal(t, "refund-policy", list["items"].([]any)[0].(map[string]any)["name"])

	update := map[string]any{"mode": changeModeApply, "type": changeTypeUpsertSkill, "name": "refund-policy", "content": testSkillMarkdown + "\nAsk first.\n"}
	assert.Equal(t, true, structuredMap(t, callTool(t, ctx, session, toolChange, update))["updated"])

	removeFile := map[string]any{"mode": changeModeApply, "type": changeTypeDeleteSkillFile, "name": "refund-policy", "path": "references/guide.md"}
	assert.Equal(t, true, structuredMap(t, callTool(t, ctx, session, toolChange, removeFile))["applied"])
	assert.NoFileExists(t, filepath.Join(skillDir, "references", "guide.md"))

	removeSkill := map[string]any{"type": changeTypeDeleteSkill, "name": "refund-policy"}
	assert.Equal(t, false, structuredMap(t, callTool(t, ctx, session, toolChange, removeSkill))["applied"])
	assert.DirExists(t, skillDir)
	removeSkill["mode"] = changeModeApply
	assert.Equal(t, true, structuredMap(t, callTool(t, ctx, session, toolChange, removeSkill))["applied"])
	assert.NoDirExists(t, skillDir)

	missing := callTool(t, ctx, session, toolRead, map[string]any{"target": readTargetSkill, "name": "refund-policy"})
	require.True(t, missing.IsError)
	assert.Equal(t, readErrorResourceNotFound, structuredMap(t, missing)["code"])
}

// A SKILL.md that breaks the Agent Skills format is not valid in preview
// and in apply, and nothing is written.
func TestSkillChangeRefusesInvalidContent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session, skillsDir := newSkillMCPTest(t, true)

	result := callTool(t, ctx, session, toolChange, map[string]any{
		"mode": changeModeApply, "type": changeTypeUpsertSkill, "name": "refund-policy",
		"content": "---\nname: another-name\ndescription: Decide refunds.\n---\n",
	})
	require.False(t, result.IsError)
	output := structuredMap(t, result)
	assert.Equal(t, false, output["valid"])
	assert.Equal(t, false, output["applied"])
	assert.NotEmpty(t, output["errors"])
	assert.NoDirExists(t, filepath.Join(skillsDir, "refund-policy"))
}

// A skill change goes through the skills API, which refuses a caller that
// may not change DAGs.
func TestSkillChangeNeedsDAGWrite(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session, skillsDir := newSkillMCPTest(t, false)

	result := callTool(t, ctx, session, toolChange, map[string]any{
		"mode": changeModeApply, "type": changeTypeUpsertSkill, "name": "refund-policy", "content": testSkillMarkdown,
	})
	require.True(t, result.IsError)
	output := structuredMap(t, result)
	assert.Equal(t, changeErrorUnauthorized, output["code"])
	assert.Equal(t, "refund-policy", output["skillName"])
	assert.NotContains(t, output, "dagName")
	assert.NoDirExists(t, filepath.Join(skillsDir, "refund-policy"))
}

// skill_file returns text only: an image under assets/ is refused.
func TestSkillFileReadRefusesBinary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session, skillsDir := newSkillMCPTest(t, true)
	skillDir := filepath.Join(skillsDir, "refund-policy")
	require.NoError(t, os.MkdirAll(filepath.Join(skillDir, "assets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(testSkillMarkdown), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "assets", "logo.png"), []byte{0x89, 'P', 'N', 'G', 0xff}, 0o600))

	result := callTool(t, ctx, session, toolRead, map[string]any{"target": readTargetSkillFile, "name": "refund-policy", "path": "assets/logo.png"})
	require.True(t, result.IsError)
	assert.Equal(t, readErrorInvalidToolInput, structuredMap(t, result)["code"])
	assert.Equal(t, readFieldPath, structuredMap(t, result)["field"])
}

// A preview refuses a new file that the file limit of the skill would refuse
// on apply.
func TestSkillFilePreviewChecksQuota(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session, skillsDir := newSkillMCPTest(t, true)
	references := filepath.Join(skillsDir, "refund-policy", "references")
	require.NoError(t, os.MkdirAll(references, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "refund-policy", "SKILL.md"), []byte(testSkillMarkdown), 0o600))
	for i := range skill.MaxFiles - 1 {
		require.NoError(t, os.WriteFile(filepath.Join(references, fmt.Sprintf("note-%d.md", i)), nil, 0o600))
	}

	output := structuredMap(t, callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertSkillFile, "name": "refund-policy", "path": "references/extra.md", "content": "x",
	}))
	assert.Equal(t, false, output["valid"])
	errs := output["errors"].([]any)
	require.Len(t, errs, 1)
	assert.Equal(t, skill.RuleTooManyFiles, errs[0].(map[string]any)["rule"])
}

// A delete preview answers as the delete does for entries that the skill
// listing does not show as they are: a file inside a folder that breaks the
// layout, and a folder of the layout that holds only an entry with an issue.
func TestSkillFileDeletePreview(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session, skillsDir := newSkillMCPTest(t, true)
	skillDir := filepath.Join(skillsDir, "refund-policy")
	require.NoError(t, os.MkdirAll(filepath.Join(skillDir, "references"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(skillDir, "docs"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(testSkillMarkdown), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "references", ".env"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "docs", "old.md"), []byte("x"), 0o600))

	tests := []struct {
		name string
		path string
		code string // empty for a valid preview
	}{
		{"FileInFolderOutsideLayout", "docs/old.md", ""},
		{"LayoutFolder", "references", changeErrorInvalidToolInput},
		{"MissingFile", "references/missing.md", changeErrorResourceNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := callTool(t, ctx, session, toolChange, map[string]any{
				"type": changeTypeDeleteSkillFile, "name": "refund-policy", "path": tt.path,
			})
			output := structuredMap(t, result)
			if tt.code == "" {
				require.False(t, result.IsError, structuredJSON(t, result))
				assert.Equal(t, true, output["valid"])
				return
			}
			require.True(t, result.IsError)
			assert.Equal(t, tt.code, output["code"])
		})
	}
	assert.FileExists(t, filepath.Join(skillDir, "docs", "old.md"))
}

func TestSkillChangeInputErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		field string
	}{
		{"UnsafeName", `{"type":"delete_skill","name":"../dags"}`, changeFieldName},
		{"SkillMarkdownAsFile", `{"type":"upsert_skill_file","name":"refund-policy","path":"SKILL.md","content":"x"}`, changeFieldPath},
		{"FileOutsideLayout", `{"type":"upsert_skill_file","name":"refund-policy","path":"notes.md","content":"x"}`, changeFieldPath},
		{"DeleteSkillMarkdown", `{"type":"delete_skill_file","name":"refund-policy","path":"SKILL.md"}`, changeFieldPath},
		{"PathForSkill", `{"type":"delete_skill","name":"refund-policy","path":"references/guide.md"}`, changeFieldPath},
		{"MissingContent", `{"type":"upsert_skill","name":"refund-policy"}`, changeFieldContent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, changeErr := parseChangeToolInput(json.RawMessage(tt.input))
			require.NotNil(t, changeErr)
			assert.Equal(t, changeErrorInvalidToolInput, changeErr.Code)
			assert.Equal(t, tt.field, changeErr.Field)
			assert.Empty(t, changeErr.DAGURI)
		})
	}
}

func newSkillMCPTest(t *testing.T, writeDAGs bool) (*mcpsdk.ClientSession, string) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Paths.DAGsDir = t.TempDir()
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: writeDAGs}
	api := frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil, withDefaultNamespace(t))
	session := connectTestClient(t, context.Background(), NewServer(api))
	return session, filepath.Join(cfg.Paths.DAGsDir, "skills")
}

func readSkillTarget(t *testing.T, ctx context.Context, session *mcpsdk.ClientSession, args map[string]any) map[string]any {
	t.Helper()
	result := callTool(t, ctx, session, toolRead, args)
	require.False(t, result.IsError, structuredJSON(t, result))
	data, ok := structuredMap(t, result)["data"].(map[string]any)
	require.True(t, ok)
	return data
}
