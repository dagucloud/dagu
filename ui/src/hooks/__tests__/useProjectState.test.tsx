// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import type { Project } from '@/lib/project';
import { useProjectState } from '../useProjectState';

const clientGET = vi.hoisted(() => vi.fn());
// The app's client is stable across renders.
const client = vi.hoisted(() => ({ GET: clientGET }));

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
}));

function project(
  name: string,
  state: Project['state'] = NamespaceState.active
): Project {
  return {
    name,
    displayName: name.toUpperCase(),
    createdAt: '2026-01-01T00:00:00Z',
    state,
    role: UserRole.viewer,
  };
}

function listed(...projects: Project[]) {
  return { data: { namespaces: projects }, response: { status: 200 } };
}

function renderState(enabled = true, remoteNode = 'local') {
  return renderHook(() =>
    useProjectState({ enabled, remoteNode, canFetch: true })
  );
}

describe('useProjectState', () => {
  beforeEach(() => {
    clientGET.mockReset();
  });

  afterEach(() => {
    localStorage.clear();
    window.history.replaceState(null, '', '/');
  });

  it('selects the project selected last when the user still sees it', async () => {
    localStorage.setItem('dagu-selected-project', 'infra');
    clientGET.mockResolvedValue(
      listed(
        project('default'),
        project('infra'),
        project('old', NamespaceState.deleting)
      )
    );
    const { result } = renderState();

    // The requests address it before the list answers too.
    expect(result.current.project).toBe('infra');
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.project).toBe('infra');
    expect(result.current.projects.map((item) => item.name)).toEqual([
      'default',
      'infra',
    ]);
  });

  it('selects the first project when the user cannot see the one selected last', async () => {
    localStorage.setItem('dagu-selected-project', 'gone');
    clientGET.mockResolvedValue(listed(project('default'), project('infra')));
    const { result } = renderState();

    await waitFor(() => expect(result.current.project).toBe('default'));
  });

  it('selects the project a link names', async () => {
    window.history.replaceState(null, '', '/dags/etl?project=INFRA');
    clientGET.mockResolvedValue(listed(project('default'), project('infra')));
    const { result } = renderState();

    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.project).toBe('infra');
  });

  // The link may name a project the user cannot see.
  it('keeps the selection of the last visit for a link', async () => {
    localStorage.setItem('dagu-selected-project', 'infra');
    window.history.replaceState(null, '', '/dags/etl?project=missing');
    clientGET.mockResolvedValue(listed(project('default'), project('infra')));
    const { result } = renderState();

    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.project).toBe('infra');
    expect(localStorage.getItem('dagu-selected-project')).toBe('infra');
  });

  it('keeps a selection for the next page', async () => {
    clientGET.mockResolvedValue(listed(project('default'), project('infra')));
    const { result } = renderState();
    await waitFor(() => expect(result.current.loaded).toBe(true));

    act(() => result.current.selectProject('infra'));
    expect(result.current.project).toBe('infra');
    expect(localStorage.getItem('dagu-selected-project')).toBe('infra');
  });

  it('turns projects off for a node that answers that they are off', async () => {
    clientGET.mockResolvedValue({
      error: { message: 'not found' },
      response: { status: 404 },
    });
    const { result } = renderState();

    await waitFor(() => expect(result.current.enabled).toBe(false));
    expect(result.current.project).toBe('');
  });

  // Only a local admin may list a remote node's projects.
  it('works without projects on a remote node that refuses the list', async () => {
    localStorage.setItem('dagu-selected-project', 'infra');
    clientGET.mockResolvedValue({
      error: { message: 'forbidden' },
      response: { status: 403 },
    });
    const { result } = renderState(true, 'edge');

    await waitFor(() => expect(result.current.enabled).toBe(false));
    expect(result.current.project).toBe('');
    expect(result.current.error).toBeNull();
  });

  // A remote node of a release with projects lists them under projects.
  it('reads the list of a remote node that names it projects', async () => {
    clientGET.mockResolvedValue({
      data: { projects: [project('default'), project('infra')] },
      response: { status: 200 },
    });
    const { result } = renderState(true, 'edge');

    await waitFor(() => expect(result.current.projects).toHaveLength(2));
    expect(result.current.error).toBeNull();
  });

  // Another user may sign in on the same page.
  it('drops the list when the user signs out', async () => {
    clientGET.mockResolvedValue(listed(project('default'), project('infra')));
    const { result, rerender } = renderHook(
      ({ canFetch }) =>
        useProjectState({ enabled: true, remoteNode: 'local', canFetch }),
      { initialProps: { canFetch: true } }
    );
    await waitFor(() => expect(result.current.projects).toHaveLength(2));

    rerender({ canFetch: false });
    expect(result.current.projects).toEqual([]);
    expect(result.current.loaded).toBe(false);
  });

  it('reports a list that fails, and reads it again on refresh', async () => {
    clientGET.mockResolvedValueOnce({
      error: { message: 'server down' },
      response: { status: 500 },
    });
    const { result } = renderState();
    await waitFor(() =>
      expect(result.current.error?.message).toBe('server down')
    );
    expect(result.current.enabled).toBe(true);

    clientGET.mockResolvedValue(listed(project('default')));
    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.error).toBeNull());
    expect(result.current.projects).toHaveLength(1);
  });

  it('reads nothing while the server has projects off', () => {
    const { result } = renderState(false);
    expect(result.current.enabled).toBe(false);
    expect(result.current.project).toBe('');
    expect(clientGET).not.toHaveBeenCalled();
  });
});
