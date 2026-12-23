// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec022_mcp_change_tool_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	"github.com/stretchr/testify/require"
)

func TestChangeApplyCreatesDAG(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	dagName := "mcp_change_apply_create"
	spec := fixtureSpec(t, "valid_initial.yaml")
	dagURI := changeDAGSpecURI(dagName)

	result := callChange(t, fixture.session, changeArguments("apply", "upsert_dag", dagName, spec))
	output := requireChangeSuccess(t, result, "DAG change applied.", dagURI)
	require.Equal(t, "apply", requireString(t, output, "mode"))
	require.Equal(t, dagName, requireString(t, output, "dagName"))
	require.True(t, requireBool(t, output, "valid"))
	require.True(t, requireBool(t, output, "applied"))
	require.True(t, requireBool(t, output, "created"))
	require.False(t, requireBool(t, output, "updated"))
	require.Empty(t, requireArray(t, output, "errors"))
	require.Contains(t, output, "dag")

	require.Equal(t, spec, requireReadDAGSpec(t, fixture.session, dagName))
	requireNoDAGRuns(t, fixture.session, dagName)
}

func TestChangeApplyUpdatesExistingDAG(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	dagName := "mcp_change_apply_update"
	initialSpec := fixtureSpec(t, "valid_initial.yaml")
	updatedSpec := fixtureSpec(t, "valid_updated.yaml")
	dagURI := changeDAGSpecURI(dagName)

	createResult := callChange(t, fixture.session, changeArguments("apply", "upsert_dag", dagName, initialSpec))
	createOutput := requireChangeSuccess(t, createResult, "DAG change applied.", dagURI)
	require.True(t, requireBool(t, createOutput, "created"))
	require.False(t, requireBool(t, createOutput, "updated"))

	updateResult := callChange(t, fixture.session, changeArguments("apply", "upsert_dag", dagName, updatedSpec))
	updateOutput := requireChangeSuccess(t, updateResult, "DAG change applied.", dagURI)
	require.Equal(t, "apply", requireString(t, updateOutput, "mode"))
	require.Equal(t, dagName, requireString(t, updateOutput, "dagName"))
	require.True(t, requireBool(t, updateOutput, "valid"))
	require.True(t, requireBool(t, updateOutput, "applied"))
	require.False(t, requireBool(t, updateOutput, "created"))
	require.True(t, requireBool(t, updateOutput, "updated"))
	require.Contains(t, updateOutput, "dag")

	require.Equal(t, updatedSpec, requireReadDAGSpec(t, fixture.session, dagName))
	requireNoDAGRuns(t, fixture.session, dagName)
}

func TestChangeApplyInvalidDoesNotOverwriteExistingDAG(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	dagName := "mcp_change_apply_invalid"
	initialSpec := fixtureSpec(t, "valid_initial.yaml")
	invalidSpec := fixtureSpec(t, "invalid_malformed_yaml.yaml")
	dagURI := changeDAGSpecURI(dagName)

	createResult := callChange(t, fixture.session, changeArguments("apply", "upsert_dag", dagName, initialSpec))
	createOutput := requireChangeSuccess(t, createResult, "DAG change applied.", dagURI)
	require.True(t, requireBool(t, createOutput, "created"))

	invalidResult := callChange(t, fixture.session, changeArguments("apply", "upsert_dag", dagName, invalidSpec))
	invalidOutput := requireChangeSuccess(t, invalidResult, "DAG spec is not valid; no changes were applied.", dagURI)
	require.Equal(t, "apply", requireString(t, invalidOutput, "mode"))
	require.False(t, requireBool(t, invalidOutput, "valid"))
	require.False(t, requireBool(t, invalidOutput, "applied"))
	require.NotEmpty(t, requireArray(t, invalidOutput, "errors"))
	require.NotContains(t, invalidOutput, "created")
	require.NotContains(t, invalidOutput, "updated")

	require.Equal(t, initialSpec, requireReadDAGSpec(t, fixture.session, dagName))
	requireNoDAGRuns(t, fixture.session, dagName)
}

// An upsert refuses the files that break a rule of Spec 002 "Documents" with
// the errors dagu validate gives, also the ones that load.
func TestChangeRefusesDocumentsThatValidateRejects(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	dagName := "mcp_change_document_rules"
	initialSpec := fixtureSpec(t, "valid_initial.yaml")
	fixture.server.CreateDAG(t, dagName, initialSpec)

	for file, want := range map[string]string{
		"entrypoint_name_forbidden.yaml":   "entrypoint document must not define name",
		"missing_steps.yaml":               "entrypoint document must define steps",
		"empty_steps.yaml":                 "entrypoint document steps must be a non-empty sequence",
		"steps_mapping_forbidden.yaml":     "entrypoint document steps must be a non-empty sequence",
		"empty_document.yaml":              "document 2 must not be empty",
		"empty_document_between.yaml":      "document 2 must not be empty",
		"later_document_without_name.yaml": "document 2 must define name",
		"duplicate_document_names.yaml":    `DAG document name "child" must be unique`,
	} {
		spec := fixtureSpec(t, filepath.Join("..", "..", "spec002_schema", "testdata", file))
		for _, mode := range []string{"preview", "apply"} {
			result := callChange(t, fixture.session, changeArguments(mode, "upsert_dag", dagName, spec))
			output := requireChangeSuccess(t, result, "DAG spec is not valid; no changes were applied.", changeDAGSpecURI(dagName))
			require.False(t, requireBool(t, output, "valid"), file)
			require.False(t, requireBool(t, output, "applied"), file)
			require.Equal(t, []any{want}, requireArray(t, output, "errors"), file)
		}
	}
	require.Equal(t, initialSpec, requireReadDAGSpec(t, fixture.session, dagName))
}

// A DAG that names itself was written before Spec 002 forbade it. It runs under
// that name, so an edit keeps the name or is told what dropping it leaves.
func TestChangeOfDAGThatNamesItself(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	dagName := "mcp_change_named"
	unnamedSpec := fixtureSpec(t, "valid_initial.yaml")
	namedSpec := "name: legacy\n" + unnamedSpec
	fixture.server.CreateDAG(t, dagName, namedSpec)

	change := func(mode, spec string) map[string]any {
		t.Helper()
		return mcptest.StructuredMap(t, callChange(t, fixture.session, changeArguments(mode, "upsert_dag", dagName, spec)))
	}

	edited := namedSpec + "\nmax_active_steps: 2\n"
	for _, mode := range []string{"preview", "apply"} {
		output := change(mode, edited)
		require.True(t, requireBool(t, output, "valid"), output["errors"])
		requireWarning(t, output, "entrypoint document must not define name, but keep the line")
	}
	require.Equal(t, edited, requireReadDAGSpec(t, fixture.session, dagName))

	output := change("apply", "name: other\n"+unnamedSpec)
	require.False(t, requireBool(t, output, "applied"))
	require.Equal(t, []any{"entrypoint document must not define name"}, requireArray(t, output, "errors"))

	for _, mode := range []string{"preview", "apply"} {
		output := change(mode, unnamedSpec)
		require.True(t, requireBool(t, output, "valid"), output["errors"])
		requireWarning(t, output, `this edit changes the name of the DAG from "legacy" to "mcp_change_named"`)
	}
	require.Equal(t, unnamedSpec, requireReadDAGSpec(t, fixture.session, dagName))
}

// A stored DAG that breaks a rule of Spec 002 "Documents" and runs stays
// editable: the edit gets a warning for the rule.
func TestChangeOfDAGThatBreaksDocumentRules(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)

	for file, want := range map[string]string{
		"missing_steps.yaml":           "entrypoint document must define steps",
		"empty_steps.yaml":             "entrypoint document steps must be a non-empty sequence",
		"steps_mapping_forbidden.yaml": "entrypoint document steps must be a non-empty sequence",
		"empty_document.yaml":          "document 2 must not be empty",
	} {
		dagName := "mcp_change_" + strings.TrimSuffix(file, ".yaml")
		spec := fixtureSpec(t, filepath.Join("..", "..", "spec002_schema", "testdata", file))
		fixture.server.CreateDAG(t, dagName, spec)

		edited := "# edited\n" + spec
		output := mcptest.StructuredMap(t, callChange(t, fixture.session, changeArguments("apply", "upsert_dag", dagName, edited)))
		require.True(t, requireBool(t, output, "applied"), "%s: %v", file, output["errors"])
		requireWarning(t, output, want)
		require.Equal(t, edited, requireReadDAGSpec(t, fixture.session, dagName))
	}
}

// requireWarning requires a warning of output whose message starts with prefix.
func requireWarning(t *testing.T, output map[string]any, prefix string) {
	t.Helper()
	for _, item := range requireArray(t, output, "warnings") {
		if message, _ := item.(map[string]any)["message"].(string); strings.HasPrefix(message, prefix) {
			return
		}
	}
	require.Failf(t, "missing warning", "%q in %v", prefix, output["warnings"])
}

func TestChangeApplyAffectsOnlyNamedDAG(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	targetName := "mcp_change_apply_target"
	otherName := "mcp_change_apply_other"
	targetSpec := fixtureSpec(t, "valid_initial.yaml")
	otherSpec := fixtureSpec(t, "valid_updated.yaml")
	dagURI := changeDAGSpecURI(targetName)
	fixture.server.CreateDAG(t, otherName, otherSpec)

	result := callChange(t, fixture.session, changeArguments("apply", "upsert_dag", targetName, targetSpec))
	output := requireChangeSuccess(t, result, "DAG change applied.", dagURI)
	require.Equal(t, "apply", requireString(t, output, "mode"))
	require.True(t, requireBool(t, output, "valid"))
	require.True(t, requireBool(t, output, "applied"))
	require.True(t, requireBool(t, output, "created"))
	require.False(t, requireBool(t, output, "updated"))
	require.Contains(t, output, "dag")

	require.Equal(t, targetSpec, requireReadDAGSpec(t, fixture.session, targetName))
	require.Equal(t, otherSpec, requireReadDAGSpec(t, fixture.session, otherName))
	requireNoDAGRuns(t, fixture.session, targetName)
	requireNoDAGRuns(t, fixture.session, otherName)
}
