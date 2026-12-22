// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/agentturn"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// sweepAgentTurns removes the conversation files that turns whose process or
// host died left in the folders of the agent CLIs of this host. Each process
// that can run a turn calls it once, as it starts.
func sweepAgentTurns(ctx context.Context, dataDir string) {
	if err := agentturn.NewJournal(dataDir).Sweep(ctx); err != nil {
		logger.Warn(ctx, "Files of ended agent turns stay", tag.Error(err))
	}
}
