// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package convert

import (
	"fmt"
	"math"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// ConversationHeadToProto converts the head of a conversation to its wire
// shape.
func ConversationHeadToProto(head dagrun.ConversationHead) (*coordinatorv1.ConversationHead, error) {
	if head.Turns < 0 || head.Turns > math.MaxInt32 {
		return nil, fmt.Errorf("conversation turns out of range: %d", head.Turns)
	}
	out := &coordinatorv1.ConversationHead{Turns: int32(head.Turns), LastTurnId: head.LastTurnID} //nolint:gosec // Bounds checked above.
	if active := head.Active; active != nil {
		out.Active = &coordinatorv1.ConversationActiveTurn{
			Id:         active.ID,
			DagRunName: active.DAGRun.Name,
			DagRunId:   active.DAGRun.ID,
			AttemptId:  active.AttemptID,
			Step:       active.Step,
			StartedAt:  active.StartedAt.UnixNano(),
		}
	}
	for _, file := range head.Files {
		out.Files = append(out.Files, &coordinatorv1.ConversationFileInfo{Name: file.Name, Size: file.Size, Sha256: file.SHA256})
	}
	return out, nil
}

// ProtoToConversationHead converts the wire shape of the head of a
// conversation back. A nil head is the head of a conversation with no turn.
func ProtoToConversationHead(head *coordinatorv1.ConversationHead) dagrun.ConversationHead {
	out := dagrun.ConversationHead{Turns: int(head.GetTurns()), LastTurnID: head.GetLastTurnId()}
	if active := head.GetActive(); active != nil {
		out.Active = &dagrun.ActiveTurn{
			ID:        active.GetId(),
			DAGRun:    ir.NewDAGRunRef(active.GetDagRunName(), active.GetDagRunId()),
			AttemptID: active.GetAttemptId(),
			Step:      active.GetStep(),
			StartedAt: time.Unix(0, active.GetStartedAt()).UTC(),
		}
	}
	for _, file := range head.GetFiles() {
		out.Files = append(out.Files, dagrun.ConversationFile{Name: file.GetName(), Size: file.GetSize(), SHA256: file.GetSha256()})
	}
	return out
}
