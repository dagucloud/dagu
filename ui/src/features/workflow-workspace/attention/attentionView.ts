// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { NodeStatus, Status } from '@/api/v1/schema';
import { getManualActionState } from '@/features/dag-runs/lib/manualActionState';
import {
  firstFailedStep,
  firstWaitingCallStep,
  isAgentWaiting,
  nodesByStep,
  waitingCounts,
} from '../data/runFacts';
import type { ApiDAGRunDetails } from '../data/types';
import type { WorkspaceUrlState } from '../state/workspaceUrl';

export type AttentionView = Pick<WorkspaceUrlState, 'step' | 'dock' | 'stream'>;

const RUN_VIEW: AttentionView = { step: null, dock: 'timeline', stream: null };

/**
 * The first step that waits for a person, on the tab that answers it; null
 * when no step waits. A step can wait while the other steps still run.
 */
export function waitingView(details: ApiDAGRunDetails): AttentionView | null {
  if (!getManualActionState(details).takesDecisions) return null;
  const step =
    waitingCounts(details).firstWaitingStep ??
    firstWaitingCallStep(details)?.step.name;
  if (step === undefined) return null;
  const node = nodesByStep(details).get(step);
  const dock = node && isAgentWaiting(node) ? 'agent' : 'actions';
  return { step, dock, stream: null };
}

/**
 * The view of what the user has to look at in a run, by its status: the step
 * that waits on the tab that answers it, or the step that failed on its log.
 * A run with no such step shows as a whole.
 */
export function attentionView(details: ApiDAGRunDetails): AttentionView {
  switch (details.status) {
    case Status.Waiting:
      return waitingView(details) ?? { ...RUN_VIEW, dock: 'actions' };
    case Status.Failed:
    case Status.PartialSuccess:
    case Status.Aborted: {
      const step = firstFailedStep(details);
      if (step !== null) return { step, dock: 'log', stream: 'stderr' };
      // Without a failed step, the log of the run tells why it failed.
      return details.status === Status.Failed
        ? { ...RUN_VIEW, dock: 'log' }
        : RUN_VIEW;
    }
    case Status.Rejected: {
      // A step that failed before the gate did not end the run.
      const rejected = details.nodes?.find(
        (node) => node.status === NodeStatus.Rejected
      );
      return { step: rejected?.step.name ?? null, dock: 'log', stream: null };
    }
    default:
      return RUN_VIEW;
  }
}
