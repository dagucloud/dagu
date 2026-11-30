// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"path/filepath"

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

// checkUntestedDAG loads the DAG file of dag as the DAG of a test file
// loads, and reports dag as an invalid file when it fails to load, else as
// a DAG without tests. Nothing of the DAG runs.
func checkUntestedDAG(ctx *Context, dag testFileRef, report *testReport) {
	if _, findings := dagtest.LoadDAG(ctx, dag.path, testLoadOptions(ctx)...); len(findings) > 0 {
		report.writeInvalidFile(dag.report, findings)
		return
	}
	report.addUntestedDAG(dag.report)
}
