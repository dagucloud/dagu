// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

// TestDoorOrders stops a run while its process parks it, in every order of
// their storage operations and with a crash of either at every point. After a
// crash of its process, two others repair the run at once. A stop that was
// saved must end the run and have one answer, whatever happened. If its sender
// crashed or the lock is stuck, the next change of the run may have to do it.
func TestDoorOrders(t *testing.T) {
	t.Parallel()
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithQuiet()))

	for _, parked := range []ir.Status{ir.Waiting, ir.Failed} {
		for _, lockFails := range []bool{false, true} {
			name := parked.String()
			if lockFails {
				name += "/WithoutLock"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				everyOrder(func(choose func(int) int) {
					s := &sharedRun{lockFails: lockFails, crashes: 1}
					s.status = ir.DAGRunStatus{
						Name: "dag", DAGRunID: "run", AttemptID: "attempt", Status: ir.Running, AutoRetryLimit: 1,
						Nodes: []*ir.Node{{Step: ir.Step{Name: "step"}, Status: ir.NodeRunning}},
					}
					cmd, err := dagrun.NewStopCommand(time.Now())
					require.NoError(t, err)

					var submitErr error
					submitter := s.start(func(p *party) {
						_, submitErr = p.repository().SubmitCommand(ctx, p.attempt(), cmd, noRing)
					})
					owner := s.start(func(p *party) { runAndPark(ctx, p, parked) })
					repair := func(p *party) {
						_, _, _ = runtime.RepairStaleLocalRun(ctx, p.attempt(), nil)
					}
					s.afterCrash = map[*party]func(*party){owner: repair}
					s.finish(choose)

					saved := len(s.log) > 0 || len(s.status.Answers) > 0
					require.True(t, saved || submitter.crashed, "the stop was lost")
					if lockFails || submitter.crashed {
						// Once the lock is free again, the next repair or change of
						// the run finds a stop that the park missed.
						s.lockFails = false
						s.next(repair)
						s.next(func(p *party) { queueAgain(ctx, p) })
					}
					if !submitter.crashed {
						require.NoError(t, submitErr)
					}
					if !saved {
						return
					}
					require.Equal(t, ir.Aborted, s.status.Status)
					require.Equal(t, []ir.CommandAnswer{{ID: cmd.ID, Verdict: ir.CommandApplied}}, s.status.Answers)
				})
			})
		}
	}
}

// TestRerunOrders sends a rerun to a run whose process looks at its log once and
// then parks the run, in every order of their storage operations and with a
// crash of either at every point. The step runs again at most once, and only
// with a saved answer. The sender knows that answer, unless it gave up waiting:
// the command is then answered, or still in the log for the next look.
func TestRerunOrders(t *testing.T) {
	t.Parallel()
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithQuiet()))
	// The sender asks once and does not wait for another look.
	impatient, cancel := context.WithCancel(ctx)
	cancel()

	for parked, reason := range map[ir.Status]string{
		ir.Failed:  dagrun.RefusedEnded,
		ir.Waiting: dagrun.RefusedWaiting,
		ir.Aborted: dagrun.RefusedStopping,
	} {
		t.Run(parked.String(), func(t *testing.T) {
			t.Parallel()
			everyOrder(func(choose func(int) int) {
				s := &sharedRun{crashes: 1}
				s.status = ir.DAGRunStatus{Name: "dag", DAGRunID: "run", AttemptID: "attempt", Status: ir.Running}
				cmd, err := dagrun.NewRerunCommand(dagrun.Target{Step: "step", Failure: "attempt.1"}, dagrun.RerunOptions{}, "", time.Now())
				require.NoError(t, err)

				var answer ir.CommandAnswer
				var submitErr error
				reruns := 0
				submitter := s.start(func(p *party) {
					answer, submitErr = p.repository().SubmitStepCommand(impatient, p.attempt(), cmd, noRing)
				})
				owner := s.start(func(p *party) {
					reruns += answerReruns(ctx, p)
					runAndPark(ctx, p, parked)
				})
				s.afterCrash = map[*party]func(*party){owner: func(p *party) {
					_, _, _ = runtime.RepairStaleLocalRun(ctx, p.attempt(), nil)
				}}
				s.finish(choose)

				saved := s.status.Answers
				require.Equal(t, reruns, len(slices.DeleteFunc(slices.Clone(saved), func(a ir.CommandAnswer) bool {
					return a.Verdict != ir.CommandApplied
				})))
				require.LessOrEqual(t, len(saved), 1)
				if submitter.crashed {
					return
				}
				if submitErr != nil {
					require.ErrorIs(t, submitErr, dagrun.ErrCommandPending)
					require.True(t, len(saved)+len(s.log) > 0, "the command was lost")
					return
				}
				if len(saved) > 0 {
					require.Equal(t, saved[0], answer)
				}
				if answer.Verdict == ir.CommandRefused {
					require.Contains(t, []string{reason, dagrun.RefusedEnded}, answer.Reason)
				}
			})
		})
	}
}

// answerReruns does what the process of a running run does when the bell rings,
// and returns how many steps it runs again.
func answerReruns(ctx context.Context, p *party) (reruns int) {
	attempt, err := persis.NewRunStateStore(p.repository(), p.attempt()).BeginAttempt(ctx, runstate.BeginAttemptRequest{RunID: "run"})
	if err != nil {
		return 0
	}
	_, commands, _ := attempt.Commands(ctx)
	for _, cmd := range commands {
		status := p.run.status
		status.Answers = dagrun.AddAnswer(status.Answers, ir.CommandAnswer{ID: cmd.ID, Verdict: ir.CommandApplied})
		if attempt.RecordStatus(ctx, status) == nil {
			reruns++
		}
	}
	_ = attempt.RemoveCommands(ctx, commands)
	return reruns
}

// runAndPark does what the process of a run does with its storage once its last
// step has ended, when a stop comes too late for its steps.
func runAndPark(ctx context.Context, p *party, last ir.Status) {
	store := persis.NewRunStateStore(p.repository(), p.attempt())
	attempt, err := store.BeginAttempt(ctx, runstate.BeginAttemptRequest{RunID: "run"})
	if err != nil {
		return
	}
	status := p.run.status
	status.Status = last
	_ = attempt.RecordStatus(ctx, status)
}

// queueAgain queues the run if it is still parked, as an approval and an
// automatic retry do.
func queueAgain(ctx context.Context, p *party) {
	status := p.run.status
	if !dagrun.StopEndsParked(&status) {
		return
	}
	_, _, _ = p.repository().CompareAndSwapLatestAttemptStatus(ctx, status.DAGRun(), status.AttemptID, status.Status,
		func(latest *ir.DAGRunStatus) error {
			latest.Status = ir.Queued
			return nil
		}, persis.DAGRunCompareAndSwapOptions{})
}

// everyOrder calls run with a function that picks one of n next steps, once
// for each sequence of picks.
func everyOrder(run func(choose func(n int) int)) {
	type pick struct{ index, of int }
	var picks []pick
	for {
		made := 0
		run(func(n int) int {
			if made == len(picks) {
				picks = append(picks, pick{of: n})
			}
			made++
			return picks[made-1].index
		})
		for len(picks) > 0 && picks[len(picks)-1].index == picks[len(picks)-1].of-1 {
			picks = picks[:len(picks)-1]
		}
		if len(picks) == 0 {
			return
		}
		picks[len(picks)-1].index++
	}
}

var errCrashed = errors.New("the process crashed")

// sharedRun is the storage of one run. Parties take turns on it: each waits
// before its next storage operation until it is picked.
type sharedRun struct {
	status     ir.DAGRunStatus
	log        []dagrun.Command
	holder     *party
	lockFails  bool
	crashes    int
	parties    []*party
	afterCrash map[*party]func(*party)
}

// party is a process that works on the run.
type party struct {
	run *sharedRun
	// waits receives whether the party has another operation, and turn lets it
	// go on.
	waits chan bool
	turn  chan struct{}

	wantsLock, crashed, done bool
}

func (s *sharedRun) start(work func(*party)) *party {
	p := &party{run: s, waits: make(chan bool), turn: make(chan struct{})}
	s.parties = append(s.parties, p)
	go func() {
		work(p)
		p.waits <- false
	}()
	p.done = !<-p.waits
	return p
}

func (p *party) resume() {
	p.turn <- struct{}{}
	p.done = !<-p.waits
}

// finish lets the parties take turns until all are done.
func (s *sharedRun) finish(choose func(int) int) {
	for {
		var ready []*party
		for _, p := range s.parties {
			blocked := p.wantsLock && s.holder != nil && !s.holder.crashed
			if !p.done && !blocked {
				ready = append(ready, p)
			}
		}
		if len(ready) == 0 {
			return
		}
		choices := len(ready) * (1 + min(s.crashes, 1))
		pick := choose(choices)
		p := ready[pick%len(ready)]
		if pick < len(ready) {
			p.resume()
			continue
		}
		s.crashes--
		p.crashed = true
		p.resume()
		if follow := s.afterCrash[p]; follow != nil {
			s.start(follow)
			s.start(follow)
		}
	}
}

// next runs work alone.
func (s *sharedRun) next(work func(*party)) {
	s.crashes = 0
	s.start(work)
	s.finish(func(int) int { return 0 })
}

// operate waits for the turn of the party, and reports false once it crashed:
// the code goes on, but nothing it does has an effect.
func (p *party) operate() bool {
	if p.crashed {
		return false
	}
	p.waits <- true
	<-p.turn
	return !p.crashed
}

func (p *party) attempt() dagrun.Attempt {
	return partyAttempt{Attempt: dagrun.NewNoopAttempt("attempt", nil), party: p}
}

func (p *party) repository() *persis.DAGRunRepository {
	return persis.NewDAGRunRepository(partyStore{party: p}, nil, persis.DAGRunRepositoryOptions{})
}

type partyAttempt struct {
	dagrun.Attempt
	party *party
}

func (a partyAttempt) ReadStatus(ctx context.Context) (*ir.DAGRunStatus, error) {
	return a.ReadStatusUncached(ctx)
}

func (a partyAttempt) ReadStatusUncached(context.Context) (*ir.DAGRunStatus, error) {
	if !a.party.operate() {
		return nil, errCrashed
	}
	status := a.party.run.status
	return &status, nil
}

func (a partyAttempt) Write(_ context.Context, status ir.DAGRunStatus) error {
	if !a.party.operate() {
		return errCrashed
	}
	a.party.run.status = status
	return nil
}

func (a partyAttempt) IsAborting(context.Context) (bool, error) { return false, nil }

func (a partyAttempt) ControlLog() dagrun.ControlLog { return partyLog(a) }

type partyLog partyAttempt

func (l partyLog) Lock(context.Context) (func() error, error) {
	p, s := l.party, l.party.run
	if s.lockFails {
		return nil, errors.New("the lock is stuck")
	}
	p.wantsLock = true
	defer func() { p.wantsLock = false }()
	if !p.operate() {
		return nil, errCrashed
	}
	s.holder = p
	return func() error {
		if !p.crashed {
			s.holder = nil
		}
		return nil
	}, nil
}

func (l partyLog) AwaitUnlock(context.Context) error {
	if l.party.run.lockFails {
		return errors.New("the lock is stuck")
	}
	l.party.wantsLock = true
	defer func() { l.party.wantsLock = false }()
	if !l.party.operate() {
		return errCrashed
	}
	return nil
}

func (l partyLog) Append(cmd dagrun.Command) error {
	if !l.party.operate() {
		return errCrashed
	}
	l.party.run.log = append(l.party.run.log, cmd)
	return nil
}

func (l partyLog) Commands() ([]dagrun.Command, error) {
	if !l.party.operate() {
		return nil, errCrashed
	}
	return slices.Clone(l.party.run.log), nil
}

func (l partyLog) Remove(commands []dagrun.Command) error {
	if len(commands) == 0 {
		return nil
	}
	if !l.party.operate() {
		return errCrashed
	}
	l.party.run.log = slices.DeleteFunc(l.party.run.log, func(cmd dagrun.Command) bool {
		return slices.ContainsFunc(commands, func(done dagrun.Command) bool { return done.ID == cmd.ID })
	})
	return nil
}

// partyStore changes the run in one operation, as a store does under the lock
// of the DAG.
type partyStore struct {
	testutil.DAGRunStoreStub
	party *party
}

func (s partyStore) CompareAndSwapLatestAttemptStatus(
	_ context.Context, req persis.DAGRunCompareAndSwapStatusRequest,
) (*ir.DAGRunStatus, bool, error) {
	if !s.party.operate() {
		return nil, false, errCrashed
	}
	run := s.party.run
	status := run.status
	if status.Status != req.ExpectedStatus {
		return &status, false, nil
	}
	answered := len(run.log) > 0 && req.Answer(&status, run.log)
	if !answered {
		if err := req.Mutate(&status); err != nil {
			return nil, false, err
		}
	}
	run.status, run.log = status, nil
	return &status, !answered, nil
}
