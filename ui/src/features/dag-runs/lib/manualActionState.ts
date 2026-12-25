// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components, NodeStatus, Status } from '@/api/v1/schema';
import { changesLiveSteps } from '@/features/dags/lib/stepStatusGate';

type DAGRun =
  | components['schemas']['DAGRunSummary']
  | components['schemas']['DAGRunDetails'];
type DAGRunDetails = components['schemas']['DAGRunDetails'];
type DAGRunNode = DAGRunDetails['nodes'][number];

type ManualActionState = {
  isWaiting: boolean;
  /** Whether the run takes a decision about a step that waits. */
  takesDecisions: boolean;
  waitingApprovalNodes: DAGRunNode[];
  waitingHumanTaskNodes: DAGRunNode[];
  /** Steps that wait while a run that they called waits for a person. */
  waitingSubRunNodes: DAGRunNode[];
  /** Chat steps that wait for a message, and ask_user steps for an answer. */
  waitingChatNodes: DAGRunNode[];
  hasHumanTaskWork: boolean;
};

/**
 * Whether the step talks with a person between its turns: a chat step, or a
 * step whose agent asks with ask_user.
 */
export function talksWithPerson(step: DAGRunNode['step']): boolean {
  return step.chat === true || step.askUser === true;
}

function hasNodeDetails(dagRun: DAGRun): dagRun is DAGRunDetails {
  return 'nodes' in dagRun && Array.isArray(dagRun.nodes);
}

export function getManualActionState(dagRun?: DAGRun): ManualActionState {
  const isWaiting = dagRun?.status === Status.Waiting;
  if (!dagRun || !hasNodeDetails(dagRun)) {
    return {
      isWaiting,
      takesDecisions: false,
      waitingApprovalNodes: [],
      waitingHumanTaskNodes: [],
      waitingSubRunNodes: [],
      waitingChatNodes: [],
      hasHumanTaskWork: false,
    };
  }

  // A step on hold has not started to wait for its task, approval, or chat.
  const waits = (node: DAGRunNode) =>
    node.status === NodeStatus.Waiting && !node.hold;
  // A chat step's approval gate opens once its chat ends.
  const waitingChatNodes = dagRun.nodes.filter(
    (node) => waits(node) && talksWithPerson(node.step) && !node.chat?.endedAt
  );
  const waitingApprovalNodes = dagRun.nodes.filter(
    (node) =>
      waits(node) &&
      node.step.approval !== undefined &&
      !waitingChatNodes.includes(node)
  );
  const waitingHumanTaskNodes = dagRun.nodes.filter(
    (node) => waits(node) && node.step.humanTask !== undefined
  );
  const waitingSubRunNodes = dagRun.nodes.filter(
    (node) =>
      waits(node) &&
      node.step.approval === undefined &&
      node.step.humanTask === undefined &&
      !talksWithPerson(node.step) &&
      (node.subRuns?.length ?? 0) + (node.subRunsRepeated?.length ?? 0) > 0
  );
  // Open tasks stay listed while a resume executes the run so their drafts
  // survive until the run is waiting again.
  const isExecuting =
    dagRun.status === Status.Queued || dagRun.status === Status.Running;
  const hasHumanTaskWork =
    ((isWaiting || isExecuting) && waitingHumanTaskNodes.length > 0) ||
    (isWaiting && Boolean(dagRun.humanTaskResumePending));

  return {
    isWaiting,
    takesDecisions: isWaiting || changesLiveSteps(dagRun),
    waitingApprovalNodes,
    waitingHumanTaskNodes,
    waitingSubRunNodes,
    waitingChatNodes,
    hasHumanTaskWork,
  };
}
