// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components } from '@/api/v1/schema';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useSSE } from '@/hooks/useSSE';
import { sseFallbackOptions, useSSECacheSync } from '@/hooks/useSSECacheSync';
import { DEFAULT_NAMESPACE_NAME, findNamespace } from '@/lib/namespace';
import { useEffect, useRef } from 'react';

type ConnectionAttention = components['schemas']['ConnectionAttention'];

// Each server keeps its own connections, so the badge reads this server's.
const LOCAL_NODE = 'local';

const ATTENTION_TOPIC = '/events/connection-attention';

// The stream wakes on each connection status change. Without it, the count
// is read again at this interval while the tab is visible.
const FALLBACK_INTERVAL_MS = 60_000;

const NO_ATTENTION: ConnectionAttention = {
  needsReconnect: 0,
  refreshTokenExpiring: 0,
  workspaces: [],
};

/**
 * Returns how many connections the user can see need reconnecting, and how
 * many have a refresh token that expires within two days, with their
 * workspaces. The live stream sends it again only when it changes.
 * While another node is selected, the tab's stream is that node's, so the
 * count is polled rather than held on a second stream. While connections
 * are off, it neither streams nor reads.
 */
export function useConnectionAttention(): ConnectionAttention {
  const namespaces = useNamespaces();
  const streamLocal = useRemoteNode() === LOCAL_NODE;
  // Until the namespace list holds the selected namespace, it may be one the
  // user cannot read, such as the default namespace before the list answers.
  // The count of another node names this server's default namespace, so it
  // does not wait.
  const enabled =
    useConfig().connectionsEnabled === true &&
    (!streamLocal ||
      !namespaces.enabled ||
      findNamespace(namespaces.namespaces, namespaces.namespace) !== undefined);
  const sse = useSSE<ConnectionAttention>(
    ATTENTION_TOPIC,
    enabled && streamLocal,
    LOCAL_NODE
  );
  // The namespace selected for another node may not exist here, so while one
  // is selected the count is this server's default namespace's.
  const query = streamLocal
    ? { remoteNode: LOCAL_NODE }
    : { remoteNode: LOCAL_NODE, namespace: DEFAULT_NAMESPACE_NAME };
  const { data, mutate } = useQuery(
    '/connection-attention',
    whenEnabled(enabled, { params: { query } }),
    sseFallbackOptions(sse, FALLBACK_INTERVAL_MS)
  );
  useSSECacheSync(sse, mutate);
  return data ?? NO_ATTENTION;
}

/**
 * Calls onChange each time the live stream sends a new connection
 * attention, as when a connection is reconnected or breaks, and not for
 * the attention that it holds when it starts. It shares the stream of the
 * navigation badge, and calls nothing while the stream is down or enabled
 * is false.
 */
export function useConnectionAttentionChange(
  enabled: boolean,
  onChange: () => void
): void {
  const { data } = useSSE<ConnectionAttention>(
    ATTENTION_TOPIC,
    enabled,
    LOCAL_NODE
  );
  const seen = useRef<ConnectionAttention | null>(null);
  const latest = useRef(onChange);
  latest.current = onChange;
  useEffect(() => {
    if (!data || data === seen.current) {
      return;
    }
    const first = seen.current === null;
    seen.current = data;
    if (!first) {
      latest.current();
    }
  }, [data]);
}
