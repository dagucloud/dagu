// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';

import { components, NodeStatus, Status } from '@/api/v1/schema';
import { getManualActionState } from '../manualActionState';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type DAGRunSummary = components['schemas']['DAGRunSummary'];
type DAGRunNode = DAGRunDetails['nodes'][number];

function node(status: NodeStatus, step: DAGRunNode['step']): DAGRunNode {
  return { status, step } as DAGRunNode;
}

describe('getManualActionState', () => {
  it.each([
    { name: 'undefined input', dagRun: undefined, isWaiting: false },
    {
      name: 'summary without node details',
      dagRun: { status: Status.Waiting } as DAGRunSummary,
      isWaiting: true,
    },
  ])('returns safe defaults for $name', ({ dagRun, isWaiting }) => {
    expect(getManualActionState(dagRun)).toEqual({
      isWaiting,
      waitingApprovalNodes: [],
      waitingHumanTaskNodes: [],
      waitingSubRunNodes: [],
      waitingChatNodes: [],
      hasHumanTaskWork: false,
      takesDecisions: false,
    });
  });

  // A step on hold has not started to wait for its task, approval, or chat.
  it('finds no action on a step on hold', () => {
    const steps = [
      { name: 'approve', approval: {} },
      { name: 'task', humanTask: {} },
      { name: 'chat', chat: true },
    ] as DAGRunNode['step'][];
    const state = getManualActionState({
      status: Status.Waiting,
      nodes: steps.map((step) => node(NodeStatus.OnHold, step)),
    } as DAGRunDetails);

    expect(state.waitingApprovalNodes).toEqual([]);
    expect(state.waitingHumanTaskNodes).toEqual([]);
    expect(state.waitingChatNodes).toEqual([]);
  });

  // The approval gate of a chat step opens once its chat ends.
  it('finds chat steps that wait for a message, not for their approval', () => {
    const step = {
      name: 'plan',
      chat: true,
      approval: { prompt: 'Proceed?' },
    } as DAGRunNode['step'];
    const chatting = node(NodeStatus.Waiting, step);
    const ended = {
      ...node(NodeStatus.Waiting, { ...step, name: 'review' }),
      chat: { endedAt: '2026-12-20T00:00:00Z', endedBy: 'alice' },
    } as DAGRunNode;
    const turn = node(NodeStatus.Running, { ...step, name: 'draft' });
    const state = getManualActionState({
      status: Status.Waiting,
      nodes: [chatting, ended, turn],
    } as DAGRunDetails);

    expect(state.waitingChatNodes).toEqual([chatting]);
    expect(state.waitingApprovalNodes).toEqual([ended]);
  });

  // An ask_user step waits for the answer to its question. Its agent ends
  // the conversation with a turn that asks nothing, and its approval gate
  // then opens.
  it('finds ask_user steps that wait for an answer', () => {
    const step = {
      name: 'delegate',
      askUser: true,
      approval: { prompt: 'Proceed?' },
    } as DAGRunNode['step'];
    const asking = node(NodeStatus.Waiting, step);
    const done = {
      ...node(NodeStatus.Waiting, { ...step, name: 'finish' }),
      chat: { endedAt: '2026-12-20T00:00:00Z' },
    } as DAGRunNode;
    const state = getManualActionState({
      status: Status.Waiting,
      nodes: [asking, done],
    } as DAGRunDetails);

    expect(state.waitingChatNodes).toEqual([asking]);
    expect(state.waitingApprovalNodes).toEqual([done]);
  });

  // The runtime shows a call step as waiting while the run that it called
  // waits for a person: the action is in that run. A chat step that called
  // DAG tools waits for its own person instead.
  it('finds a step that waits in the run that it called', () => {
    const call = {
      ...node(NodeStatus.Waiting, {
        name: 'report',
        call: 'report',
      } as DAGRunNode['step']),
      subRuns: [{ dagRunId: 'sub-1', dagName: 'report' }],
    } as DAGRunNode;
    const approval = {
      ...node(NodeStatus.Waiting, {
        name: 'approve',
        approval: { prompt: 'Approve release' },
      } as DAGRunNode['step']),
      subRuns: [{ dagRunId: 'sub-2' }],
    } as DAGRunNode;
    const done = {
      ...node(NodeStatus.Success, { name: 'extract' } as DAGRunNode['step']),
      subRuns: [{ dagRunId: 'sub-3' }],
    } as DAGRunNode;
    const chat = {
      ...node(NodeStatus.Waiting, {
        name: 'plan',
        chat: true,
      } as DAGRunNode['step']),
      subRuns: [{ dagRunId: 'sub-4' }],
    } as DAGRunNode;
    const dagRun = {
      status: Status.Waiting,
      nodes: [call, approval, done, chat],
    } as DAGRunDetails;

    expect(getManualActionState(dagRun).waitingSubRunNodes).toEqual([call]);
  });

  it('finds actionable approvals and human tasks', () => {
    const approval = node(NodeStatus.Waiting, {
      name: 'approve',
      approval: { prompt: 'Approve release' },
    } as DAGRunNode['step']);
    const humanTask = node(NodeStatus.Waiting, {
      name: 'review',
      humanTask: { prompt: 'Choose a region' },
    } as DAGRunNode['step']);
    const dagRun = {
      status: Status.Waiting,
      nodes: [approval, humanTask],
    } as DAGRunDetails;

    const state = getManualActionState(dagRun);

    expect(state.isWaiting).toBe(true);
    expect(state.waitingApprovalNodes).toEqual([approval]);
    expect(state.waitingHumanTaskNodes).toEqual([humanTask]);
    expect(state.hasHumanTaskWork).toBe(true);
  });

  it('ignores a completed human task while approval is waiting', () => {
    const approval = node(NodeStatus.Waiting, {
      name: 'approve',
      approval: { prompt: 'Approve release' },
    } as DAGRunNode['step']);
    const dagRun = {
      status: Status.Waiting,
      nodes: [
        node(NodeStatus.Success, {
          name: 'review',
          humanTask: { prompt: 'Choose a region' },
        } as DAGRunNode['step']),
        approval,
      ],
    } as DAGRunDetails;

    const state = getManualActionState(dagRun);

    expect(state.waitingApprovalNodes).toEqual([approval]);
    expect(state.waitingHumanTaskNodes).toEqual([]);
    expect(state.hasHumanTaskWork).toBe(false);
  });

  it('reports resume-pending human task work without a waiting node', () => {
    const dagRun = {
      status: Status.Waiting,
      humanTaskResumePending: true,
      nodes: [] as DAGRunNode[],
    } as DAGRunDetails;

    expect(getManualActionState(dagRun).hasHumanTaskWork).toBe(true);
  });

  // A partial resume executes the run while other tasks stay open; their
  // cards must stay mounted so drafts survive until the run waits again.
  it.each([
    { name: 'queued', status: Status.Queued },
    { name: 'running', status: Status.Running },
  ])('keeps open human tasks while the run is $name', ({ status }) => {
    const humanTask = node(NodeStatus.Waiting, {
      name: 'review',
      humanTask: { prompt: 'Choose a region' },
    } as DAGRunNode['step']);
    const approvalOnly = {
      status,
      nodes: [
        node(NodeStatus.Waiting, {
          name: 'approve',
          approval: { prompt: 'Approve release' },
        } as DAGRunNode['step']),
      ],
    } as DAGRunDetails;

    const run = { status, nodes: [humanTask] } as DAGRunDetails;
    const state = getManualActionState(run);

    expect(state.isWaiting).toBe(false);
    expect(state.takesDecisions).toBe(status === Status.Running);
    const onWorker = { ...run, workerId: 'worker-1' };
    expect(getManualActionState(onWorker)).toEqual(state);
    const child = { ...onWorker, rootDAGRunId: 'root', dagRunId: 'child' };
    expect(getManualActionState(child).takesDecisions).toBe(false);
    expect(state.hasHumanTaskWork).toBe(true);
    expect(getManualActionState(approvalOnly).hasHumanTaskWork).toBe(false);
  });

  it.each([
    { name: 'failed', status: Status.Failed },
    { name: 'aborted', status: Status.Aborted },
  ])('hides open human tasks once the run is $name', ({ status }) => {
    const dagRun = {
      status,
      nodes: [
        node(NodeStatus.Waiting, {
          name: 'review',
          humanTask: { prompt: 'Choose a region' },
        } as DAGRunNode['step']),
      ],
    } as DAGRunDetails;

    expect(getManualActionState(dagRun).hasHumanTaskWork).toBe(false);
  });

  it('ignores resume-pending outside a waiting run', () => {
    const dagRun = {
      status: Status.Running,
      humanTaskResumePending: true,
      nodes: [] as DAGRunNode[],
    } as DAGRunDetails;

    expect(getManualActionState(dagRun).hasHumanTaskWork).toBe(false);
  });
});
