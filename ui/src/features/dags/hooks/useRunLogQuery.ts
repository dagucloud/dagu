// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { SWRConfiguration } from 'swr';
import type { components } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { isSubDAGRun } from './useStepLogQuery';

/** Which run to read the log of. */
export type RunLogSource = {
  name: string;
  dagRunId: string;
  /** Full run details, used to route a sub DAG-run through its root. */
  dagRun?: components['schemas']['DAGRunDetails'];
};

/** Reads the log of a run through the route of a root or of a sub DAG-run. */
export function useRunLogQuery(
  { name, dagRunId, dagRun }: RunLogSource,
  lines: { tail?: number; offset?: number; limit?: number },
  options: SWRConfiguration,
  enabled = true
) {
  const remoteNode = useRemoteNode();
  const sub = isSubDAGRun(dagRun);
  const query = { remoteNode, ...lines };
  const subRunQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/log',
    whenEnabled(enabled && sub, {
      params: {
        query,
        path: {
          name: dagRun?.rootDAGRunName as string,
          dagRunId: dagRun?.rootDAGRunId as string,
          subDAGRunId: dagRun?.dagRunId as string,
        },
      },
    }),
    options
  );
  const runQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/log',
    whenEnabled(enabled && !sub, {
      params: { query, path: { name, dagRunId } },
    }),
    options
  );
  return sub ? subRunQuery : runQuery;
}
