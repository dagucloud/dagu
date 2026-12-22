// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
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
