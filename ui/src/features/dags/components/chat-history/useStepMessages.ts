// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef } from 'react';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { readFailure } from '@/lib/queryErrors';

export interface StepMessagesSource {
  dagName: string;
  dagRunId: string;
  stepName: string;
  /** Polls the messages while true. */
  isActive: boolean;
  /** Reads the messages again each time it changes. */
  refreshKey?: string;
  // For sub-DAG runs
  subDAGRunId?: string;
  rootDagName?: string;
  rootDagRunId?: string;
}

/** Reads the kept messages of a step of a root or sub DAG-run. */
export function useStepMessages({
  dagName,
  dagRunId,
  stepName,
  isActive,
  refreshKey,
  subDAGRunId,
  rootDagName,
  rootDagRunId,
}: StepMessagesSource) {
  const remoteNode = useRemoteNode();
  // Determine if this is a sub-DAG run
  const isSubDAGRun = !!subDAGRunId;
  const effectiveName = isSubDAGRun ? rootDagName || dagName : dagName;
  const effectiveRunId = isSubDAGRun ? rootDagRunId || dagRunId : dagRunId;

  // Query for regular DAG runs
  const regularQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/steps/{stepName}/messages',
    whenEnabled(!isSubDAGRun, {
      params: {
        path: { name: effectiveName, dagRunId: effectiveRunId, stepName },
        query: { remoteNode },
      },
    }),
    {
      refreshInterval: isActive ? 2000 : 0,
      revalidateOnFocus: false,
    }
  );

  // Query for sub-DAG runs
  const subDagQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/messages',
    whenEnabled(isSubDAGRun, {
      params: {
        path: {
          name: effectiveName,
          dagRunId: effectiveRunId,
          subDAGRunId: subDAGRunId || '',
          stepName,
        },
        query: { remoteNode },
      },
    }),
    {
      refreshInterval: isActive ? 2000 : 0,
      revalidateOnFocus: false,
    }
  );

  // Use the appropriate query result
  const { data, error, isLoading, isValidating, mutate } = isSubDAGRun
    ? subDagQuery
    : regularQuery;

  const readKey = useRef(refreshKey);
  useEffect(() => {
    if (readKey.current === refreshKey) return;
    readKey.current = refreshKey;
    void mutate();
  }, [refreshKey, mutate]);

  return {
    data,
    error: readFailure(error),
    isLoading,
    isValidating,
    retry: () => void mutate(),
  };
}
