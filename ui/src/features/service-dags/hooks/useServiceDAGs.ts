// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import { components, ServiceDAGState } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { sseFallbackOptions, useSSECacheSync } from '@/hooks/useSSECacheSync';
import { useServiceDAGsSSE } from '@/hooks/useServiceDAGsSSE';

type ServiceDAG = components['schemas']['ServiceDAG'];

function needsAttention(dag: ServiceDAG): boolean {
  return (
    dag.state === ServiceDAGState.failing ||
    dag.consecutiveFailures > 0 ||
    dag.state === ServiceDAGState.waiting
  );
}

/**
 * Lists the DAGs that a restart policy keeps alive, first the ones that fail or
 * wait for a person, each group in the server's order. The live stream carries
 * the list itself and sends it again only when a state changes, so a service DAG
 * that keeps running costs no traffic.
 */
export function useServiceDAGs({
  enabled = true,
}: {
  /** Off, the hook reads nothing and returns no DAG. */
  enabled?: boolean;
} = {}): {
  serviceDAGs: ServiceDAG[];
  /** The error of the latest read, as the query reports it, or null. */
  error: unknown;
} {
  // The node of the live stream, so that both reads are of the same node.
  const remoteNode = useRemoteNode();
  const sse = useServiceDAGsSSE(enabled);
  const { data, error, mutate } = useQuery(
    '/service-dags',
    enabled ? { params: { query: { remoteNode } } } : null,
    sseFallbackOptions(sse, 5000)
  );
  useSSECacheSync(sse, mutate);
  const serviceDAGs = useMemo(
    () =>
      [...(data?.dags ?? [])].sort(
        (a, b) => Number(needsAttention(b)) - Number(needsAttention(a))
      ),
    [data]
  );

  return {
    serviceDAGs,
    error: error ?? null,
  };
}
