// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/yamlutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

// LibraryScheduleWarning is the warning about a library DAG that sets a
// schedule, which no namespace runs.
const LibraryScheduleWarning = "library DAGs are not scheduled, so the schedule of this DAG never starts a run"

var errEntrypointName = errors.New("entrypoint document must not define name")

// ValidateDocuments checks the rules for the documents of a DAG file (Spec
// 002 "Documents"). A load does not enforce them, so that a file written
// before them still runs: a file that loads can break one. Data that is not
// valid YAML gives the error of the parser.
func ValidateDocuments(data []byte) ir.ErrorList {
	file, err := parser.ParseBytes(yamlutil.TrimByteOrderMark(data), 0)
	if err != nil {
		return ir.ErrorList{err}
	}
	if file == nil || len(file.Docs) == 0 {
		return ir.ErrorList{errors.New("yaml stream must contain at least one DAG document")}
	}

	var errs ir.ErrorList
	names := map[string]struct{}{}
	for i, doc := range file.Docs {
		errs = append(errs, validateDocument(i, doc, names)...)
	}
	return errs
}

// ValidateDocumentsEdit is ValidateDocuments for data that replaces stored in
// the DAG file called fileName. A rule that stored breaks too is a warning,
// not an error, since the stored file may be running. So is a change of the
// DAG's name by an edit that drops the name of the entrypoint document.
func ValidateDocumentsEdit(stored, data []byte, fileName string) (ir.ErrorList, []string) {
	broken := map[string]struct{}{}
	for _, err := range ValidateDocuments(stored) {
		broken[err.Error()] = struct{}{}
	}
	oldName, oldKnown := entrypointName(stored, fileName)
	newName, newKnown := entrypointName(data, fileName)

	var errs ir.ErrorList
	var warnings []string
	named := false
	for _, err := range ValidateDocuments(data) {
		_, tolerated := broken[err.Error()]
		warning := err.Error() + "; the stored DAG breaks this rule already, so the edit is not refused"
		if errors.Is(err, errEntrypointName) {
			named = true
			// Whether a file that cannot be read had the name is unknown.
			tolerated = !oldKnown || tolerated && oldName == newName
			warning = keptNameWarning(newName, fileName, oldKnown)
		}
		if tolerated {
			warnings = append(warnings, warning)
		} else {
			errs = append(errs, err)
		}
	}
	if !named && oldKnown && newKnown && oldName != newName {
		warnings = append(warnings, fmt.Sprintf("this edit changes the name of the DAG from %q to %q: %s; once saved, dagu_change does not accept the name line again, but the web editor does",
			oldName, newName, leftBehind(oldName)))
	}
	return errs, warnings
}

// keptNameWarning is the warning on an edit with the entrypoint name name.
// storedKnown reports that the stored file could be read, and has that name.
func keptNameWarning(name, fileName string, storedKnown bool) string {
	if name == fileName {
		return errEntrypointName.Error() + "; it is the file name, so the line can be removed"
	}
	if !storedKnown {
		return fmt.Sprintf("%s; the stored file is not valid YAML, so its name is unknown: keep the line only if the file had it before, as without it %s",
			errEntrypointName, leftBehind(name))
	}
	return fmt.Sprintf("%s, but keep the line in this DAG: without it the DAG is called %q, and %s",
		errEntrypointName, fileName, leftBehind(name))
}

// leftBehind says what a DAG called name loses with that name.
func leftBehind(name string) string {
	return fmt.Sprintf("its run history, DAG-scoped state, and default queue stay under %q", name)
}

// entrypointName returns the name that a DAG file called fileName gives its
// DAG, or false when data does not decode.
func entrypointName(data []byte, fileName string) (string, bool) {
	docs, err := Documents(data)
	if err != nil {
		return "", false
	}
	if len(docs) > 0 && docs[0]["name"] != nil {
		if name := strings.TrimSpace(fmt.Sprint(docs[0]["name"])); name != "" {
			return name, true
		}
	}
	return fileName, true
}

// validateDocument returns the errors of the document at index. names holds
// the names of the documents before it, and gets its own.
func validateDocument(index int, doc *ast.DocumentNode, names map[string]struct{}) []error {
	label := "entrypoint document"
	if index > 0 {
		label = fmt.Sprintf("document %d", index+1)
	}
	root, ok := withoutProperties(doc.Body).(*ast.MappingNode)
	if !ok || len(root.Values) == 0 {
		return []error{fmt.Errorf("%s must not be empty", label)}
	}

	fields := map[string]ast.Node{}
	for _, item := range root.Values {
		if key, ok := item.Key.(*ast.StringNode); ok {
			fields[key.Value] = withoutProperties(item.Value)
		}
	}
	var errs []error
	if err := validateDocumentName(index, label, fields, names); err != nil {
		errs = append(errs, err)
	}
	if err := validateDocumentSteps(label, fields); err != nil {
		errs = append(errs, err)
	}
	return errs
}

func validateDocumentName(index int, label string, fields map[string]ast.Node, names map[string]struct{}) error {
	node, defined := fields["name"]
	if index == 0 {
		if defined {
			return errEntrypointName
		}
		return nil
	}
	if !defined {
		return fmt.Errorf("%s must define name", label)
	}
	name, ok := node.(*ast.StringNode)
	if !ok || strings.TrimSpace(name.Value) == "" {
		return fmt.Errorf("%s name must be a non-empty string", label)
	}
	if _, exists := names[name.Value]; exists {
		return fmt.Errorf("DAG document name %q must be unique", name.Value)
	}
	names[name.Value] = struct{}{}
	return nil
}

func validateDocumentSteps(label string, fields map[string]ast.Node) error {
	node, defined := fields["steps"]
	if !defined {
		return fmt.Errorf("%s must define steps", label)
	}
	if steps, ok := node.(*ast.SequenceNode); !ok || len(steps.Values) == 0 {
		return fmt.Errorf("%s steps must be a non-empty sequence", label)
	}
	return nil
}

// withoutProperties returns node without its anchor and tag, which do not
// change what it holds.
func withoutProperties(node ast.Node) ast.Node {
	for {
		switch n := node.(type) {
		case *ast.AnchorNode:
			node = n.Value
		case *ast.TagNode:
			node = n.Value
		default:
			return node
		}
	}
}
