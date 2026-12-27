// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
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
	live    *agentcli.Live
	stepLog io.Writer
	masker  *masking.Masker
	// message is the latest message of the agent, held back until something
	// follows it: the last one is the reply, which goes to stdout alone.
	message *agentcli.Activity
	// exited ends the reading once the CLI has exited, and shown tells that it
	// ended.
	exited, shown chan struct{}
}

// newLiveView returns the live view of an attempt of cfg that writes to
// stepLog, or nil when its CLI writes no events or the step chooses the form
// of its stdout. It hides secrets, those of the attempt, and those of the run.
func newLiveView(ctx context.Context, cfg providerConfig, stepLog io.Writer, secrets []string) *liveView {
	if cfg.cli == nil || !cfg.cli.Live.Applies(cfg.flags) {
		return nil
	}
	return &liveView{
		live: cfg.cli.Live, stepLog: stepLog, masker: newStepMasker(ctx, append(runSecrets(ctx), secrets...)),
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
		activities := v.live.Activities()
		followLines(spool.Name(), v.exited, func(line []byte) bool {
			for _, activity := range activities(line) {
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

// show writes activity, after the message that waits. It hides secrets before
// it cuts or indents the text, since the step log finds only whole ones.
func (v *liveView) show(activity agentcli.Activity) {
	activity.Text = v.masker.MaskString(activity.Text)
	if activity.Kind == agentcli.ActivityReply && v.message != nil &&
		strings.TrimSpace(v.message.Text) == strings.TrimSpace(activity.Text) {
		v.message = nil
	}
	v.showMessage()
	switch activity.Kind {
	case agentcli.ActivityMessage:
		v.message = &activity
	case agentcli.ActivityCall:
		v.write(activity, strings.TrimSpace("["+activity.Tool+"] "+brief(activity.Text)))
	case agentcli.ActivityCallFailed:
		v.write(activity, strings.TrimSpace("["+activity.Tool+"] failed: "+brief(activity.Text)))
	case agentcli.ActivityNotice:
		v.write(activity, brief(activity.Text))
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
	if text := strings.TrimSpace(message.Text); text != "" {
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

// brief returns text on one line of at most maxActivityRunes characters.
func brief(text string) string {
	line := []rune(strings.Join(strings.Fields(text), " "))
	if len(line) <= maxActivityRunes {
		return string(line)
	}
	return string(line[:maxActivityRunes]) + "…"
}
