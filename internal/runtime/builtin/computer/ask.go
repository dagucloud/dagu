// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"time"

	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentstep"
)

const askQuestionHeader = "Computer input"

// actPause is what an act carried out before its step paused to be let
// use the screen, so the act that resumes goes on from it.
type actPause struct {
	// Turns are the turns the act completed, which its recording keeps.
	Turns []recordedTurn `json:"turns,omitempty"`
	// Carried are the actions that ran, those of an unfinished replayed
	// turn included, which the model that goes on is told of, and Spent
	// how many of the act's actions are used.
	Carried []recordedAction `json:"carried,omitempty"`
	Spent   int              `json:"spent,omitempty"`
	// Unsettled names the element whose action the application did not
	// confirm; see run.unsettled.
	Unsettled string `json:"unsettled,omitempty"`
}

// handoff tells the model that goes on what the act carried out, and of
// an action that may have taken effect.
func (p actPause) handoff() string {
	const reason = "the step waited for a person to let it use the screen"
	note := replayHandoff(p.Carried, nil, reason)
	if p.Unsettled == "" {
		return note
	}
	if note == "" {
		note = "\nThe task was started before the step waited for a person to let it use the screen. Look at the screen and do only what is still needed; if the task is already done, finish without acting."
	}
	return note + " An action on " + p.Unsettled + " was sent and the application did not confirm it, so it may or may not have taken effect. " + repeatOnlyIfUndone
}

// screenQuestionHeader heads the question a step asks before it takes the
// screen, and screenAskTimeout bounds how long it waits for the answer.
const (
	screenQuestionHeader = "Use your screen"
	screenAskTimeout     = 24 * time.Hour
)

// waitForScreen records that the operation at index runs once a person
// lets the step use the screen, and puts the step into Waiting until they
// answer. The step holds neither the desktop nor its application
// meanwhile, and the desktop keeps its windows as they are.
func (r *run) waitForScreen(index int, kind string) error {
	generation := r.exec.GetAgentSession().Generation
	deadline := time.Now().Add(screenAskTimeout)
	record := computerhost.Record{
		Step:         r.step,
		RootDAGName:  r.root.Name,
		RootDAGRunID: r.root.ID,
		Generation:   generation,
		Deadline:     deadline,
		Cursor:       index,
		Outputs:      r.outputs,
		Screen:       true,
	}
	if r.paused != nil {
		act, err := json.Marshal(r.paused)
		if err != nil {
			return r.fail(context.Background(), index, kind, err)
		}
		record.Act = act
	}
	record.ReplayPending, record.ReplayUsed = r.cache.Held()
	if err := r.store.Save(record); err != nil {
		return r.fail(context.Background(), index, kind, err)
	}
	question := "This step needs the pointer and the keyboard"
	if app := r.homeApp(); app != "" {
		question += " to work in " + app
	}
	question += ". Let it use your screen now?"
	r.shutdown()

	r.timeline.Operation(agentstep.Report{Index: index, Kind: kind, Subject: question, Status: agentstep.StatusWaiting})
	r.exec.updateSession(func(s *ir.AgentSession) {
		s.State = ir.AgentSessionWaiting
		s.Usage = r.agentUsage()
		s.Interactions = append(s.Interactions, agentstep.ScreenInteraction(index, generation, ir.AgentPermissionComputerScreen, screenQuestionHeader, question, deadline))
	})
	r.exec.setNodeStatus(ir.NodeWaiting)
	return nil
}

// waitForInput records where to resume, frees the desktop for other steps,
// and puts the step into Waiting until a person answers. The desktop keeps
// its windows as they are.
func (r *run) waitForInput(_ context.Context, index int, spec askSpec) error {
	generation := r.exec.GetAgentSession().Generation
	deadline := time.Now().Add(spec.timeout())
	record := computerhost.Record{
		Step:         r.step,
		RootDAGName:  r.root.Name,
		RootDAGRunID: r.root.ID,
		Generation:   generation,
		Deadline:     deadline,
		Cursor:       index + 1,
		Outputs:      r.outputs,
		Granted:      r.granted,
	}
	record.ReplayPending, record.ReplayUsed = r.cache.Held()
	if err := r.store.Save(record); err != nil {
		return r.fail(context.Background(), index, opAsk, err)
	}
	r.shutdown()

	prompt := r.masker.MaskString(spec.Prompt)
	r.timeline.Operation(agentstep.Report{Index: index, Kind: opAsk, Subject: prompt, Status: agentstep.StatusWaiting})
	r.exec.updateSession(func(s *ir.AgentSession) {
		s.State = ir.AgentSessionWaiting
		s.Usage = r.agentUsage()
		s.Interactions = append(s.Interactions, agentstep.AskInteraction(index, generation, askQuestionHeader, prompt, deadline))
	})
	r.exec.setNodeStatus(ir.NodeWaiting)
	return nil
}

// errScreenDenied reports a person who did not let the step use the screen.
var errScreenDenied = errors.New("the step was not let use the screen")

// resume applies the answer to a paused step and returns the operation to
// run next: the one after an ask, or the one that asked to use the screen. An answer that cannot be read back or cleared for now stays
// pending, so a retry can still resume; one that can never be used is
// marked applied, so a retry starts the step over.
func (r *run) resume(session *ir.AgentSession, answer agentstep.AskAnswer) (int, error) {
	// The attempt used these tokens before it paused.
	r.usage = tokenUsage{Input: int(session.Usage.InputTokens), Output: int(session.Usage.OutputTokens)}
	record, err := r.store.Load(r.step, session.LastExpiry())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("read the paused step's record: %w", err)
	}
	resumable := err == nil && record.Generation == session.Generation
	if resumable {
		if err := r.store.Delete(record); err != nil {
			return 0, fmt.Errorf("clear the paused step's record: %w", err)
		}
	}
	r.exec.updateSession(func(s *ir.AgentSession) {
		agentstep.MarkApplied(s, answer.InteractionID)
		s.State = ir.AgentSessionRunning
		s.OwnerWorkerID = r.workerID
	})
	if !resumable {
		return 0, errors.New("the paused step can no longer be resumed; retry the step to start over")
	}
	if answer.Rejected {
		if record.Screen {
			return 0, errScreenDenied
		}
		return 0, agentstep.ErrAskRejected
	}
	if !record.Waiting(time.Now()) {
		return 0, errors.New("the answer arrived after ask.timeout; retry the step to start over")
	}
	// Leave to use the screen lasts for the attempt, across its pauses.
	r.granted = record.Screen || record.Granted
	if len(record.Act) > 0 {
		r.resumed, r.resumedAt = &actPause{}, record.Cursor
		if err := json.Unmarshal(record.Act, r.resumed); err != nil {
			return 0, fmt.Errorf("read what the paused act carried out: %w", err)
		}
	}
	for index, value := range agentstep.AnsweredAsks(session) {
		if index < len(r.cfg.Do) && r.cfg.Do[index].Ask != nil {
			name := r.cfg.Do[index].Ask.As
			r.variables[name] = value
			r.answers[name] = value
		}
	}
	r.refreshMasker()
	maps.Copy(r.outputs, record.Outputs)
	r.cache.Hold(record.ReplayPending, record.ReplayUsed)
	return record.Cursor, nil
}

// refreshMasker rebuilds the masker so answers given through ask
// operations are hidden like secrets.
func (r *run) refreshMasker() {
	masker := agentstep.NewMasker(r.secrets, r.answers)
	r.masker = masker
	r.timeline.Masker = masker
}
