// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useMemo, useSyncExternalStore } from 'react';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { outputCache, type CacheEntries, type CacheScope } from './outputCache';

/** The cache scope of a workflow on the current remote node and namespace. */
export function useCacheScope(fileName: string): CacheScope {
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  return useMemo(
    () =>
      namespace
        ? { remoteNode, namespace, fileName }
        : { remoteNode, fileName },
    [remoteNode, namespace, fileName]
  );
}

/** The cached entries of a workflow; the component renders again on a change. */
export function useOutputCacheEntries(scope: CacheScope): CacheEntries {
  const snapshot = useCallback(() => outputCache.entries(scope), [scope]);
  return useSyncExternalStore(outputCache.subscribe, snapshot, snapshot);
}
