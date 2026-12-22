// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { NodeStatus, Status, type components } from '@/api/v1/schema';
import type { RunOverlay, StepRunState } from '../contracts';
import { outputsFromRunId, runInputProvenance } from './inputProvenance';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type Node = components['schemas']['Node'];

const HANDLER_FIELDS = [
  'onInit',
  'onSuccess',
  'onFailure',
  'onAbort',
  'onExit',
  'onWait',
] as const;

// The server sends "-" for a time that is not set.
function time(value?: string): string | undefined {
  return value && value !== '-' ? value : undefined;
}

function toState(node: Node): StepRunState {
  const state: StepRunState = {
    status: node.status,
    statusLabel: node.statusLabel,
    retryCount: node.retryCount,
    doneCount: node.doneCount,
  };
  const startedAt = time(node.startedAt);
  const finishedAt = time(node.finishedAt);
  if (startedAt) state.startedAt = startedAt;
  if (finishedAt) state.finishedAt = finishedAt;
  if (node.error) state.error = node.error;
  if (node.nodeRuns) state.nodeRuns = node.nodeRuns;
  return state;
}

export function runningParallelCall(node: Node): boolean {
  return (
    node.status === NodeStatus.Running &&
    !!node.step.parallel &&
    !!node.subRuns?.length
  );
}

/** Maps the nodes and handler nodes of a run to step states, keyed by server step name. */
export function buildRunOverlay(
  details?: DAGRunDetails,
  children?: readonly Pick<
    components['schemas']['SubDAGRunDetail'],
    'dagRunId' | 'status'
  >[]
): RunOverlay {
  const overlay: RunOverlay = {};
  if (!details) return overlay;
  let failed: Set<string> | undefined;
  for (const child of children ?? []) {
    if (child.status === Status.Failed)
      (failed ??= new Set()).add(child.dagRunId);
  }
  const reused = runInputProvenance(details);
  // A run that took outputs from a source run: a step that it skipped without
  // carrying any is a step that the source could not give. The server writes
  // the label in lower case: a record of the run gives the id as it is.
  const labelled = outputsFromRunId(details.labels);
  const sourceRunId =
    labelled === null
      ? null
      : ([...reused.values()].find(
          (record) => record.runId?.toLowerCase() === labelled.toLowerCase()
        )?.runId ?? labelled);
  const nodes: (Node | undefined)[] = [
    ...(details.nodes ?? []),
    ...HANDLER_FIELDS.map((field) => details[field]),
  ];
  for (const node of nodes) {
    const name = node?.step?.name;
    if (!node || !name) continue;
    const state = toState(node);
    if (failed?.size && runningParallelCall(node)) {
      // Each child belongs to one call. Consume its ID once even if repeated.
      let count = 0;
      for (const child of node.subRuns ?? []) {
        if (failed.delete(child.dagRunId)) count++;
      }
      if (count) state.failedChildCount = count;
    }
    const source = reused.get(name);
    if (source) state.reused = source;
    else if (sourceRunId !== null && node.status === NodeStatus.Skipped) {
      state.reuseFailed = { runId: sourceRunId };
    }
    overlay[name] = state;
  }
  return overlay;
}
