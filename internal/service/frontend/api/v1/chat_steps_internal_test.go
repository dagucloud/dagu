// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"testing"

	apiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A message to a chat step is audited with its size, never its text.
func TestChatMessageAudit(t *testing.T) {
	t.Parallel()
	store := &restAuditStore{}
	a := &API{auditService: audit.New(store)}
	target := chatStepTarget{rootRef: ir.NewDAGRunRef("deploy", "run-1"), subDAGRunID: "child-1", stepName: "plan"}
	action := sendChatMessageAction(context.Background(), &apiv1.SendStepMessageRequest{Message: "use token s3cr3t"})

	a.logChatAction(context.Background(), target, action, true)

	require.Len(t, store.entries, 1)
	entry := store.entries[0]
	assert.Equal(t, audit.CategoryDAG, entry.Category)
	assert.Equal(t, "sub_dag_step_chat_message", entry.Action)
	assert.Contains(t, entry.Details, `"message_bytes":16`)
	assert.Contains(t, entry.Details, `"sub_dag_run_id":"child-1"`)
	assert.NotContains(t, entry.Details, "s3cr3t")
}
