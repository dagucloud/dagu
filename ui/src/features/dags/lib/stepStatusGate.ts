// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components, NodeStatus, Status } from '@/api/v1/schema';

type Node = components['schemas']['Node'];

/** The result of a gate. reason is English text that tells why ok is false. */
export interface StepGate {
  ok: boolean;
  reason?: string;
}

export const LIVE_CHILD_RETRY_HINT =
  'Retry this step while its parallel parent step is running.';

/** The result of the retry gate. */
export interface StepRetryGate extends StepGate {
  /** The retry is offered, but it cannot start now. reason tells why. */
  disabled: boolean;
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

/**
 * Tells whether the step table offers 'Retry step' for a step.
 */
export function canRetryStep(
  run: { status: Status; finishedAt?: string; retryDisabled?: boolean } | null,
  node: Node,
  p: {
    runDags: boolean;
    rootRunning: boolean;
    rootRetryDisabled?: boolean;
    liveParentUnavailable?: boolean;
  }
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
  if (run.retryDisabled || p.rootRetryDisabled) {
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
  if (run.status === Status.Running) {
    return {
      ok: true,
      disabled: true,
      reason: 'Retry unavailable while the DAG run is running.',
    };
  }
  if (
    p.rootRunning &&
    (!run.finishedAt ||
      p.liveParentUnavailable ||
      (run.status !== Status.Failed && run.status !== Status.PartialSuccess) ||
      (node.status !== NodeStatus.Failed && node.status !== NodeStatus.Aborted))
  ) {
    return {
      ok: true,
      disabled: true,
      reason:
        'Live retry requires a failed or partially successful child and a running parallel parent step.',
    };
  }
  if (
    p.rootRunning &&
    (node.liveRetryUnsupported || node.step.executorConfig?.type === 'agent')
  ) {
    return {
      ok: true,
      disabled: true,
      reason:
        'This step does not support retry while the root DAG run is running.',
    };
  }
  return { ok: true, disabled: false };
}
