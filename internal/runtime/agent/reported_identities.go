// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// reportedIdentities is the identity source of a run whose status goes to the
// coordinator, which mints a token only for a step that the run's latest
// status shows at the requested retry and not ended (Spec 116 "Tokens on
// Workers"). A request for a step goes out once report has made sure of that.
type reportedIdentities struct {
	identity.Source
	report func(ctx context.Context, step string, retry int) error
}

func (s reportedIdentities) Token(ctx context.Context, req identity.TokenRequest) (*identity.Token, error) {
	if req.Step != "" {
		if err := s.report(ctx, req.Step, req.StepRetry); err != nil {
			return nil, fmt.Errorf("report the status of the run before its identity token: %w", err)
		}
	}
	return s.Source.Token(ctx, req)
}

// reportForSecrets pushes the first status of a child run in the process of its
// parent when a secret of it can use an identity. No dispatch told the
// coordinator of the run, and it mints a token for a secret only once it holds
// a status of the run. A failed push fails that request, not the run.
func (a *Agent) reportForSecrets(ctx context.Context) {
	if a.statusPusher == nil || a.attemptID == "" || len(a.dag.Secrets) == 0 || len(a.dag.SecretIdentities()) == 0 {
		return
	}
	_ = a.pushStatus(ctx, ir.DAGRunStatus{
		Name: a.dag.Name, DAGRunID: a.dagRunID, AttemptID: a.attemptID, WorkerID: a.workerID,
		Root: a.rootDAGRun, Parent: a.parentDAGRun, TriggerType: a.triggerType, Status: ir.NotStarted,
	})
}
