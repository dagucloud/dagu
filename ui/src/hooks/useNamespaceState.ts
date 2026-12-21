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
  /** Whether the node lists its namespaces for the user. */
  listed: boolean;
  namespaces: Namespace[];
  error: Error | null;
};

const NO_NAMESPACES: Namespace[] = [];

type Options = {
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
 * selected one. On a node that lists no namespaces for the user, requests
 * name none.
 */
export function useNamespaceState({
  remoteNode,
  canFetch,
}: Options): NamespaceContextValue {
  const client = useClient();
  const [namespace, setNamespace] = React.useState(initialNamespace);
  // The namespace selected last, for a link to a namespace the user cannot see.
  const [stored] = React.useState(getStoredNamespace);
  const [listing, setListing] = React.useState<Listing | null>(null);
  const [generation, setGeneration] = React.useState(0);

  React.useEffect(() => {
    if (!canFetch) return;
    let cancelled = false;
    const load = async () => {
      try {
        const response = await client.GET('/namespaces', {
          params: { query: { remoteNode } },
        });
        if (cancelled) return;
        // Only a local admin may list a remote node's namespaces, and a node
        // of an earlier version may list none. Requests there name no
        // namespace, which addresses the node's default namespace, and the
        // server-wide role decides, as the server checks it for a remote
        // node.
        const status = response.response.status;
        if (status === 404 || (status === 403 && remoteNode !== 'local')) {
          setListing({
            remoteNode,
            listed: false,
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
          listed: true,
          namespaces: selectableNamespaces(namespacesOf(response.data)),
          error: null,
        });
      } catch (error) {
        if (cancelled) return;
        // A failed reload keeps the namespaces read before for the node.
        setListing((previous) => ({
          remoteNode,
          listed: true,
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
  }, [canFetch, client, generation, remoteNode]);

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

  const listed = current?.listed ?? true;
  return React.useMemo(
    () => ({
      namespaces,
      loaded: !!current && !current.error,
      error: current?.error ?? null,
      namespace: listed ? selected : '',
      selectNamespace,
      refresh,
    }),
    [current, listed, namespaces, refresh, selectNamespace, selected]
  );
}
