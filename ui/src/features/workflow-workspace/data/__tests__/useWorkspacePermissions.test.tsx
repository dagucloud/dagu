// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { WorkspacePermissions } from '../types';
import { useWorkspacePermissions } from '../useWorkspacePermissions';
import { dagPage, idleSSE, run } from './fixtures';
import { renderWorkspace, serve } from './harness';

const h = vi.hoisted(() => ({
  GET: vi.fn(),
  gates: {
    canWrite: false,
    canRunDags: false,
    canExecute: false,
    isAdmin: false,
    canManageProfiles: false,
    canManageWebhooks: false,
    canManageNotifications: false,
  },
  remoteNode: 'local',
}));

vi.mock('@/hooks/api', async () => {
  const { createQueryHook } = await import('swr-openapi');
  return {
    useQuery: createQueryHook({ GET: h.GET } as never, '/'),
    useClient: () => ({ GET: h.GET }),
  };
});
vi.mock('@/hooks/useDAGRunSSE', () => ({ useDAGRunSSE: () => idleSSE }));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => h.remoteNode,
}));
vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => h.gates.canWrite,
  useCanExecute: () => h.gates.canExecute,
  useIsAdmin: () => h.gates.isAdmin,
  useCanManageProfiles: () => h.gates.canManageProfiles,
  useCanManageWebhooks: () => h.gates.canManageWebhooks,
  useCanManageNotifications: () => h.gates.canManageNotifications,
}));

const NONE: WorkspacePermissions = {
  canWrite: false,
  canRunDags: false,
  canExecute: false,
  isAdmin: false,
  canManageProfiles: false,
  canManageWebhooks: false,
  canManageNotifications: false,
};

const GATES = Object.keys(NONE) as (keyof WorkspacePermissions)[];

// canRunDags follows canExecute; the other gates have a source of their own.
const OWN_SOURCE_GATES = GATES.filter(
  (gate) => gate !== 'canRunDags' && gate !== 'canExecute'
);

beforeEach(() => {
  Object.assign(h.gates, NONE);
  h.remoteNode = 'local';
  h.GET.mockReset();
  h.GET.mockImplementation(
    serve({
      dag: dagPage(run('run-1')),
      runs: {},
      history: { dagRuns: [], gridData: [] },
      subRuns: [],
    })
  );
});

// parity:perm-hooks
describe('useWorkspacePermissions', () => {
  it.each(OWN_SOURCE_GATES)(
    'reads %s from its own source only',
    async (gate) => {
      h.gates[gate] = true;
      const view = renderWorkspace(() => useWorkspacePermissions());
      await waitFor(() => expect(view.result.current?.value).toBeDefined());
      expect(view.result.current.value).toEqual({ ...NONE, [gate]: true });
    }
  );

  // The server lets the operator role in the project start, stop, and retry
  // the runs of the workflow; the server setting alone does not.
  it('runs the workflow with the execute role in the project', async () => {
    h.gates.canExecute = true;
    const view = renderWorkspace(() => useWorkspacePermissions());
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(view.result.current.value).toEqual({
      ...NONE,
      canRunDags: true,
      canExecute: true,
    });
  });

  // A run whose workflow file is gone can be retried or stopped; nothing that
  // writes the file or its settings applies to it.
  it('grants nothing that writes the file for a run without its file', async () => {
    for (const gate of GATES) h.gates[gate] = true;
    const view = renderWorkspace(() => useWorkspacePermissions(), {
      standaloneRun: run('run-9'),
    });
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(view.result.current.value).toEqual({
      ...NONE,
      canRunDags: true,
      canExecute: true,
      isAdmin: true,
    });
  });

  // The webhook gate describes the local server. On a remote node the
  // webhook read can answer 401, and a 401 signs the user out.
  it('denies webhook management on a remote node', async () => {
    Object.assign(h.gates, {
      canManageWebhooks: true,
      canManageProfiles: true,
    });
    h.remoteNode = 'node-b';
    const view = renderWorkspace(() => useWorkspacePermissions());
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(view.result.current.value).toEqual({
      ...NONE,
      canManageProfiles: true,
    });
  });
});
