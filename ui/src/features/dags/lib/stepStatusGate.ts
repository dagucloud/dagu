// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components, NodeStatus, Status } from '@/api/v1/schema';

type Node = components['schemas']['Node'];

/** The result of a gate. reason is English text that tells why ok is false. */
export interface StepGate {
  ok: boolean;
  reason?: string;
}

/** The result of the retry gate. */
export interface StepRetryGate extends StepGate {
  /** The retry is offered, but it cannot start now. reason tells why. */
  disabled: boolean;
  parallelChild?: { rootAttemptId: string; parentStep: string };
}

/** Shown where a retry-disabled run offers a retry. */
export const RETRY_DISABLED_REASON =
  'This run cannot be retried. Start a new run by sending a new message.';

const STATUS_LOCKED_RUN_STATES: readonly Status[] = [
  Status.NotStarted,
  Status.Running,
  Status.Queued,
  Status.Waiting,
];

/**
 * Tells whether a person can set the status of a step by hand. The rule is the
 * same for the step table and the status graph.
 */
export function canChangeStepStatus(
  run: { status: Status } | null,
  node: Node,
  p: { runDags: boolean }
): StepGate {
  if (!p.runDags) {
    return {
      ok: false,
      reason: 'You do not have permission to run workflows.',
    };
  }
  if (!run) {
    return { ok: false, reason: 'No DAG run is selected.' };
  }
  if (STATUS_LOCKED_RUN_STATES.includes(run.status)) {
    return {
      ok: false,
      reason: 'Step status cannot change while the DAG run is active.',
    };
  }
  if (node.step.humanTask) {
    return { ok: false, reason: 'A human task step completes from its task.' };
  }
  return { ok: true };
}

type Run = components['schemas']['DAGRunDetails'];

/**
 * Finds the parallel call of the running root run that can retry a step of its
 * finished child run, either while the parallel step still runs or after it
 * ended failed/partially succeeded before its result was consumed. The server
 * tells with failureId which steps qualify.
 */
function runningParallelCall(
  child: Partial<Run>,
  node: Node,
  root?: Run | null
): StepRetryGate['parallelChild'] {
  if (
    !node.failureId ||
    !root?.attemptId ||
    root.dagRunId !== child.rootDAGRunId
  ) {
    return undefined;
  }
  const call = root.nodes.find(
    (n) =>
      (n.status === NodeStatus.Running ||
        n.status === NodeStatus.Failed ||
        n.status === NodeStatus.PartialSuccess) &&
      n.subRuns?.some((subRun) => subRun.dagRunId === child.dagRunId)
  );
  return call && { rootAttemptId: root.attemptId, parentStep: call.step.name };
}

/**
 * Tells whether a surface offers 'Retry step' for a step, and whether it can
 * start now. While the root run runs, only a failure that it can retry in its
 * running attempt can.
 */
export function canRetryStep(
  run: (Partial<Run> & Pick<Run, 'status'>) | null,
  node: Node,
  p: { runDags: boolean; rootRunning: boolean; root?: Run | null }
): StepRetryGate {
  if (!p.runDags) {
    return {
      ok: false,
      disabled: true,
      reason: 'You do not have permission to run workflows.',
    };
  }
  if (!run) {
    return { ok: false, disabled: true, reason: 'No DAG run is selected.' };
  }
  if (run.status === Status.Waiting || run.status === Status.Queued) {
    return {
      ok: false,
      disabled: true,
      reason: 'A waiting or queued DAG run cannot retry a step.',
    };
  }
  if (run.retryDisabled) {
    return { ok: true, disabled: true, reason: RETRY_DISABLED_REASON };
  }
  if (node.step.humanTask) {
    return {
      ok: false,
      disabled: true,
      reason: 'A human task step completes from its task.',
    };
  }
  if (
    node.status === NodeStatus.Waiting ||
    node.status === NodeStatus.Rejected
  ) {
    return {
      ok: false,
      disabled: true,
      reason: 'A waiting or rejected step cannot be retried.',
    };
  }
  if (p.rootRunning) {
    const parallelChild = runningParallelCall(run, node, p.root);
    if (parallelChild) return { ok: true, disabled: false, parallelChild };
    return {
      ok: true,
      disabled: true,
      reason: 'Retry unavailable while the root DAG run is running.',
    };
  }
  if (run.status === Status.Running) {
    if (run.attemptId && node.failureId) {
      return { ok: true, disabled: false };
    }
    return {
      ok: true,
      disabled: true,
      reason: 'Retry unavailable while the DAG run is running.',
    };
  }
  return { ok: true, disabled: false };
}
