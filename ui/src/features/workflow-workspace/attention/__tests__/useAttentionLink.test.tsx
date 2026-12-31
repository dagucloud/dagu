// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { beforeEach, expect, it, vi } from 'vitest';
import { NodeStatus, Status } from '@/api/v1/schema';
import { deferred, node, run } from '../../data/__tests__/fixtures';
import type { ApiDAGRunDetails } from '../../data/types';
import {
  useWorkspaceUrl,
  type SetWorkspaceUrl,
} from '../../state/workspaceUrl';
import { useAttentionLink } from '../useAttentionLink';

const state = vi.hoisted(() => ({
  GET: vi.fn(),
  revealStep: vi.fn(),
  openChat: vi.fn(),
  run: {} as { details: unknown },
}));
vi.mock('@/hooks/api', () => {
  const client = { GET: state.GET };
  return { useClient: () => client };
});
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));
vi.mock('../../data', () => ({ useWorkspaceRun: () => state.run }));
vi.mock('../../canvas/WorkspaceEditorContext', () => {
  const handle = { revealStep: state.revealStep };
  return { useWorkspaceEditor: () => ({ handle, state: null }) };
});
vi.mock('../../canvas/ChatPanelContext', () => ({
  useChatPanel: () => ({ open: state.openChat }),
}));

const LINK = '/dags/demo?run=r1&focus=attention';
/** The link of a row of a run list. */
const ROW_LINK = '/dags/demo?run=r1&focus=waiting';
const gate = (name: string, status = NodeStatus.Waiting) =>
  node(name, status, { step: { approval: {} } });
const waiting = run('r1', [gate('first')], Status.Waiting);

let location = '';
let setUrl: SetWorkspaceUrl;

function Host() {
  useAttentionLink();
  setUrl = useWorkspaceUrl()[1];
  const { pathname, search } = useLocation();
  location = pathname + search;
  return null;
}

function open(shown: ApiDAGRunDetails, link = LINK) {
  state.run = { details: shown };
  render(
    <MemoryRouter initialEntries={[link]}>
      <Routes>
        <Route path="/dags/:fileName" element={<Host />} />
      </Routes>
    </MemoryRouter>
  );
}

beforeEach(() => {
  state.GET.mockReset();
  state.revealStep.mockReset();
  state.openChat.mockReset();
});

// The shown run still waits at the first gate, which was approved since.
it('opens the step that waits now and shows it on the canvas', async () => {
  const now = run(
    'r1',
    [gate('first', NodeStatus.Success), gate('second')],
    Status.Waiting
  );
  state.GET.mockResolvedValue({ data: { dagRunDetails: now } });
  open(waiting);
  await waitFor(() =>
    expect(location).toBe('/dags/demo?run=r1&step=second&dock=actions')
  );
  expect(state.revealStep).toHaveBeenCalledExactlyOnceWith('second');
  expect(state.GET).toHaveBeenCalledOnce();
  expect(state.openChat).not.toHaveBeenCalled();
});

it('opens the chat of a step that waits for a message', async () => {
  const chat = run(
    'r1',
    [node('draft', NodeStatus.Waiting, { step: { chat: true } })],
    Status.Waiting
  );
  state.GET.mockResolvedValue({ data: { dagRunDetails: chat } });
  open(chat);
  await waitFor(() =>
    expect(state.openChat).toHaveBeenCalledExactlyOnceWith('draft')
  );
  expect(location).toBe('/dags/demo?run=r1&step=draft&dock=actions');
});

it('opens the outputs of a run that succeeded with outputs', async () => {
  const done = run('r1');
  state.GET.mockImplementation(async (path: string) =>
    path.endsWith('/outputs')
      ? { data: { outputs: { total: '42' } } }
      : { data: { dagRunDetails: done } }
  );
  open(done);
  await waitFor(() => expect(location).toBe('/dags/demo?run=r1&dock=outputs'));
});

it('keeps the step that the user picks before the run is read', async () => {
  const read = deferred();
  state.GET.mockReturnValue(read.promise);
  open(waiting);
  act(() => setUrl({ step: 'other' }));
  await act(async () => read.resolve({ data: { dagRunDetails: waiting } }));
  expect(location).toBe('/dags/demo?run=r1&step=other');
  expect(state.revealStep).not.toHaveBeenCalled();
});

it('drops the focus when the page moves to another run', async () => {
  state.GET.mockReturnValue(deferred().promise);
  open(waiting);
  act(() => setUrl({ run: 'r2' }));
  expect(location).toBe('/dags/demo?run=r2');
});

it('opens a run of a list on the step that waits', async () => {
  state.GET.mockResolvedValue({ data: { dagRunDetails: waiting } });
  open(waiting, ROW_LINK);
  await waitFor(() =>
    expect(location).toBe('/dags/demo?run=r1&step=first&dock=actions')
  );
  expect(state.revealStep).toHaveBeenCalledExactlyOnceWith('first');
});

// The view that the user left, such as the tab of the Run panel, stays.
it('leaves a run of a list without a waiting step as it is', async () => {
  const failed = run('r1', [node('load', NodeStatus.Failed)], Status.Failed);
  state.GET.mockResolvedValue({ data: { dagRunDetails: failed } });
  open(failed, ROW_LINK);
  await waitFor(() => expect(location).toBe('/dags/demo?run=r1'));
  expect(state.revealStep).not.toHaveBeenCalled();
});
