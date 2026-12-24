// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package convert provides conversion functions between execution types and proto messages.
package convert

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// DAGRunStatusToProto converts ir.DAGRunStatus to proto. It leaves out
// empty nodes and pending step retries, which a stored run may hold and
// ProtoToDAGRunStatus refuses.
func DAGRunStatusToProto(s *ir.DAGRunStatus) (*coordinatorv1.DAGRunStatusProto, error) {
	if s == nil {
		return nil, nil
	}
	sent := *s
	sent.Nodes = without(s.Nodes, emptyNode)
	sent.PendingStepRetries = without(s.PendingStepRetries, emptyRetry)
	data, err := json.Marshal(&sent)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal DAGRunStatus: %w", err)
	}
	return &coordinatorv1.DAGRunStatusProto{JsonData: string(data)}, nil
}

// ProtoToDAGRunStatus converts proto to ir.DAGRunStatus. It fails when
// p holds no status, so the result is never nil without an error, and when
// a node or a pending step retry of the status is empty.
func ProtoToDAGRunStatus(p *coordinatorv1.DAGRunStatusProto) (*ir.DAGRunStatus, error) {
	if p.GetJsonData() == "" {
		return nil, errors.New("DAGRunStatus is empty")
	}
	var s ir.DAGRunStatus
	if err := json.Unmarshal([]byte(p.JsonData), &s); err != nil {
		return nil, fmt.Errorf("failed to unmarshal DAGRunStatus: %w", err)
	}
	if i := slices.IndexFunc(s.Nodes, emptyNode); i >= 0 {
		return nil, fmt.Errorf("DAGRunStatus node %d is empty", i)
	}
	if i := slices.IndexFunc(s.PendingStepRetries, emptyRetry); i >= 0 {
		return nil, fmt.Errorf("DAGRunStatus pending step retry %d names no step", i)
	}
	return &s, nil
}

func emptyNode(node *ir.Node) bool { return node == nil }

func emptyRetry(retry ir.PendingStepRetry) bool { return retry.StepName == "" }

// without returns list without the entries that match. It does not change
// list, and a list that is not nil stays so.
func without[T any](list []T, match func(T) bool) []T {
	if !slices.ContainsFunc(list, match) {
		return list
	}
	return slices.DeleteFunc(slices.Clone(list), match)
}
