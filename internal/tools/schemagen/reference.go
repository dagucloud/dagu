// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schemagen

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// none is a cell of the table with no value.
const none = "None"

// The markers between which a Markdown file of the skill holds the table of
// the built-in agent CLIs.
const (
	referenceBegin = "<!-- BEGIN agent CLIs: make schema writes this table from the CLI definitions. -->"
	referenceEnd   = "<!-- END agent CLIs -->"
)

// WriteReference writes the table of the built-in agent CLIs between the
// markers of the Markdown file at path.
func WriteReference(path string) error {
	doc, err := os.ReadFile(path) //nolint:gosec // path is the reference file that the developer passes in
	if err != nil {
		return err
	}
	begin := strings.Index(string(doc), referenceBegin)
	end := strings.Index(string(doc), referenceEnd)
	if begin < 0 || end < begin {
		return fmt.Errorf("%s: no lines %q and %q around the table", path, referenceBegin, referenceEnd)
	}
	begin += len(referenceBegin)
	out := string(doc[:begin]) + "\n\n" + cliTable() + "\n" + string(doc[end:])
	return fileutil.WriteFileAtomic(path, []byte(out), 0o644)
}

// cliTable returns the Markdown table of the built-in agent CLIs, one row
// for each.
func cliTable() string {
	var b strings.Builder
	b.WriteString("| CLI | `agent.run` | Protocols | `effort` | Built-in tools | `skills` | `harness.run` skills | Keys not taken |\n")
	b.WriteString("|-----|-------------|-----------|----------|----------------|----------|----------------------|----------------|\n")
	for _, cli := range agentcli.All() {
		provider := agentcli.Resolve(cli.Name, nil)
		_, lacks := spec.AgentRunKeys(provider)
		cells := []string{
			code(cli.Name),
			string(provider.Type()),
			protocolsCell(cli.Model),
			effortCell(cli),
			toolsCell(cli.Agent),
			skillsCell(provider.Skills()),
			yesNo(cli.SkillAgent != nil),
			codeList(lacks),
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	return b.String()
}

// protocolsCell returns the protocols of the model adapter m, in its order.
func protocolsCell(m *agentcli.ModelAdapter) string {
	if m == nil {
		return none
	}
	return codeList(m.Protocols)
}

// effortCell returns the effort levels that cli accepts, and the levels of
// each protocol on which it accepts fewer.
func effortCell(cli *agentcli.CLI) string {
	if cli.Model == nil {
		return none
	}
	cells := []string{codeList(spec.CLIEffortLevels(cli.Name))}
	for _, protocol := range cli.Model.Protocols {
		if _, ok := cli.Model.ProtocolEfforts[protocol]; ok {
			cells = append(cells, codeList(spec.CLIProtocolEffortLevels(cli.Name, protocol))+" on "+code(string(protocol)))
		}
	}
	return strings.Join(cells, "; ")
}

// toolsCell returns the built-in tools that the driver d turns on, those
// that turn on only together joined by "+", and the groups that it cannot
// turn on together.
func toolsCell(d *agentcli.Driver) string {
	if d == nil {
		return none
	}
	if d.Tools == nil {
		return "Its own"
	}
	group := map[string]string{}
	var groups []string
	for _, name := range spec.BuiltinToolNames() {
		if _, ok := d.Tools[name]; !ok || group[name] != "" {
			continue
		}
		members := []string{name}
		for _, other := range spec.BuiltinToolNames() {
			if slices.Contains(d.Tools.Together(name), other) {
				members = append(members, other)
			}
		}
		label := strings.Join(members, "+")
		for _, member := range members {
			group[member] = label
		}
		groups = append(groups, label)
	}
	cell := codeList(groups)
	var conflicts []string
	for _, pair := range d.ToolConflicts {
		conflict := code(group[pair[0]]) + " not with " + code(group[pair[1]])
		if !slices.Contains(conflicts, conflict) {
			conflicts = append(conflicts, conflict)
		}
	}
	if len(conflicts) > 0 {
		cell += "; " + strings.Join(conflicts, ", ")
	}
	return cell
}

// skillsCell returns how a CLI with delivery gets the skills of a step: as
// folders that it reads itself, through the tools of the tool bridge, or in
// its working directory, as on harness.run.
func skillsCell(delivery agentcli.SkillDelivery) string {
	switch delivery.(type) {
	case agentcli.SkillFiles:
		return "Folders"
	case agentcli.SkillTools:
		return "Tools"
	case agentcli.SkillWorkDir:
		return "Working directory"
	}
	return none
}

// code returns s as inline code.
func code(s string) string {
	return "`" + s + "`"
}

// codeList returns items as inline code, separated by commas, or none.
func codeList[S ~string](items []S) string {
	if len(items) == 0 {
		return none
	}
	cells := make([]string, len(items))
	for i, item := range items {
		cells[i] = code(string(item))
	}
	return strings.Join(cells, ", ")
}

// yesNo returns "Yes" for true and "No" for false.
func yesNo(ok bool) string {
	if ok {
		return "Yes"
	}
	return "No"
}
