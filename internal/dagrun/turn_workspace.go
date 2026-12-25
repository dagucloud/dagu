// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// CheckTurnWorkspace refuses a turn of the named conversation conversation
// in a child DAG-run whose labels, runLabels, put it in another workspace
// than rootLabels put its root DAG-run: the turn resumes what every earlier
// turn saw, and its reply is readable wherever its DAG-run is. It is the
// one rule of every host that starts turns.
func CheckTurnWorkspace(conversation string, rootLabels, runLabels []string) error {
	rootWorkspace, rootState := workspace.WorkspaceLabelFromLabels(ir.NewLabels(rootLabels))
	runWorkspace, runState := workspace.WorkspaceLabelFromLabels(ir.NewLabels(runLabels))
	if rootState != runState || rootWorkspace != runWorkspace {
		return fmt.Errorf("the conversation %q belongs to the workspace %q of the root DAG-run, and the DAG-run of the turn is in the workspace %q",
			conversation, rootWorkspace, runWorkspace)
	}
	return nil
}
