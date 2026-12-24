// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package convert provides conversion functions between execution types and proto messages.
package convert

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// DAGRunStatusToProto converts execution.DAGRunStatus to proto.
func DAGRunStatusToProto(s *ir.DAGRunStatus) (*coordinatorv1.DAGRunStatusProto, error) {
	if s == nil {
		return nil, nil
	}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal DAGRunStatus: %w", err)
	}
	return &coordinatorv1.DAGRunStatusProto{JsonData: string(data)}, nil
}

// ProtoToDAGRunStatus converts proto to execution.DAGRunStatus. It fails when
// p holds no status, so the result is never nil without an error.
func ProtoToDAGRunStatus(p *coordinatorv1.DAGRunStatusProto) (*ir.DAGRunStatus, error) {
	if p.GetJsonData() == "" {
		return nil, errors.New("DAGRunStatus is empty")
	}
	var s ir.DAGRunStatus
	if err := json.Unmarshal([]byte(p.JsonData), &s); err != nil {
		return nil, fmt.Errorf("failed to unmarshal DAGRunStatus: %w", err)
	}
	return &s, nil
}
