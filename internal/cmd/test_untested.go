// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/goccy/go-yaml"
)

// testedDAGFile returns the DAG file that the test file at path tests
// (Spec 101, Where Test Files Live): its dag resolved against the test
// file's directory, else the DAG file beside it. A test file that does not
// decode tests the DAG file beside it. It mirrors testedDAGPath in
// internal/dagtest; keep the two in step.
func testedDAGFile(path string) string {
	var file struct {
		DAG string `yaml:"dag"`
	}
	if data, err := fileutil.ReadFile(path); err == nil && yaml.Unmarshal(data, &file) == nil && file.DAG != "" {
		if filepath.IsAbs(file.DAG) {
			return file.DAG
		}
		return filepath.Join(filepath.Dir(path), file.DAG)
	}
	base, _ := spec.CutTestFileSuffix(path)
	if yml := base + ".yml"; !fileutil.IsFile(base+".yaml") && fileutil.IsFile(yml) {
		return yml
	}
	return base + ".yaml"
}

// namespaceFile returns the file whose namespace the selected file at path runs
// in: the DAG file a test file tests, or the DAG file itself. A test file
// whose DAG file does not exist, or belongs to no namespace, stays in the
// namespace of its own directory, which runs it or reports it as invalid.
func (c *Context) namespaceFile(path string) (string, error) {
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil || !spec.IsTestFile(path) {
		return path, nil
	}
	dag := testedDAGFile(path)
	if !fileutil.IsFile(dag) {
		return path, nil
	}
	owner, err := c.namespaceOf(dag)
	if err != nil || owner == "" {
		return path, err
	}
	return dag, nil
}

// checkDAGsWithoutTests loads each DAG file of s that no selected test
// file tests as the DAG of a test file loads, and reports it as an invalid
// file when it fails to load, else as a DAG without tests. The child DAG
// files that the DAG files of s call, and that s holds nowhere, are checked
// after them, in the order found, as are their own children, so a broken
// child fails the run even where DAG discovery leaves out its directory.
// Nothing of any DAG runs.
func checkDAGsWithoutTests(ctx *Context, s testSelection, report *testReport) error {
	if len(s.dags) == 0 {
		return nil
	}
	tested := s.testedDAGs()
	queue := slices.Clone(s.dags)
	for i := 0; i < len(queue); i++ {
		dag := queue[i]
		fileCtx, err := ctx.inNamespaceOf(dag.path)
		if err != nil {
			return &exitStatusError{code: testExitInvalid, err: err}
		}
		isTested := tested.has(dag.resolved)
		if err := fileCtx.refuseBlocked(dag.path); err != nil {
			// Its test file reports a tested DAG that does not load.
			if !isTested {
				report.writeUnloadedDAG(dag.report, []dagtest.Finding{{Message: err.Error()}})
			}
			continue
		}
		loaded, findings := dagtest.LoadDAG(fileCtx, dag.path, testLoadOptions(fileCtx)...)
		if isTested {
			// Its test file reports a DAG that fails to load.
			findings = nil
		}
		if loaded != nil {
			children, errs := fileCtx.calledDAGFiles(foundFile{path: dag.path, abs: dag.path, resolved: dag.resolved}, loaded)
			for _, err := range errs {
				findings = append(findings, dagtest.Finding{Message: err.Error()})
			}
			for _, child := range children {
				if s.selected.add(child.resolved) {
					queue = append(queue, testFileRef{path: child.abs, report: testReportPath(child.abs), resolved: child.resolved})
				}
			}
		}
		switch {
		case len(findings) > 0:
			report.writeUnloadedDAG(dag.report, findings)
		case !isTested:
			report.addUntestedDAG(dag.report)
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
	}
	return nil
}
