// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
)

// maxActivityRunes is the most characters of a call or a failure that a line
// of the step log shows.
const maxActivityRunes = 300

// liveView writes what the agent of an attempt says and does to the step log
// while its CLI runs (Spec 067, "Live progress"):
//
//	CLI ─ events ─▶ stdout spool ─┬─ follow, while the CLI runs ─▶ step log
//	                              └─ reply, once it exited ─▶ stdout of the step
//
// A nil liveView is that of an attempt whose CLI writes no events: it shows
// nothing, and its stdout stays as it is.
type liveView struct {
	// live makes a CLI of harness.run write its events, and turns them back
	// into its reply. It is nil in agent.run, whose driver does both.
	live *agentcli.Live
	// activities reads the events of the attempt.
	activities func(line []byte) []agentcli.Activity
	stepLog    io.Writer
	masker     *masking.Masker
	// message is the latest message of the agent, held back until something
	// follows it: the last one is the reply, which goes to stdout alone.
	message *agentcli.Activity
	// exited ends the reading once the CLI has exited, and shown tells that it
	// ended.
	exited, shown chan struct{}
}

// newLiveView returns the live view of a harness.run attempt of cfg that
// writes to stepLog through masker, or nil when its CLI writes no events or
// the step chooses the form of its stdout.
func newLiveView(cfg providerConfig, stepLog io.Writer, masker *masking.Masker) *liveView {
	if cfg.cli == nil || !cfg.cli.Live.Applies(cfg.flags) {
		return nil
	}
	return &liveView{
		live: cfg.cli.Live, activities: cfg.cli.Live.Activities(), stepLog: stepLog, masker: masker,
		exited: make(chan struct{}), shown: make(chan struct{}),
	}
}

// newAgentLiveView returns the live view of at, an agent.run attempt of
// driver, or nil when driver reads no activities. The driver itself asks its
// CLI for the events, so no option of the step decides whether there is a view.
func newAgentLiveView(driver *agentcli.Driver, at *agentAttempt) *liveView {
	if driver == nil || driver.Activities == nil {
		return nil
	}
	return &liveView{
		activities: driver.Activities(), stepLog: at.stepLog, masker: at.masker,
		exited: make(chan struct{}), shown: make(chan struct{}),
	}
}

// args returns the arguments that make the CLI write its events.
func (v *liveView) args() []string {
	if v == nil {
		return nil
	}
	return v.live.Args
}

// follow starts to show what the CLI, which has started, writes to spool.
// The caller calls end once the CLI exited.
func (v *liveView) follow(spool *os.File) {
	if v == nil {
		return
	}
	go func() {
		defer close(v.shown)
		followLines(spool.Name(), v.exited, func(line []byte) bool {
			for _, activity := range v.activities(line) {
				v.show(activity)
			}
			return true
		})
		// The CLI ended without a reply.
		v.showMessage()
	}()
}

// end shows the rest of what the CLI wrote before it exited.
func (v *liveView) end() {
	if v == nil {
		return
	}
	close(v.exited)
	<-v.shown
}

// reply returns the stdout of the step for spool, that of the CLI: what the
// CLI writes when it writes no events. It replaces spool, which stays when
// reply fails.
func (v *liveView) reply(spool *os.File) (*os.File, error) {
	if v == nil {
		return spool, nil
	}
	text, err := newStdoutSpool()
	if err != nil {
		return spool, fmt.Errorf("harness: failed to create stdout spool: %w", err)
	}
	// The CLI wrote through the same file offset.
	if _, err = spool.Seek(0, io.SeekStart); err == nil {
		err = v.live.Text(spool, text)
	}
	if err != nil {
		_ = cleanupStdoutSpool(text)
		return spool, fmt.Errorf("harness: failed to read the events of the CLI: %w", err)
	}
	_ = cleanupStdoutSpool(spool)
	return text, nil
}

// show writes activity, after the message that waits.
func (v *liveView) show(activity agentcli.Activity) {
	if activity.Kind == agentcli.ActivityReply && v.message != nil &&
		strings.TrimSpace(v.message.Text) == strings.TrimSpace(activity.Text) {
		v.message = nil
	}
	v.showMessage()
	switch activity.Kind {
	case agentcli.ActivityMessage:
		v.message = &activity
	case agentcli.ActivityCall:
		v.write(activity, strings.TrimSpace("["+activity.Tool+"] "+v.brief(activity.Text)))
	case agentcli.ActivityCallFailed:
		failure := "[" + activity.Tool + "] failed"
		// codex gives no reason for a command that it refused.
		if reason := v.brief(activity.Text); reason != "" {
			failure += ": " + reason
		}
		v.write(activity, failure)
	case agentcli.ActivityNotice:
		v.write(activity, v.brief(activity.Text))
	case agentcli.ActivityReply:
	}
}

// showMessage writes the message that waits, if any.
func (v *liveView) showMessage() {
	if v.message == nil {
		return
	}
	message := *v.message
	v.message = nil
	if text := strings.TrimSpace(v.masked(message.Text)); text != "" {
		v.write(message, text)
	}
}

// write writes text, of activity, in one write, so that no other line comes
// between its lines. The lines of a subagent are indented.
func (v *liveView) write(activity agentcli.Activity, text string) {
	if activity.Nested {
		text = "  " + strings.ReplaceAll(text, "\n", "\n  ")
	}
	_, _ = io.WriteString(v.stepLog, text+"\n")
}

// masked returns text as a step log masks it: without the secrets that the
// masker knows, and without the tokens that only their format tells. It runs
// right before a text is cut or indented, since the step log finds only whole
// ones, and another step can fetch a secret while a message waits.
func (v *liveView) masked(text string) string {
	var out strings.Builder
	log := masking.NewLogMaskingWriter(&out, v.masker)
	_, _ = io.WriteString(log, text)
	_ = log.Flush()
	return out.String()
}

// brief returns text, masked, on one line of at most maxActivityRunes
// characters.
func (v *liveView) brief(text string) string {
	line := []rune(strings.Join(strings.Fields(v.masked(text)), " "))
	if len(line) <= maxActivityRunes {
		return string(line)
	}
	return string(line[:maxActivityRunes]) + "…"
}
