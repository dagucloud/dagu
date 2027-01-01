// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useState } from 'react';
import { NodeStatus } from '@/api/v1/schema';
import { isActiveNodeStatus } from '@/lib/status-utils';
import type { ApiNode } from '../data/types';

function isFailed({ status }: ApiNode): boolean {
  return status === NodeStatus.Failed || status === NodeStatus.Rejected;
}

/** A step that ended with nothing left to look at. */
function isDone({ status }: ApiNode): boolean {
  return status === NodeStatus.Success || status === NodeStatus.Skipped;
}

/**
 * The step to show next: the shown one until it is done, then a failed or a
 * running one. `failedStep` is the step that the run is known to fail at.
 */
function followedStep(
  steps: ApiNode[],
  shown: ApiNode | undefined,
  failedStep: string | undefined
): ApiNode | undefined {
  const cause = steps.find((n) => n.step.name === failedStep);
  if (cause) return cause;
  if (shown && !isDone(shown)) return shown;
  return (
    steps.find(isFailed) ??
    steps.find((n) => isActiveNodeStatus(n.status)) ??
    shown ??
    steps.find((n) => n.nodeRuns) ??
    steps.find((n) => n.status !== NodeStatus.Skipped) ??
    steps[0]
  );
}

/**
 * The one step of a run whose output shows. It follows a live run from step
 * to step until the reader picks a step or uses the output (`hold`): from
 * then on nothing but a pick replaces what they read.
 */
export function useShownStep(steps: ApiNode[], failedStep?: string) {
  const [name, setName] = useState<string>();
  const [held, setHeld] = useState(false);
  const shown = steps.find((n) => n.step.name === name);
  const step = held && shown ? shown : followedStep(steps, shown, failedStep);
  if (step && step.step.name !== name) setName(step.step.name);

  const hold = useCallback(() => setHeld(true), []);
  const pick = useCallback((next: string) => {
    setName(next);
    setHeld(true);
  }, []);
  return { step, pick, hold };
}

/**
 * Props of a box that call `hold` when the reader scrolls or uses what is in
 * it. The wheel and the pointer tell of a scroll: a scroll event does not
 * bubble, so the box would miss that of a scroller inside or around it.
 */
export function holdOnUse(hold: () => void) {
  return {
    onWheelCapture: hold,
    onPointerDownCapture: hold,
    onClickCapture: hold,
    onFocusCapture: hold,
  };
}
