// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { createContext, useContext, useEffect, useRef } from 'react';
import { useSearchParams } from 'react-router-dom';
import { AppBarContext } from './AppBarContext';

const RemoteNodeContext = createContext<string | undefined>(undefined);

function normalizeRemoteNode(value?: string): string | undefined {
  const normalized = value?.trim();
  return normalized ? normalized : undefined;
}

type RemoteNodeProviderProps = {
  remoteNode?: string;
  children: React.ReactNode;
};

export function RemoteNodeProvider({
  remoteNode,
  children,
}: RemoteNodeProviderProps) {
  const value = normalizeRemoteNode(remoteNode);
  return (
    <RemoteNodeContext.Provider value={value}>
      {children}
    </RemoteNodeContext.Provider>
  );
}

export function useRemoteNode(override?: string): string {
  const scopedRemoteNode = useContext(RemoteNodeContext);
  const appBarContext = useContext(AppBarContext);
  return (
    normalizeRemoteNode(override) ||
    normalizeRemoteNode(scopedRemoteNode) ||
    normalizeRemoteNode(appBarContext.selectedRemoteNode) ||
    'local'
  );
}

/**
 * The remote node a page of one node's resources works on: the one its link
 * names, or the node selected in the app bar.
 */
export function useScopedRemoteNode(): string {
  const [searchParams] = useSearchParams();
  const appBarContext = useContext(AppBarContext);
  return (
    searchParams.get('remoteNode')?.trim() ||
    appBarContext.selectedRemoteNode?.trim() ||
    'local'
  );
}

/**
 * Drops the remote node a link named once the user picks another node in
 * the app bar, so the newer choice decides which node the page works on.
 */
export function useFollowAppBarRemoteNode(): void {
  const [searchParams, setSearchParams] = useSearchParams();
  const selected = useContext(AppBarContext).selectedRemoteNode;
  const previous = useRef(selected);
  useEffect(() => {
    if (previous.current === selected) {
      return;
    }
    previous.current = selected;
    if (searchParams.has('remoteNode')) {
      const next = new URLSearchParams(searchParams);
      next.delete('remoteNode');
      setSearchParams(next, { replace: true });
    }
  }, [selected, searchParams, setSearchParams]);
}
