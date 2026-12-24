// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  components,
  NodeStatus,
  NodeStatusLabel,
  Status,
} from '@/api/v1/schema';
import { canChangeStepStatus, canRetryStep } from '../stepStatusGate';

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

  it('retries a failed child step through its running or finished parallel call when server advertises failureId', () => {
    const run = {
      dagRunId: 'child',
      attemptId: 'old',
      status: Status.Failed,
      rootDAGRunId: 'run',
    };
    const root = (status: NodeStatus) =>
      ({
        dagRunId: 'run',
        attemptId: 'a',
        status: Status.Running,
        nodes: [
          {
            status,
            step: { name: 'fan', call: 'child', parallel: {} },
            subRuns: [{ dagRunId: 'child' }],
          },
        ],
      }) as components['schemas']['DAGRunDetails'];
    const p = { runDags: true, rootRunning: true };
    const failed = { ...node(NodeStatus.Failed), failureId: 'old' };
    for (const parentStatus of [
      NodeStatus.Running,
      NodeStatus.Failed,
      NodeStatus.PartialSuccess,
    ]) {
      expect(
        canRetryStep(run, failed, { ...p, root: root(parentStatus) })
      ).toEqual({
        ok: true,
        disabled: false,
        parallelChild: { rootAttemptId: 'a', parentStep: 'fan' },
      });
    }
    for (const parentStatus of [
      NodeStatus.Aborted,
      NodeStatus.Success,
      NodeStatus.Skipped,
    ]) {
      expect(
        canRetryStep(run, failed, { ...p, root: root(parentStatus) }).disabled
      ).toBe(true);
    }
    expect(
      canRetryStep(run, node(NodeStatus.Failed), {
        ...p,
        root: root(NodeStatus.Failed),
      }).disabled
    ).toBe(true);
    expect(
      canRetryStep(run, node(NodeStatus.Failed), {
        ...p,
        root: root(NodeStatus.Running),
      }).disabled
    ).toBe(true);
  });

  it('requires an attempt and a current offer for a running root', () => {
    const run = { status: Status.Running, attemptId: 'first' };
    const failed = { ...node(NodeStatus.Failed), failureId: 'one' };
    const p = { runDags: true, rootRunning: false };
    expect(canRetryStep(run, failed, p).disabled).toBe(false);
    expect(
      canRetryStep(run, { ...failed, failureId: undefined }, p).disabled
    ).toBe(true);
    expect(
      canRetryStep(run, failed, { ...p, rootRunning: true }).disabled
    ).toBe(true);
    expect(
      canRetryStep({ ...run, retryDisabled: true }, failed, p).disabled
    ).toBe(true);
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

  it('gives the root run reason the step table shows', () => {
    expect(
      canRetryStep({ status: Status.Success }, plain, {
        runDags: true,
        rootRunning: true,
      }).reason
    ).toBe('Retry unavailable while the root DAG run is running.');
  });

  it('names the blocking downstream step when a finished parallel call was consumed', () => {
    const child = {
      dagRunId: 'child-eth',
      attemptId: 'att-1',
      status: Status.Failed,
      finishedAt: '2026-01-01T00:00:02Z',
      rootDAGRunId: 'root-1',
      parentDAGRunId: 'root-1',
    };
    const failedNoOffer = node(NodeStatus.Failed);
    const makeRoot = (extraNodes: Node[], parentStatus = NodeStatus.Failed) =>
      ({
        dagRunId: 'root-1',
        attemptId: 'root-att-1',
        status: Status.Running,
        nodes: [
          {
            status: parentStatus,
            step: { name: 'fanout', call: 'child', parallel: {} },
            subRuns: [{ dagRunId: 'child-eth' }],
            startedAt: '2026-01-01T00:00:00Z',
            finishedAt: '2026-01-01T00:00:02Z',
            doneCount: 1,
          } as Node,
          {
            status: NodeStatus.Running,
            step: { name: 'hold' },
            startedAt: '2026-01-01T00:00:00Z',
            finishedAt: '',
            doneCount: 0,
          } as Node,
          ...extraNodes,
        ],
      }) as components['schemas']['DAGRunDetails'];

    const direct = canRetryStep(child, failedNoOffer, {
      runDags: true,
      rootRunning: true,
      root: makeRoot(
        [
          {
            status: NodeStatus.Success,
            step: { name: 'report', depends: ['fanout'] },
            startedAt: '2026-01-01T00:00:03Z',
            finishedAt: '2026-01-01T00:00:04Z',
            doneCount: 1,
          } as Node,
        ],
        NodeStatus.PartialSuccess
      ),
    });
    expect(direct.disabled).toBe(true);
    expect(direct.reason).toBe(
      'Step "report" already used the result of "fanout"; retry after the root DAG run finishes.'
    );

    const indirect = canRetryStep(child, failedNoOffer, {
      runDags: true,
      rootRunning: true,
      root: makeRoot([
        {
          status: NodeStatus.Aborted,
          error: 'upstream failed',
          step: { name: 'mid', depends: ['fanout'] },
          startedAt: '',
          finishedAt: '',
          doneCount: 0,
        } as Node,
        {
          status: NodeStatus.Running,
          step: { name: 'summary', depends: ['mid'] },
          startedAt: '2026-01-01T00:00:03Z',
          finishedAt: '',
          doneCount: 0,
        } as Node,
      ]),
    });
    expect(indirect.disabled).toBe(true);
    expect(indirect.reason).toContain('"summary"');
    expect(indirect.reason).toContain('"fanout"');

    const inferred = canRetryStep(child, failedNoOffer, {
      runDags: true,
      rootRunning: true,
      root: makeRoot([
        {
          status: NodeStatus.Running,
          step: { name: 'aggregate', inferredDepends: ['fanout'] },
          startedAt: '2026-01-01T00:00:03Z',
          finishedAt: '',
          doneCount: 0,
        } as Node,
      ]),
    });
    expect(inferred.disabled).toBe(true);
    expect(inferred.reason).toContain('"aggregate"');
    expect(inferred.reason).toContain('"fanout"');
  });

  it('does not misreport other missing-failureId cases as consumed', () => {
    const generic = 'Retry unavailable while the root DAG run is running.';
    const baseChild = {
      dagRunId: 'child-eth',
      attemptId: 'att-1',
      status: Status.Failed,
      finishedAt: '2026-01-01T00:00:02Z',
      rootDAGRunId: 'root-1',
      parentDAGRunId: 'root-1',
    };
    const failedNoOffer = node(NodeStatus.Failed);
    const consumedDep = {
      status: NodeStatus.Success,
      step: { name: 'report', depends: ['fanout'] },
      startedAt: '2026-01-01T00:00:03Z',
      finishedAt: '2026-01-01T00:00:04Z',
      doneCount: 1,
    } as Node;
    const makeRoot = (
      overrides?: Partial<components['schemas']['DAGRunDetails']>,
      parentOverrides?: Partial<Node>,
      extraNodes: Node[] = [consumedDep],
      withHold = true
    ) =>
      ({
        dagRunId: 'root-1',
        attemptId: 'root-att-1',
        status: Status.Running,
        nodes: [
          {
            status: NodeStatus.Failed,
            step: { name: 'fanout', call: 'child', parallel: {} },
            subRuns: [{ dagRunId: 'child-eth' }],
            startedAt: '2026-01-01T00:00:00Z',
            finishedAt: '2026-01-01T00:00:02Z',
            doneCount: 1,
            ...parentOverrides,
          } as Node,
          ...(withHold
            ? [
                {
                  status: NodeStatus.Running,
                  step: { name: 'hold' },
                  startedAt: '2026-01-01T00:00:00Z',
                  finishedAt: '',
                  doneCount: 0,
                } as Node,
              ]
            : []),
          ...extraNodes,
        ],
        ...overrides,
      }) as components['schemas']['DAGRunDetails'];

    // Unconsumed dependents (blocked by upstream failure or NotStarted): must stay generic.
    expect(
      canRetryStep(baseChild, failedNoOffer, {
        runDags: true,
        rootRunning: true,
        root: makeRoot(undefined, undefined, [
          {
            status: NodeStatus.Aborted,
            error: 'upstream failed',
            step: { name: 'report', depends: ['fanout'] },
            startedAt: '',
            finishedAt: '',
            doneCount: 0,
          } as Node,
          {
            status: NodeStatus.NotStarted,
            step: { name: 'join', depends: ['fanout', 'hold'] },
            startedAt: '',
            finishedAt: '',
            doneCount: 0,
          } as Node,
        ]),
      }).reason
    ).toBe(generic);

    // Active (Running) parallel parent without failureId: must stay generic.
    expect(
      canRetryStep(baseChild, failedNoOffer, {
        runDags: true,
        rootRunning: true,
        root: makeRoot(undefined, { status: NodeStatus.Running }),
      }).reason
    ).toBe(generic);

    // Child still running: must stay generic.
    expect(
      canRetryStep(
        { ...baseChild, status: Status.Running, finishedAt: '' },
        failedNoOffer,
        { runDags: true, rootRunning: true, root: makeRoot() }
      ).reason
    ).toBe(generic);

    // Succeeded step in failed child: must stay generic.
    expect(
      canRetryStep(baseChild, node(NodeStatus.Success), {
        runDags: true,
        rootRunning: true,
        root: makeRoot(),
      }).reason
    ).toBe(generic);

    // Root has no active steps (e.g. handlers running): must stay generic.
    expect(
      canRetryStep(baseChild, failedNoOffer, {
        runDags: true,
        rootRunning: true,
        root: makeRoot(undefined, undefined, [consumedDep], false),
      }).reason
    ).toBe(generic);

    // Nested child (parentDAGRunId != root.dagRunId): must stay generic.
    expect(
      canRetryStep(
        { ...baseChild, parentDAGRunId: 'nested-parent' },
        failedNoOffer,
        { runDags: true, rootRunning: true, root: makeRoot() }
      ).reason
    ).toBe(generic);

    // Remote worker root/child: must stay generic.
    expect(
      canRetryStep(baseChild, failedNoOffer, {
        runDags: true,
        rootRunning: true,
        root: makeRoot({ workerId: 'worker-1' }),
      }).reason
    ).toBe(generic);

    // Agent step: must stay generic.
    expect(
      canRetryStep(
        baseChild,
        {
          ...failedNoOffer,
          step: { name: 'agent', executorConfig: { type: 'agent' } },
        },
        { runDags: true, rootRunning: true, root: makeRoot() }
      ).reason
    ).toBe(generic);
  });
});
