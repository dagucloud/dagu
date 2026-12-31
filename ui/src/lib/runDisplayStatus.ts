// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { NodeStatus, Status, type components } from '@/api/v1/schema';
import { readRepeatPolicy } from '@/components/ui/repeat-summary';
import { runStatusText, withWaitText } from '@/lib/status-utils';
import { statusTone, type StatusTone } from '@/lib/statusPalette';

type StepWait = components['schemas']['StepWait'];

/** The words of a step that matter here: its repeat policy. */
interface StepLike {
  repeatPolicy?: unknown;
}

/** The parts of a node that matter here. */
interface NodeLike {
  status: NodeStatus;
  doneCount?: number;
  step?: StepLike | null;
}

/** The parts of a run that matter here. */
interface RunLike {
  status: Status;
  nodes?: readonly NodeLike[] | null;
  waitingFor?: StepWait;
}

/**
 * The status that the UI prints for a run. `status` is the API status: logic
 * and data attributes keep reading it. `text` is the English key to translate.
 */
export interface RunDisplayStatus {
  status: Status;
  /**
   * A run of a service DAG that is meant to run for ever and has no failed
   * step.
   */
  healthy: boolean;
  /** What a running run waits for, which it then shows in place of Healthy. */
  waitingFor?: StepWait;
  text: string;
  tone: StatusTone;
}

/**
 * A step that repeats with no limit (`repeat: while` or `until`, with no
 * `limit` or a limit of 0): it is meant to run for ever.
 */
export function isContinuousStep(step: StepLike | null | undefined): boolean {
  const policy = readRepeatPolicy(step?.repeatPolicy);
  return policy !== null && policy.limit === undefined;
}

const HEALTHY: Pick<RunDisplayStatus, 'healthy' | 'text' | 'tone'> = {
  healthy: true,
  text: 'Healthy',
  tone: 'success',
};

function normal(status: Status): RunDisplayStatus {
  return {
    status,
    healthy: false,
    text: runStatusText(status),
    tone: statusTone(status),
  };
}

/** A running run whose steps all wait does no work, whatever its workflow. */
function waiting(
  run: Pick<RunLike, 'status' | 'waitingFor'>
): RunDisplayStatus | undefined {
  return run.status === Status.Running && run.waitingFor
    ? { ...normal(run.status), waitingFor: run.waitingFor }
    : undefined;
}

/** What the caller knows about the workflow of a run. */
export interface RunDisplayContext {
  /** True when the workflow is a service DAG (restart_policy). */
  service: boolean;
}

/**
 * The one place that decides the status of a run for display. A running run
 * that waits for the wait_for of its steps shows what it waits for. Otherwise
 * a run whose status is Running is "Healthy" when its workflow is a service
 * DAG and no node has failed. When the run has a continuous step, that step
 * must run (or wait for its next iteration). A failed node, a stopped
 * continuous step, a workflow that is not a service DAG or any other status
 * shows the normal status, so that a failure stays visible.
 */
export function runDisplayStatus(
  run: RunLike,
  { service }: RunDisplayContext
): RunDisplayStatus {
  const wait = waiting(run);
  if (wait) return wait;
  if (!service || run.status !== Status.Running) return normal(run.status);
  const nodes = run.nodes ?? [];
  const failed = nodes.some(
    (n) => n.status === NodeStatus.Failed || n.status === NodeStatus.Rejected
  );
  if (failed) return normal(run.status);
  // A continuous step that repeats has the status Running between two runs.
  const continuous = nodes.filter((n) => isContinuousStep(n.step));
  const running =
    continuous.length === 0 ||
    continuous.some((n) => n.status === NodeStatus.Running);
  return running ? { status: run.status, ...HEALTHY } : normal(run.status);
}

/**
 * The display status of a run that is known only by its summary (a list row,
 * a bar of the history): without nodes, its wait and then `service` decide. A
 * failed node or a stopped continuous step cannot show here; the run page
 * shows it.
 */
export function summaryDisplayStatus(
  run: Pick<RunLike, 'status' | 'waitingFor'>,
  { service }: RunDisplayContext
): RunDisplayStatus {
  const { status } = run;
  return (
    waiting(run) ??
    (status === Status.Running && service
      ? { status, ...HEALTHY }
      : normal(status))
  );
}

/** The text that the UI prints for a display status, translated. */
export function runDisplayText(
  display: RunDisplayStatus,
  ts: (text: string, values?: { name: string }) => string
): string {
  return withWaitText(ts(display.text), display.waitingFor, ts);
}

/**
 * The repeat count of the continuous step of a healthy run, for the place of
 * the progress "0/1": the running one when another has stopped. null when
 * the step has not finished a run yet.
 */
export function continuousRunCount(run: RunLike): number | null {
  const continuous = (run.nodes ?? []).filter((n) => isContinuousStep(n.step));
  const node =
    continuous.find((n) => n.status === NodeStatus.Running) ?? continuous[0];
  const count = node?.doneCount ?? 0;
  return count > 0 ? count : null;
}
