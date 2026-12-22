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
  run: {} as { details: unknown; notFound: boolean },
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

const LINK = '/dags/demo?run=r1&focus=attention';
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

function open(shown: ApiDAGRunDetails, notFound = false) {
  state.run = { details: shown, notFound };
  render(
    <MemoryRouter initialEntries={[LINK]}>
      <Routes>
        <Route path="/dags/:fileName" element={<Host />} />
      </Routes>
    </MemoryRouter>
  );
}

beforeEach(() => {
  state.GET.mockReset();
  state.revealStep.mockReset();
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

it('drops the focus when the run is gone', async () => {
  open(waiting, true);
  await waitFor(() => expect(location).toBe('/dags/demo?run=r1'));
  expect(state.GET).not.toHaveBeenCalled();
});
