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
    canExecuteForWorkspace: false,
    isAdmin: false,
    canManageProfiles: false,
    canManageWebhooks: false,
    canManageNotifications: false,
  },
  workspaceArgs: [] as unknown[],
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
  useCanWriteForWorkspace: (workspace: unknown) => {
    h.workspaceArgs.push(['write', workspace]);
    return h.gates.canWrite;
  },
  useCanExecute: () => h.gates.canExecute,
  useCanExecuteForWorkspace: (workspace: unknown) => {
    h.workspaceArgs.push(['execute', workspace]);
    return h.gates.canExecuteForWorkspace;
  },
  useIsAdmin: () => h.gates.isAdmin,
  useCanManageProfiles: () => h.gates.canManageProfiles,
  useCanManageWebhooks: () => h.gates.canManageWebhooks,
  useCanManageNotifications: () => h.gates.canManageNotifications,
}));

const NONE: WorkspacePermissions = {
  canWrite: false,
  canRunDags: false,
  canExecute: false,
  canExecuteForWorkspace: false,
  isAdmin: false,
  canManageProfiles: false,
  canManageWebhooks: false,
  canManageNotifications: false,
};

const GATES = Object.keys(NONE) as (keyof WorkspacePermissions)[];

// canRunDags follows canExecuteForWorkspace; the other gates have a source
// of their own.
const OWN_SOURCE_GATES = GATES.filter(
  (gate) => gate !== 'canRunDags' && gate !== 'canExecuteForWorkspace'
);

beforeEach(() => {
  Object.assign(h.gates, NONE);
  h.workspaceArgs.length = 0;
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
      const view = renderWorkspace(() => useWorkspacePermissions(), {
        workspaceName: 'team-a',
      });
      await waitFor(() => expect(view.result.current?.value).toBeDefined());
      expect(view.result.current.value).toEqual({ ...NONE, [gate]: true });
    }
  );

  // The server lets the operator role where the workflow belongs start,
  // stop, and retry its runs; the server setting alone does not.
  it('runs the workflow with the execute role where it belongs', async () => {
    h.gates.canExecuteForWorkspace = true;
    const view = renderWorkspace(() => useWorkspacePermissions(), {
      workspaceName: 'team-a',
    });
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(view.result.current.value).toEqual({
      ...NONE,
      canRunDags: true,
      canExecuteForWorkspace: true,
    });
  });

  it('gives the workspace name to the workspace gates', async () => {
    const view = renderWorkspace(() => useWorkspacePermissions(), {
      workspaceName: 'team-a',
    });
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(h.workspaceArgs).toContainEqual(['write', 'team-a']);
    expect(h.workspaceArgs).toContainEqual(['execute', 'team-a']);
    expect(
      h.workspaceArgs.every((args) => (args as unknown[])[1] === 'team-a')
    ).toBe(true);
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
      canExecuteForWorkspace: true,
      isAdmin: true,
    });
  });

  // A run whose workflow file is gone has no workflow to take the workspace
  // from; the run records the one it ran in.
  it('checks the run of a missing file in the workspace it ran in', async () => {
    const view = renderWorkspace(() => useWorkspacePermissions(), {
      standaloneRun: run('run-9', undefined, undefined, {
        workspace: 'team-b',
      }),
    });
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(h.workspaceArgs).toContainEqual(['execute', 'team-b']);
  });

  // The webhook gate describes the local server. On a remote node the
  // webhook read can answer 401, and a 401 signs the user out.
  it('denies webhook management on a remote node', async () => {
    Object.assign(h.gates, {
      canManageWebhooks: true,
      canManageProfiles: true,
    });
    h.remoteNode = 'node-b';
    const view = renderWorkspace(() => useWorkspacePermissions(), {
      workspaceName: 'team-a',
    });
    await waitFor(() => expect(view.result.current?.value).toBeDefined());
    expect(view.result.current.value).toEqual({
      ...NONE,
      canManageProfiles: true,
    });
  });
});
