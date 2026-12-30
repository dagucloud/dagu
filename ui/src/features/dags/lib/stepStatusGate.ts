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
  /**
   * Later steps already used the result of the step. The retry runs them again
   * too, which the dialog has to tell before the person retries.
   */
  needsDownstream?: boolean;
}

/** Shown where a retry-disabled run offers a retry. */
export const RETRY_DISABLED_REASON =
  'This run cannot be retried. Start a new run by sending a new message.';

const STATUS_LOCKED_RUN_STATES: readonly Status[] = [
  Status.NotStarted,
  Status.Queued,
  Status.Waiting,
];

/**
 * Tells whether a person can set the status of a step by hand. The rule is the
 * same for the step table and the status graph. While the run runs, only a failed
 * step can be set, and the server tells when that one cannot either.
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
  if (run.status === Status.Running) {
    const reason =
      node.status === NodeStatus.Failed && node.failureId
        ? node.retryRefusal
        : 'Only a failed step can be set by hand while its run is running.';
    if (reason) return { ok: false, reason };
    if (node.step.router) {
      return {
        ok: false,
        reason:
          'This router failed to choose its next steps, so it cannot be set by hand while its run is running.',
      };
    }
  }
  return { ok: true };
}

type Run = components['schemas']['DAGRunDetails'];

/** The step that runs the agent of an agent DAG. */
const AGENT_RUN_STEP = '__agent__';

export type StepHoldAction = 'hold' | 'release';

export const STEP_HOLD_LABELS: Record<StepHoldAction, string> = {
  hold: 'Hold',
  release: 'Release',
};

/** What each action does, as a tooltip. */
export const STEP_HOLD_EFFECTS: Record<StepHoldAction, string> = {
  hold: 'The step does not start until it is released. Other steps go on.',
  release: 'The step can start again.',
};

type LiveRun = Partial<Run> & Pick<Run, 'status'>;

/**
 * Whether a person can change steps of the run while it is live: not those of
 * an agent DAG.
 */
export function changesLiveSteps(run: LiveRun): boolean {
  return (
    (run.status === Status.Running || run.status === Status.Waiting) &&
    !run.nodes?.some((n) => n.step.name === AGENT_RUN_STEP)
  );
}

/**
 * What a person can do with a step that has not started. Undefined for any other
 * step, a handler, and a step of an agent DAG or of a run that is not live.
 */
export function stepHoldAction(
  run: (Partial<Run> & Pick<Run, 'status'>) | null,
  node: Node,
  p: { runDags: boolean }
): StepHoldAction | undefined {
  if (
    !p.runDags ||
    !run ||
    !changesLiveSteps(run) ||
    !run.nodes?.some((n) => n.step.name === node.step.name)
  ) {
    return undefined;
  }
  if (node.hold) return 'release';
  return node.status === NodeStatus.NotStarted ? 'hold' : undefined;
}

/**
 * Tells whether a surface offers 'Retry step' for a step, and whether it can
 * start now. While the root run runs, only a failed step can, and the server
 * tells when that one cannot either.
 */
export function canRetryStep(
  run: (Partial<Run> & Pick<Run, 'status'>) | null,
  node: Node,
  p: { runDags: boolean; rootRunning: boolean }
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
  if (p.rootRunning || run.status === Status.Running) {
    let reason: string | undefined =
      'Only a failed step can be retried while its run is running.';
    if (node.status === NodeStatus.Failed) {
      // The dialog tells that the later steps run again before it retries.
      if (node.failureId && node.retryNeedsDownstream) {
        return { ok: true, disabled: false, needsDownstream: true };
      }
      // Only a server that can retry a step of a running run sends failureId.
      reason = node.failureId
        ? node.retryRefusal
        : 'This server runs an older version of Dagu, so the step can be retried once the run ends.';
    }
    if (reason) return { ok: true, disabled: true, reason };
  }
  return { ok: true, disabled: false };
}
