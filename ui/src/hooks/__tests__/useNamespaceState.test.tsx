// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import type { Namespace } from '@/lib/namespace';
import { useNamespaceState } from '../useNamespaceState';

const clientGET = vi.hoisted(() => vi.fn());
// The app's client is stable across renders.
const client = vi.hoisted(() => ({ GET: clientGET }));

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
}));

function namespace(
  name: string,
  state: Namespace['state'] = NamespaceState.active
): Namespace {
  return {
    name,
    displayName: name.toUpperCase(),
    createdAt: '2026-01-01T00:00:00Z',
    state,
    role: UserRole.viewer,
  };
}

function listed(...namespaces: Namespace[]) {
  return { data: { namespaces }, response: { status: 200 } };
}

function renderState(enabled = true, remoteNode = 'local') {
  return renderHook(() =>
    useNamespaceState({ enabled, remoteNode, canFetch: true })
  );
}

describe('useNamespaceState', () => {
  beforeEach(() => {
    clientGET.mockReset();
  });

  afterEach(() => {
    localStorage.clear();
    window.history.replaceState(null, '', '/');
  });

  it('selects the namespace selected last when the user still sees it', async () => {
    localStorage.setItem('dagu-selected-namespace', 'infra');
    clientGET.mockResolvedValue(
      listed(
        namespace('default'),
        namespace('infra'),
        namespace('old', NamespaceState.deleting)
      )
    );
    const { result } = renderState();

    // The requests address it before the list answers too.
    expect(result.current.namespace).toBe('infra');
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.namespace).toBe('infra');
    expect(result.current.namespaces.map((item) => item.name)).toEqual([
      'default',
      'infra',
    ]);
  });

  it('selects the first namespace when the user cannot see the one selected last', async () => {
    localStorage.setItem('dagu-selected-namespace', 'gone');
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result } = renderState();

    await waitFor(() => expect(result.current.namespace).toBe('default'));
  });

  // A release with projects kept the selection under its own key.
  it('selects the namespace that a release with projects kept', async () => {
    localStorage.setItem('dagu-selected-project', 'infra');
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result } = renderState();

    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.namespace).toBe('infra');
    expect(localStorage.getItem('dagu-selected-namespace')).toBe('infra');
  });

  it('selects the namespace a link names', async () => {
    window.history.replaceState(null, '', '/dags/etl?namespace=INFRA');
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result } = renderState();

    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.namespace).toBe('infra');
  });

  // Links of releases with projects name the namespace project.
  it('selects the namespace a link of a release with projects names', async () => {
    window.history.replaceState(null, '', '/dags/etl?project=infra');
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result } = renderState();

    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.namespace).toBe('infra');
  });

  // The link may name a namespace the user cannot see.
  it('keeps the selection of the last visit for a link', async () => {
    localStorage.setItem('dagu-selected-namespace', 'infra');
    window.history.replaceState(null, '', '/dags/etl?namespace=missing');
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result } = renderState();

    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.namespace).toBe('infra');
    expect(localStorage.getItem('dagu-selected-namespace')).toBe('infra');
  });

  it('keeps a selection for the next page', async () => {
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result } = renderState();
    await waitFor(() => expect(result.current.loaded).toBe(true));

    act(() => result.current.selectNamespace('infra'));
    expect(result.current.namespace).toBe('infra');
    expect(localStorage.getItem('dagu-selected-namespace')).toBe('infra');
  });

  it('turns namespaces off for a node that answers that they are off', async () => {
    clientGET.mockResolvedValue({
      error: { message: 'not found' },
      response: { status: 404 },
    });
    const { result } = renderState();

    await waitFor(() => expect(result.current.enabled).toBe(false));
    expect(result.current.namespace).toBe('');
  });

  // Only a local admin may list a remote node's namespaces.
  it('works without namespaces on a remote node that refuses the list', async () => {
    localStorage.setItem('dagu-selected-namespace', 'infra');
    clientGET.mockResolvedValue({
      error: { message: 'forbidden' },
      response: { status: 403 },
    });
    const { result } = renderState(true, 'edge');

    await waitFor(() => expect(result.current.enabled).toBe(false));
    expect(result.current.namespace).toBe('');
    expect(result.current.error).toBeNull();
  });

  // A remote node of a release with projects lists them under projects.
  it('reads the list of a remote node that names it projects', async () => {
    clientGET.mockResolvedValue({
      data: { projects: [namespace('default'), namespace('infra')] },
      response: { status: 200 },
    });
    const { result } = renderState(true, 'edge');

    await waitFor(() => expect(result.current.namespaces).toHaveLength(2));
    expect(result.current.error).toBeNull();
  });

  // Another user may sign in on the same page.
  it('drops the list when the user signs out', async () => {
    clientGET.mockResolvedValue(
      listed(namespace('default'), namespace('infra'))
    );
    const { result, rerender } = renderHook(
      ({ canFetch }) =>
        useNamespaceState({ enabled: true, remoteNode: 'local', canFetch }),
      { initialProps: { canFetch: true } }
    );
    await waitFor(() => expect(result.current.namespaces).toHaveLength(2));

    rerender({ canFetch: false });
    expect(result.current.namespaces).toEqual([]);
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

    clientGET.mockResolvedValue(listed(namespace('default')));
    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.error).toBeNull());
    expect(result.current.namespaces).toHaveLength(1);
  });

  it('reads nothing while the server has namespaces off', () => {
    const { result } = renderState(false);
    expect(result.current.enabled).toBe(false);
    expect(result.current.namespace).toBe('');
    expect(clientGET).not.toHaveBeenCalled();
  });
});
