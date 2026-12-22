// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@/hooks/api';
import { usePageVisible } from '@/hooks/usePageVisible';
import { isLiveRunStatus } from '@/lib/status-utils';
import { useDAGRunSSE } from '@/hooks/useDAGRunSSE';
import { sseFallbackOptions } from '@/hooks/useSSECacheSync';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import type { RunOverlayResult } from '../contracts';
import type { AgentRunInfo } from '../canvas/types';
import { buildAgentRunInfo } from './agentRun';
import { getSubRunQueryContext } from '@/features/dags/components/visualization/timelineItems';
import type { ApiDAGRunDetails } from '../contracts';
import { buildRunOverlay, runningParallelCall } from './runOverlay';

// Child status changes do not update the parent stream. Share TimelineChart's
// SWR key and cadence even when the dock shows a different tab.
export function useCanvasOverlay(details?: ApiDAGRunDetails) {
  const remoteNode = useRemoteNode();
  const visible = usePageVisible();
  const target =
    isLiveRunStatus(details?.status) && details?.nodes?.some(runningParallelCall)
      ? getSubRunQueryContext(details)
      : null;
  const { data } = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs',
    target
      ? {
          params: {
            path: { name: target.rootDagName, dagRunId: target.rootDagRunId },
            query: { remoteNode, parentSubDAGRunId: target.parentSubDAGRunId },
          },
        }
      : null,
    { refreshInterval: visible && target ? 3000 : 0 }
  );
  const children = target ? data?.subRuns : undefined;
  return useMemo(() => buildRunOverlay(details, children), [details, children]);
}

/** The overlay of a run, with the agent facts of an agent DAG run. */
export interface RunOverlayWithAgent extends RunOverlayResult {
  /** Set only for the run of an agent DAG. */
  agent?: AgentRunInfo;
}

const NO_RUN: RunOverlayWithAgent = {
  overlay: {},
  runId: null,
  isLoading: false,
};

/**
 * Step states of one run. `runId` may be 'latest'; the result carries the
 * resolved run ID. 'latest' resolves at each read of the query, which polls
 * only as the fallback of SSE: with SSE up, a newer run shows at the next
 * read (a remount or a revalidation). A null `runId` makes no request.
 */
export function useRunOverlay({
  dagName,
  runId,
}: {
  dagName: string;
  runId: string | null;
}): RunOverlayWithAgent {
  const remoteNode = useRemoteNode();
  const enabled = runId !== null && dagName !== '';

  // The run ID that SSE follows. 'latest' is known after the first response.
  const [queriedId, setQueriedId] = useState<string | null>(null);
  const sseRunId = runId === 'latest' ? (queriedId ?? '') : (runId ?? '');
  const sse = useDAGRunSSE(
    dagName,
    sseRunId,
    enabled && sseRunId !== '',
    remoteNode
  );

  const { data, isLoading } = useQuery(
    '/dag-runs/{name}/{dagRunId}',
    enabled
      ? {
          params: {
            path: { name: dagName, dagRunId: runId },
            query: { remoteNode },
          },
        }
      : null,
    sseFallbackOptions(sse)
  );

  const queried = enabled ? data?.dagRunDetails : undefined;
  const queriedRunId = queried?.dagRunId ?? null;
  useEffect(() => {
    setQueriedId(runId === 'latest' ? queriedRunId : null);
  }, [runId, queriedRunId]);

  const live = sse.data?.dagRunDetails;
  const useLive =
    enabled &&
    live != null &&
    live.dagRunId === sseRunId &&
    !sse.shouldUseFallback;
  const details = useLive ? live : queried;
  const overlay = useCanvasOverlay(details);
  const agent = useMemo(() => buildAgentRunInfo(details), [details]);

  if (!enabled) return NO_RUN;
  return {
    overlay,
    runId: details?.dagRunId ?? (runId === 'latest' ? null : runId),
    isLoading,
    ...(agent ? { agent } : {}),
  };
}
