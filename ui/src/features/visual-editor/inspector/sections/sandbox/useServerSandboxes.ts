// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import type { components } from '@/api/v1/schema';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import { DEFAULT_NAMESPACE_NAME } from '@/lib/namespace';

type Sandbox = components['schemas']['Sandbox'];

/**
 * The named sandboxes that the form offers: `idle` while nothing asks for
 * them.
 */
export type ServerSandboxes =
  | { state: 'idle' | 'loading' | 'failed' }
  | { state: 'ready'; sandboxes: Sandbox[] };

const READ_ONCE = { ...PREFETCH_OPTIONS, shouldRetryOnError: false } as const;

/**
 * The named sandboxes of the namespace of the page on the host of the
 * server of the node, from the list that the page Sandboxes reads, while
 * enabled. A list that a read gave stays in use, and nothing reads it
 * again; the form never polls it.
 */
export function useServerSandboxes(enabled: boolean): ServerSandboxes {
  const remoteNode = useRemoteNode();
  // Namespace names are unique without regard to case (Spec 102).
  const namespace = (
    useRequestNamespace() || DEFAULT_NAMESPACE_NAME
  ).toLowerCase();
  const { data, error } = useQuery(
    '/sandboxes',
    whenEnabled(enabled, { params: { query: { remoteNode } } }),
    READ_ONCE
  );
  return useMemo(() => {
    if (!enabled) return { state: 'idle' };
    if (data) {
      return {
        state: 'ready',
        // Those of a namespace that no longer exists, or that only the
        // host of a worker holds, belong to no namespace of the page.
        sandboxes: data.sandboxes.filter(
          (sandbox) =>
            sandbox.namespace.toLowerCase() === namespace &&
            !sandbox.deletedNamespaceId &&
            !sandbox.hostNamespaceId
        ),
      };
    }
    return { state: error ? 'failed' : 'loading' };
  }, [enabled, data, error, namespace]);
}
