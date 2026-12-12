// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { useWikiPageMutations } from '../useWikiPageMutations';

const mocks = vi.hoisted(() => ({
  client: {
    DELETE: vi.fn(),
    POST: vi.fn(),
  },
  closeTab: vi.fn(),
  updateTab: vi.fn(),
  tabs: [] as Array<{
    id: string;
    wikiPagePath: string;
    title: string;
  }>,
  unsavedTabIds: new Set<string>(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => mocks.client,
}));

vi.mock('@/contexts/WikiPageTabContext', () => ({
  useWikiPageTabContext: () => ({
    tabs: mocks.tabs,
    unsavedTabIds: mocks.unsavedTabIds,
    closeTab: mocks.closeTab,
    updateTab: mocks.updateTab,
  }),
}));

describe('useWikiPageMutations', () => {
  const revalidateTree = vi.fn();

  beforeEach(() => {
    vi.resetAllMocks();
    mocks.tabs = [];
    mocks.unsavedTabIds = new Set();
  });

  it('updates only tabs beneath a renamed path', async () => {
    mocks.tabs = [
      {
        id: 'parent',
        wikiPagePath: 'guides',
        title: 'guides',
      },
      {
        id: 'child',
        wikiPagePath: 'guides/runbook',
        title: 'runbook',
      },
      {
        id: 'sibling',
        wikiPagePath: 'guides-archive/runbook',
        title: 'runbook',
      },
    ];
    mocks.client.POST.mockResolvedValue({ error: undefined });

    const { result } = renderHook(() =>
      useWikiPageMutations({ remoteNode: 'local', revalidateTree })
    );

    await act(async () => {
      expect(
        await result.current.changePath({
          oldPath: 'guides',
          newPath: 'manuals',
          failureMessage: 'rename failed',
        })
      ).toBeNull();
    });

    expect(mocks.updateTab).toHaveBeenCalledTimes(2);
    expect(mocks.updateTab).toHaveBeenCalledWith('parent', {
      wikiPagePath: 'manuals',
      title: 'manuals',
    });
    expect(mocks.updateTab).toHaveBeenCalledWith('child', {
      wikiPagePath: 'manuals/runbook',
      title: 'runbook',
    });
    expect(revalidateTree).toHaveBeenCalledOnce();
  });

  it('closes only tabs beneath a deleted path', async () => {
    mocks.tabs = [
      {
        id: 'deleted',
        wikiPagePath: 'guides/runbook',
        title: 'runbook',
      },
      {
        id: 'kept',
        wikiPagePath: 'notes',
        title: 'notes',
      },
    ];
    mocks.client.DELETE.mockResolvedValue({ error: undefined });

    const { result } = renderHook(() =>
      useWikiPageMutations({ remoteNode: 'local', revalidateTree })
    );

    await act(async () => {
      expect(await result.current.deletePath('guides')).toBeNull();
    });

    expect(mocks.closeTab).toHaveBeenCalledOnce();
    expect(mocks.closeTab).toHaveBeenCalledWith('deleted');
  });

  it('deletes a batch in one request and closes the deleted tabs', async () => {
    mocks.tabs = [
      {
        id: 'readme-tab',
        wikiPagePath: 'readme',
        title: 'readme',
      },
      {
        id: 'runbook-tab',
        wikiPagePath: 'ops/runbooks/deploy',
        title: 'deploy',
      },
    ];
    mocks.client.POST.mockResolvedValueOnce({
      data: { deleted: ['readme', 'ops/runbooks'], failed: [] },
      error: undefined,
    });

    const { result } = renderHook(() =>
      useWikiPageMutations({ remoteNode: 'local', revalidateTree })
    );

    await act(async () => {
      await expect(
        result.current.deleteBatch(['readme', 'ops/runbooks'])
      ).resolves.toEqual({ deletedCount: 2, failedCount: 0 });
    });

    expect(mocks.client.POST).toHaveBeenCalledOnce();
    expect(mocks.client.POST).toHaveBeenCalledWith('/wiki/delete-batch', {
      params: { query: { remoteNode: 'local' } },
      body: { paths: ['readme', 'ops/runbooks'] },
    });
    expect(mocks.closeTab).toHaveBeenCalledWith('readme-tab');
    expect(mocks.closeTab).toHaveBeenCalledWith('runbook-tab');
  });

  it('counts every path as failed when the batch request rejects', async () => {
    mocks.client.POST.mockRejectedValueOnce(new Error('network error'));

    const { result } = renderHook(() =>
      useWikiPageMutations({ remoteNode: 'local', revalidateTree })
    );

    await act(async () => {
      await expect(
        result.current.deleteBatch(['readme', 'runbooks'])
      ).resolves.toEqual({ deletedCount: 0, failedCount: 2 });
    });

    expect(revalidateTree).toHaveBeenCalledOnce();
  });
});
