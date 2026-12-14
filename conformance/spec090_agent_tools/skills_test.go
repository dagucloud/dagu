// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec090_agent_tools_test

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/ir"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
)

const (
	refundBody   = "Refund an order in 30 days. Ask a manager above 100 euros."
	toneBody     = "Be warm and short."
	contactsText = "Legal team: legal@example.com\n"
)

// skillsEnv sets the DAGs directory to the project, so the skills directory
// is the folder skills of the project (Spec 096, "Terms").
func skillsEnv(dagu *harness.Runner, extra ...string) []string {
	return append([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath(".")}, extra...)
}

// loadSkillEnum returns the names that the schema of load_skill lists.
func (r chatRequest) loadSkillEnum(t *testing.T) []string {
	t.Helper()
	for _, tool := range r.Tools {
		if tool.Function.Name == "load_skill" {
			return tool.Function.Parameters.Properties["name"].Enum
		}
	}
	t.Fatalf("no load_skill tool in %v", r.toolNames())
	return nil
}

// Spec 090, "Use at run time": a step with skills sends the section Skills in
// the system message and the tool load_skill. The section lists each skill
// with its description and holds no body.
func TestSkillsSectionAndLoadSkillTool(t *testing.T) {
	t.Parallel()

	l := newLLM(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(skillsEnv(dagu, env(l)...), "start", "skills_step.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 1)
	system := requests[0].message("system")
	require.True(t, strings.HasPrefix(system, "You help customers.\n\n"), system)
	require.Contains(t, system, "## Skills\n")
	require.Contains(t, system, "`load_skill`")
	require.Contains(t, system, "- refund-policy: Rules for a refund")
	require.Contains(t, system, "- tone-of-voice: How to talk to a customer")
	require.NotContains(t, system, refundBody)
	require.NotContains(t, system, toneBody)

	require.Equal(t, []string{"load_skill"}, requests[0].toolNames())
	require.Equal(t, []string{"refund-policy", "tone-of-voice"}, requests[0].loadSkillEnum(t))
}

// Spec 090, "Use at run time": load_skill returns the body of the skill, on
// each call. Each request still offers the tool and the section.
func TestLoadSkillReturnsTheBodyOnEachCall(t *testing.T) {
	t.Parallel()

	call := toolCall("load_skill", `{"name":"refund-policy"}`)
	l := newLLM(t, call, call)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(skillsEnv(dagu, env(l)...), "start", "skills_step.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 3)
	for _, request := range requests[1:] {
		role, content := request.lastMessage(t)
		require.Equal(t, "tool", role)
		require.Contains(t, content, "# Refund policy")
		require.Contains(t, content, refundBody)
		require.Contains(t, request.message("system"), "- refund-policy: Rules for a refund")
		require.Equal(t, []string{"load_skill"}, request.toolNames())
	}
}

// Spec 090, "Use at run time": a skill with a file in references/ adds the
// tool read_skill_file. It returns the text of that file, and a path outside
// the files of the skill gives an error result that holds no text of the
// other file.
func TestReadSkillFile(t *testing.T) {
	t.Parallel()

	l := newLLM(t,
		toolCall("read_skill_file", `{"name":"escalation","path":"references/contacts.md"}`),
		toolCall("read_skill_file", `{"name":"escalation","path":"../refund-policy/SKILL.md"}`),
	)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(skillsEnv(dagu, env(l)...), "start", "skills_files_step.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 3)
	require.Equal(t, []string{"load_skill", "read_skill_file"}, requests[0].toolNames())

	role, content := requests[1].lastMessage(t)
	require.Equal(t, "tool", role)
	// A Windows checkout can give the fixture CRLF line ends.
	require.Equal(t, contactsText, strings.ReplaceAll(content, "\r\n", "\n"))

	role, content = requests[2].lastMessage(t)
	require.Equal(t, "tool", role)
	require.True(t, strings.HasPrefix(content, "Error: "), content)
	require.NotContains(t, content, refundBody)
}

// Spec 090, "Use at run time": load_skill takes a place in the catalog and
// counts against max_tools.
func TestLoadSkillCountsAgainstMaxTools(t *testing.T) {
	t.Parallel()

	l := newLLM(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(skillsEnv(dagu, env(l)...), "start", "skills_max_tools.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), "2 tools, above max_tools 1")
	require.Empty(t, l.captured())
}

// Spec 090, "Skill errors": dagu validate rejects a skill that does not
// exist, a skill that breaks a rule of the format, an item that is not a
// skill name, and a DAG tool named load_skill on a step with skills. The
// error names the item, the skill and the rule.
func TestValidateRejectsBadSkills(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture  string
		messages []string
	}{
		{"invalid_missing_skill.yaml", []string{`llm.skills[0]`, `skill "nowhere" does not exist`}},
		{"invalid_skill_name_mismatch.yaml", []string{`llm.skills[0]`, `skill "name-mismatch"`, "SKILL.md", "name-folder"}},
		{"invalid_skill_front_matter_key.yaml", []string{`llm.skills[0]`, `skill "bad-key"`, `"model"`, "front-matter-key"}},
		{"invalid_skill_object_item.yaml", []string{`llm.skills[0]`, "a skill item must be a skill name"}},
		{"invalid_tool_named_load_skill.yaml", []string{`llm.dags[0]`, `"load_skill" is reserved`}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(skillsEnv(dagu), "validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			output := result.Stdout() + result.Stderr()
			for _, message := range tc.messages {
				require.Contains(t, output, message)
			}
		})
	}
}

// Spec 090, "Skill files": a step reads its skills from the folder skills of
// the DAGs directory only. A folder skills next to the DAG file is not read.
func TestSkillsNextToTheDAGFileAreNotRead(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.Mkdir("dags")
	result := dagu.RunWithEnv([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("dags")}, "validate", "skills_step.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), `skill "refund-policy" does not exist`)
}

// referenceFileBytes is the size of the largest file that read_skill_file
// returns.
const referenceFileBytes = 256 * 1024

// Spec 090, "Skill list": the text of the skills of a step, the bodies and
// the files that read_skill_file returns, is at most 4 MiB. dagu validate
// refuses a step above it, with one skill or with several that fit below it
// alone, and the error gives the number and the limit.
func TestValidateRejectsSkillTextAboveTheLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		fixture string
		// files is the number of reference files of each skill.
		files   map[string]int
		path    string
		message *regexp.Regexp
	}{
		// 17 files hold 4.25 MiB of text.
		{"one skill", "skills_huge.yaml", map[string]int{"huge": 17}, "llm.skills[0]",
			regexp.MustCompile(`skill "huge" holds (\d+) bytes of text, above the limit of 4194304 bytes`)},
		// 9 files hold 2.25 MiB in each skill and 4.5 MiB in the two.
		{"two skills", "skills_huge_pair.yaml", map[string]int{"half-a": 9, "half-b": 9}, "llm.skills",
			regexp.MustCompile(`the skills of the step up to "half-b" hold (\d+) bytes of text, above the limit of 4194304 bytes`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			file := strings.Repeat("x", referenceFileBytes)
			total := 0
			for name, files := range tc.files {
				dagu.WriteFile("skills/"+name+"/SKILL.md",
					"---\nname: "+name+"\ndescription: A skill with many references\n---\nRead the references.\n")
				for i := range files {
					dagu.WriteFile(fmt.Sprintf("skills/%s/references/part-%02d.md", name, i), file)
				}
				total += files * referenceFileBytes
			}

			result := dagu.RunWithEnv(skillsEnv(dagu), "validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			output := result.Stdout() + result.Stderr()
			require.Contains(t, output, tc.path)
			match := tc.message.FindStringSubmatch(output)
			require.NotNil(t, match, output)
			size, err := strconv.Atoi(match[1])
			require.NoError(t, err)
			require.Greater(t, size, total)
		})
	}
}

// noteSecret is the value of the secret of skills_secret_description.yaml,
// which the description of the skill secret-note holds.
const noteSecret = "spec090-skill-note-secret"

// Spec 090, "Skill record": a secret value of the run in the description of
// a skill is masked in the record of the step, as in the system message.
func TestSkillRecordMasksASecretInTheDescription(t *testing.T) {
	t.Parallel()

	l := newLLM(t)
	dagu := harness.NewRunner(t)
	home := t.TempDir()
	result := dagu.RunWithEnv(skillsEnv(dagu, env(l, "DAGU_HOME="+home, "SPEC090_NOTE_TOKEN="+noteSecret)...),
		"start", "skills_secret_description.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 1)
	system := requests[0].message("system")
	require.Contains(t, system, "- secret-note: Notes for the token *")
	require.NotContains(t, system, noteSecret)

	skills := savedNode(t, home, "skills_secret_description", "ask").SkillDefinitions
	require.Len(t, skills, 1)
	require.Equal(t, "secret-note", skills[0].Name)
	require.True(t, strings.HasPrefix(skills[0].Description, "Notes for the token *"), skills[0].Description)
	require.NotContains(t, skills[0].Description, noteSecret)
}

// savedNode returns the saved node of step in the run of the DAG dag, from
// the status files below home.
func savedNode(t *testing.T, home, dag, step string) *ir.Node {
	t.Helper()
	var found *ir.Node
	require.NoError(t, filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != filedagrun.JSONLStatusFile {
			return err
		}
		status, err := filedagrun.ParseStatusFile(path)
		if err != nil || status.Name != dag {
			return err
		}
		for _, node := range status.Nodes {
			if node.Step.Name == step {
				found = node
			}
		}
		return nil
	}))
	require.NotNil(t, found, "the saved node of %s in %s", step, dag)
	return found
}
