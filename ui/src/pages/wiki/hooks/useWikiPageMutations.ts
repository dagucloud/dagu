// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback } from 'react';
import { useWikiPageTabContext } from '@/contexts/WikiPageTabContext';
import { useClient } from '@/hooks/api';
import { wikiPageMutationHasUnsavedTabs } from '../lib/wiki-page-mutation';

type PathChange = {
  oldPath: string;
  newPath: string;
  failureMessage: string;
  revalidateOnFailure?: boolean;
};

type BatchDeleteResult = {
  deletedCount: number;
  failedCount: number;
};

function pathMatches(wikiPagePath: string, targetPath: string): boolean {
  return (
    wikiPagePath === targetPath || wikiPagePath.startsWith(`${targetPath}/`)
  );
}

export function useWikiPageMutations({
  remoteNode,
  revalidateTree,
}: {
  remoteNode: string;
  revalidateTree: () => void;
}) {
  const client = useClient();
  const { tabs, unsavedTabIds, updateTab, closeTab } = useWikiPageTabContext();

  const hasUnsavedTabs = useCallback(
    (path: string) => wikiPageMutationHasUnsavedTabs(tabs, unsavedTabIds, path),
    [tabs, unsavedTabIds]
  );

  const updateTabsAfterPathChange = useCallback(
    (oldPath: string, newPath: string) => {
      for (const tab of tabs) {
        if (pathMatches(tab.wikiPagePath, oldPath)) {
          const wikiPagePath = newPath + tab.wikiPagePath.slice(oldPath.length);
          updateTab(tab.id, {
            wikiPagePath,
            title: wikiPagePath.split('/').pop() || wikiPagePath,
          });
        }
      }
    },
    [tabs, updateTab]
  );

  const closeTabsForDeletedPaths = useCallback(
    (paths: ReadonlySet<string>) => {
      for (const tab of tabs) {
        if ([...paths].some((path) => pathMatches(tab.wikiPagePath, path))) {
          closeTab(tab.id);
        }
      }
    },
    [closeTab, tabs]
  );

  const changePath = useCallback(
    async ({
      oldPath,
      newPath,
      failureMessage,
      revalidateOnFailure = false,
    }: PathChange): Promise<string | null> => {
      try {
        const { error } = await client.POST('/wiki/page/rename', {
          params: {
            query: { remoteNode, path: oldPath },
          },
          body: { newPath },
        });
        if (error) {
          if (revalidateOnFailure) revalidateTree();
          return error.message || failureMessage;
        }
        revalidateTree();
        updateTabsAfterPathChange(oldPath, newPath);
        return null;
      } catch {
        if (revalidateOnFailure) revalidateTree();
        return failureMessage;
      }
    },
    [client, remoteNode, revalidateTree, updateTabsAfterPathChange]
  );

  const deletePath = useCallback(
    async (path: string): Promise<string | null> => {
      try {
        const { error } = await client.DELETE('/wiki/page', {
          params: {
            query: { remoteNode, path },
          },
        });
        if (error) return error.message || 'Failed to delete Wiki page';

        revalidateTree();
        closeTabsForDeletedPaths(new Set([path]));
        return null;
      } catch {
        return 'Failed to delete Wiki page';
      }
    },
    [client, closeTabsForDeletedPaths, remoteNode, revalidateTree]
  );

  const deleteBatch = useCallback(
    async (paths: string[]): Promise<BatchDeleteResult> => {
      let deletedCount = 0;
      let failedCount = 0;
      let deletedPaths = new Set<string>();
      try {
        const { data, error } = await client.POST('/wiki/delete-batch', {
          params: { query: { remoteNode } },
          body: { paths },
        });
        if (error) {
          failedCount = paths.length;
        } else {
          deletedCount = data.deleted.length;
          failedCount = data.failed?.length || 0;
          deletedPaths = new Set(data.deleted);
        }
      } catch {
        failedCount = paths.length;
      }

      revalidateTree();
      closeTabsForDeletedPaths(deletedPaths);
      return { deletedCount, failedCount };
    },
    [client, closeTabsForDeletedPaths, remoteNode, revalidateTree]
  );

  return {
    changePath,
    deleteBatch,
    deletePath,
    hasUnsavedTabs,
  };
}
