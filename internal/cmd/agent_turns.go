// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentturn"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// agentTurnsWait bounds how long the start of a service waits for another
// process to finish with the journal of the agent turns.
const agentTurnsWait = 10 * time.Second

// sweepAgentTurns removes the conversation files that turns whose process or
// host died left in the folders of the agent CLIs of this host. Each process
// that can run a turn calls it once, as it starts. It waits for up to wait
// while another process holds the journal.
func sweepAgentTurns(ctx *Context, wait time.Duration) {
	if err := agentturn.NewJournal(ctx.Config.Paths.HostDataDir()).Sweep(ctx, wait); err != nil {
		logger.Warn(ctx, "Files of ended agent turns stay", tag.Error(err))
	}
}
