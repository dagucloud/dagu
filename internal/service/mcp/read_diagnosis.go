// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// diagnosisData shapes a run diagnosis for dagu_read, with the URI of each
// run on a path and the log URI of each finding.
func diagnosisData(diagnosis frontendapi.DAGRunDiagnosis) map[string]any {
	root := runAddress{name: diagnosis.Root.Name, dagRunID: diagnosis.Root.ID}
	gaps := make([]map[string]any, 0, len(diagnosis.Gaps))
	for _, gap := range diagnosis.Gaps {
		gaps = append(gaps, map[string]any{
			"path":     diagnosisPath(root, gap.Path),
			"dagRunId": gap.SubRunID,
			"uri":      root.subRunAddress(gap.SubRunID).uri(),
		})
	}
	return map[string]any{
		"root": map[string]any{
			"name":        root.name,
			"dagRunId":    root.dagRunID,
			"uri":         root.uri(),
			"statusLabel": diagnosis.RootStatus.String(),
		},
		"failures":  diagnosisFindings(root, diagnosis.Failures),
		"aborts":    diagnosisFindings(root, diagnosis.Aborts),
		"gaps":      gaps,
		"truncated": diagnosis.Truncated,
	}
}

func diagnosisFindings(root runAddress, findings []frontendapi.DiagnosisFinding) []map[string]any {
	out := make([]map[string]any, 0, len(findings))
	for _, finding := range findings {
		last := len(finding.Path) - 1
		addr := diagnosisHopAddress(root, last, finding.Path[last])
		logURI := addr.logsURI()
		if step := finding.Path[last].Step; step != "" {
			logURI = addr.stepLogURI(step)
		}
		entry := map[string]any{
			"path":        diagnosisPath(root, finding.Path),
			"statusLabel": finding.StatusLabel,
			"logUri":      logURI,
		}
		if finding.Error != "" {
			entry["error"] = finding.Error
		}
		out = append(out, entry)
	}
	return out
}

func diagnosisPath(root runAddress, path []frontendapi.DiagnosisHop) []map[string]any {
	hops := make([]map[string]any, 0, len(path))
	for i, hop := range path {
		entry := map[string]any{
			"name":     hop.Run.Name,
			"dagRunId": hop.Run.ID,
			"uri":      diagnosisHopAddress(root, i, hop).uri(),
		}
		if hop.Step != "" {
			entry["step"] = hop.Step
		}
		hops = append(hops, entry)
	}
	return hops
}

// diagnosisHopAddress addresses the run of the hop at index i of a path,
// which starts at the root run and continues through child runs under it.
func diagnosisHopAddress(root runAddress, i int, hop frontendapi.DiagnosisHop) runAddress {
	if i == 0 {
		return root
	}
	return root.subRunAddress(hop.Run.ID)
}
