// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import type { NamespaceContextValue } from '@/contexts/NamespaceContext';
import {
  DEFAULT_NAMESPACE_NAME,
  linkedNamespace,
  findNamespace,
  getStoredNamespace,
  namespacesOf,
  persistNamespace,
  selectableNamespaces,
  type Namespace,
} from '@/lib/namespace';
import { useClient } from './api';

type Listing = {
  remoteNode: string;
  enabled: boolean;
  namespaces: Namespace[];
  error: Error | null;
};

const NO_NAMESPACES: Namespace[] = [];

type Options = {
  /** Whether the server that serves the page has namespaces on. */
  enabled: boolean;
  remoteNode: string;
  /** Whether the user is signed in, so the list can be read. */
  canFetch: boolean;
};

/**
 * The namespace a link opened the page in, or the one selected last. A link
 * is kept for the next visit only once the list shows the user sees it.
 */
function initialNamespace(): string {
  const linked = linkedNamespace(
    new URLSearchParams(window.location.search)
  )?.trim();
  return linked || getStoredNamespace() || DEFAULT_NAMESPACE_NAME;
}

/**
 * Reads the namespaces the user can see on the selected node and keeps the
 * selected one. A node that answers that namespaces are off turns them off
 * for the page, which then works with workspaces.
 */
export function useNamespaceState({
  enabled,
  remoteNode,
  canFetch,
}: Options): NamespaceContextValue {
  const client = useClient();
  const [namespace, setNamespace] = React.useState(() =>
    enabled ? initialNamespace() : ''
  );
  // The namespace selected last, for a link to a namespace the user cannot see.
  const [stored] = React.useState(() => (enabled ? getStoredNamespace() : ''));
  const [listing, setListing] = React.useState<Listing | null>(null);
  const [generation, setGeneration] = React.useState(0);

  React.useEffect(() => {
    if (!enabled || !canFetch) return;
    let cancelled = false;
    const load = async () => {
      try {
        const response = await client.GET('/namespaces', {
          params: { query: { remoteNode } },
        });
        if (cancelled) return;
        // Only a local admin may list a remote node's namespaces. For anyone
        // else the page works there as without namespaces: requests name none,
        // which addresses the node's default namespace, and the server-wide
        // role decides, as the server checks it for a remote node.
        const status = response.response.status;
        if (status === 404 || (status === 403 && remoteNode !== 'local')) {
          setListing({
            remoteNode,
            enabled: false,
            namespaces: [],
            error: null,
          });
          return;
        }
        if (response.error || !response.data) {
          throw new Error(
            response.error?.message || 'Failed to load namespaces'
          );
        }
        setListing({
          remoteNode,
          enabled: true,
          namespaces: selectableNamespaces(namespacesOf(response.data)),
          error: null,
        });
      } catch (error) {
        if (cancelled) return;
        // A failed reload keeps the namespaces read before for the node.
        setListing((previous) => ({
          remoteNode,
          enabled: true,
          namespaces:
            previous?.remoteNode === remoteNode ? previous.namespaces : [],
          error:
            error instanceof Error
              ? error
              : new Error('Failed to load namespaces'),
        }));
      }
    };
    void load();
    return () => {
      cancelled = true;
    };
  }, [canFetch, client, enabled, generation, remoteNode]);

  // A sign-out drops the list, so the next user never sees it or its roles.
  if (!canFetch && listing !== null) setListing(null);
  const current = listing?.remoteNode === remoteNode ? listing : null;
  const namespaces = current?.namespaces ?? NO_NAMESPACES;
  // Until the list answers, the requests address the linked or last
  // selected namespace. Once it does, a namespace the user cannot see gives way
  // to the one selected last, then to the first one.
  const selected =
    findNamespace(namespaces, namespace)?.name ??
    findNamespace(namespaces, stored)?.name ??
    namespaces[0]?.name ??
    namespace;

  const selectNamespace = React.useCallback((name: string) => {
    setNamespace(name);
    persistNamespace(name);
  }, []);
  const refresh = React.useCallback(() => {
    setGeneration((value) => value + 1);
  }, []);

  const on = enabled && (current?.enabled ?? true);
  return React.useMemo(
    () => ({
      enabled: on,
      namespaces,
      loaded: !!current && !current.error,
      error: current?.error ?? null,
      namespace: on ? selected : '',
      selectNamespace,
      refresh,
    }),
    [current, on, namespaces, refresh, selectNamespace, selected]
  );
}
