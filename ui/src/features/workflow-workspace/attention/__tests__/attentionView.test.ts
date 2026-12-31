// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { NodeStatus, Status } from '@/api/v1/schema';
import { node, run } from '../../data/__tests__/fixtures';
import { attentionView, waitingView } from '../attentionView';

const ok = node('ok');
const failed = node('load', NodeStatus.Failed);

describe('attentionView', () => {
  it.each([
    [
      'the first step that waits for approval',
      Status.Waiting,
      [ok, node('gate', NodeStatus.Waiting, { step: { approval: {} } })],
      { step: 'gate', dock: 'actions', stream: null },
    ],
    [
      'the agent session that waits',
      Status.Waiting,
      [node('ask', NodeStatus.Waiting, { agentSession: { state: 'waiting' } })],
      { step: 'ask', dock: 'agent', stream: null },
    ],
    [
      'the call step whose sub-run waits',
      Status.Waiting,
      [ok, node('call', NodeStatus.Waiting, { subRuns: [{ dagRunId: 'c' }] })],
      { step: 'call', dock: 'actions', stream: null },
    ],
    [
      'the first failed step',
      Status.Failed,
      [ok, failed],
      { step: 'load', dock: 'log', stream: 'stderr' },
    ],
    [
      'the log of a run that failed without a failed step',
      Status.Failed,
      [ok],
      { step: null, dock: 'log', stream: null },
    ],
    [
      'the rejected step after a failed one',
      Status.Rejected,
      [failed, node('gate', NodeStatus.Rejected)],
      { step: 'gate', dock: 'log', stream: null },
    ],
    [
      'the timeline of an aborted run',
      Status.Aborted,
      [ok],
      { step: null, dock: 'timeline', stream: null },
    ],
  ])('shows %s', (_, status, nodes, view) => {
    expect(attentionView(run('r1', nodes, status))).toEqual(view);
  });
});

describe('waitingView', () => {
  const gate = node('gate', NodeStatus.Waiting, { step: { approval: {} } });

  // Another branch of the run can still run while a step waits.
  it.each([Status.Waiting, Status.Running])(
    'shows the step that waits in a run of status %s',
    (status) => {
      expect(waitingView(run('r1', [ok, gate], status))).toEqual({
        step: 'gate',
        dock: 'actions',
        stream: null,
      });
    }
  );

  it.each([
    ['a failed run', run('r1', [failed], Status.Failed)],
    ['a finished run', run('r1', [ok])],
    ['a run that ended before its answer', run('r1', [gate], Status.Aborted)],
  ])('has no view for %s', (_, details) => {
    expect(waitingView(details)).toBeNull();
  });
});
