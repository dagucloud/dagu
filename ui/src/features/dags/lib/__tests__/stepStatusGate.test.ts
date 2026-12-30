// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  components,
  NodeStatus,
  NodeStatusLabel,
  Status,
} from '@/api/v1/schema';
import {
  canChangeStepStatus,
  canRetryStep,
  stepHoldAction,
} from '../stepStatusGate';

type Node = components['schemas']['Node'];

function node(status: NodeStatus, humanTask = false): Node {
  return {
    step: { name: 'build', ...(humanTask ? { humanTask: {} } : {}) },
    status,
    statusLabel: NodeStatusLabel.succeeded,
    startedAt: '',
    finishedAt: '',
    retryCount: 0,
    doneCount: 1,
  } as Node;
}

const plain = node(NodeStatus.Success);
const humanTask = node(NodeStatus.Success, true);

// parity:crit-history-status-update-gate
describe('canChangeStepStatus', () => {
  it.each<[string, Status | null, Node, boolean, boolean]>([
    ['finished run', Status.Success, plain, true, true],
    ['failed run', Status.Failed, plain, true, true],
    ['aborted run', Status.Aborted, plain, true, true],
    ['partially succeeded run', Status.PartialSuccess, plain, true, true],
    ['rejected run', Status.Rejected, plain, true, true],
    ['run not started', Status.NotStarted, plain, true, false],
    ['running run', Status.Running, plain, true, false],
    ['queued run', Status.Queued, plain, true, false],
    ['waiting run', Status.Waiting, plain, true, false],
    ['human task step', Status.Success, humanTask, true, false],
    ['no runDags permission', Status.Success, plain, false, false],
    ['no run', null, plain, true, false],
  ])('%s', (_, status, n, runDags, ok) => {
    const gate = canChangeStepStatus(status === null ? null : { status }, n, {
      runDags,
    });
    expect(gate.ok).toBe(ok);
    if (ok) {
      expect(gate.reason).toBeUndefined();
    } else {
      expect(gate.reason).toEqual(expect.any(String));
    }
  });

  it('allows a failed step of a running run unless the server tells why not', () => {
    const run = { status: Status.Running };
    const failed = { ...node(NodeStatus.Failed), failureId: 'attempt.1' };
    const retryRefusal = 'Later step "report" already used this result.';

    expect(canChangeStepStatus(run, failed, { runDags: true })).toEqual({
      ok: true,
    });
    expect(
      canChangeStepStatus(run, { ...failed, retryRefusal }, { runDags: true })
    ).toEqual({ ok: false, reason: retryRefusal });
    const router = { ...failed.step, router: { value: 'x', routes: [] } };
    expect(
      canChangeStepStatus(run, { ...failed, step: router }, { runDags: true })
        .reason
    ).toContain('This router failed to choose its next steps');
  });

  // parity:chg-history-status-gate
  // The classic History tab, since removed, blocked only Running and
  // NotStarted runs, and it did not check human task steps. The shared gate
  // drops that looser rule: these cases were allowed there and are blocked now.
  it.each<[string, Status, Node]>([
    ['queued run', Status.Queued, plain],
    ['waiting run', Status.Waiting, plain],
    ['human task step', Status.Success, humanTask],
  ])('blocks the %s that the History rule allowed', (_, status, n) => {
    const historyRule = (s: Status) =>
      !(s === Status.Running || s === Status.NotStarted);
    expect(historyRule(status)).toBe(true);
    expect(canChangeStepStatus({ status }, n, { runDags: true }).ok).toBe(
      false
    );
  });

  it.each([Status.Running, Status.NotStarted])(
    'blocks %s in both rules',
    (status) => {
      expect(canChangeStepStatus({ status }, plain, { runDags: true }).ok).toBe(
        false
      );
    }
  );
});

// parity:run-step-retry
describe('canRetryStep', () => {
  it.each<[string, Status | null, Node, boolean, boolean, boolean, boolean]>([
    // name, run status, node, runDags, rootRunning, ok, disabled
    ['finished run', Status.Success, plain, true, false, true, false],
    [
      'failed step',
      Status.Failed,
      node(NodeStatus.Failed),
      true,
      false,
      true,
      false,
    ],
    ['aborted run', Status.Aborted, plain, true, false, true, false],
    ['run not started', Status.NotStarted, plain, true, false, true, false],
    ['running run', Status.Running, plain, true, false, true, true],
    ['root run running', Status.Success, plain, true, true, true, true],
    ['waiting run', Status.Waiting, plain, true, false, false, true],
    ['queued run', Status.Queued, plain, true, false, false, true],
    ['human task step', Status.Success, humanTask, true, false, false, true],
    [
      'waiting step',
      Status.Failed,
      node(NodeStatus.Waiting),
      true,
      false,
      false,
      true,
    ],
    [
      'rejected step',
      Status.Rejected,
      node(NodeStatus.Rejected),
      true,
      false,
      false,
      true,
    ],
    ['no runDags permission', Status.Success, plain, false, false, false, true],
    ['no run', null, plain, true, false, false, true],
  ])('%s', (_, status, n, runDags, rootRunning, ok, disabled) => {
    const gate = canRetryStep(status === null ? null : { status }, n, {
      runDags,
      rootRunning,
    });
    expect(gate.ok).toBe(ok);
    expect(gate.disabled).toBe(disabled);
    if (disabled) {
      expect(gate.reason).toEqual(expect.any(String));
    } else {
      expect(gate.reason).toBeUndefined();
    }
  });

  it.each([
    ['root run', { status: Status.Running }, false],
    ['running child run', { status: Status.Running }, true],
    ['ended child run', { status: Status.Failed }, true],
  ])(
    'retries a failed step of a %s unless the server tells why not',
    (_, run, rootRunning) => {
      const p = { runDags: true, rootRunning };
      const failed = { ...node(NodeStatus.Failed), failureId: 'attempt.1' };
      const retryRefusal = 'Later step "report" already used this result.';

      expect(canRetryStep(run, failed, p)).toEqual({
        ok: true,
        disabled: false,
      });
      expect(canRetryStep(run, { ...failed, retryRefusal }, p)).toEqual({
        ok: true,
        disabled: true,
        reason: retryRefusal,
      });
      expect(
        canRetryStep({ ...run, retryDisabled: true }, failed, p).disabled
      ).toBe(true);
    }
  );

  // The dialog tells that the later steps run again before it retries.
  it('retries a used result that includeDownstream runs again', () => {
    const failed = {
      ...node(NodeStatus.Failed),
      failureId: 'attempt.1',
      retryRefusal:
        'Later step "report" already used this result. Retry with the downstream steps to run them again too.',
      retryNeedsDownstream: true,
    };

    expect(
      canRetryStep({ status: Status.PartialSuccess }, failed, {
        runDags: true,
        rootRunning: true,
      })
    ).toEqual({ ok: true, disabled: false, needsDownstream: true });
  });

  it('disables the step retry of a running run on an older server', () => {
    const gate = canRetryStep(
      { status: Status.Running },
      node(NodeStatus.Failed),
      { runDags: true, rootRunning: false }
    );
    expect(gate.disabled).toBe(true);
    expect(gate.reason).toContain('older version');
  });

  it('disables the step retry of a run that cannot be retried', () => {
    const gate = canRetryStep(
      { status: Status.Failed, retryDisabled: true },
      plain,
      { runDags: true, rootRunning: false }
    );
    expect(gate.disabled).toBe(true);
    expect(gate.reason).toContain('cannot be retried');
  });
});

describe('stepHoldAction', () => {
  const hold = { by: 'alice', at: '2026-01-01T00:00:00Z' };
  const next = node(NodeStatus.NotStarted);
  const of = (
    n: Node,
    run: Partial<components['schemas']['DAGRunDetails']> = {},
    runDags = true
  ) =>
    stepHoldAction({ status: Status.Running, nodes: [n], ...run }, n, {
      runDags,
    });

  it('holds a step that has not started and releases a held one', () => {
    expect(of(next)).toBe('hold');
    expect(of(next, { status: Status.Waiting })).toBe('hold');
    expect(of({ ...next, hold })).toBe('release');
    expect(of({ ...node(NodeStatus.OnHold), hold })).toBe('release');
    const ofChild = { rootDAGRunId: 'root', dagRunId: 'child' };
    expect(of(next, { workerId: 'worker-1', ...ofChild })).toBe('hold');
  });

  it('offers nothing where the server refuses', () => {
    expect(of(node(NodeStatus.Running))).toBeUndefined();
    expect(of(node(NodeStatus.Waiting))).toBeUndefined();
    expect(of(next, { status: Status.Success })).toBeUndefined();
    expect(of(next, { nodes: [] })).toBeUndefined();
    const agent = { ...next, step: { name: '__agent__' } };
    expect(of(next, { nodes: [agent, next] })).toBeUndefined();
    expect(of(next, {}, false)).toBeUndefined();
  });
});
