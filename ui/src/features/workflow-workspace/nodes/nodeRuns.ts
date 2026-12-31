// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef } from 'react';
import { NodeRunStatus, NodeStatus, type components } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { isSubDAGRun } from '@/features/dags/hooks/useStepLogQuery';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import type { ApiDAGRunDetails } from '../data/types';
import { stepsWithNodeRuns } from '../data/runFacts';

type NodeRun = components['schemas']['NodeRun'];
type NodeRunList = components['schemas']['NodeRunList'];

/** The run of one step on one host. */
export type HostRun = { host: string; run: NodeRun };

export const NODE_RUNS_PER_PAGE = 50;

/** The largest page that the server gives. */
const MAX_NODE_RUNS_PER_PAGE = 200;

/**
 * The step status a node run reads as. A disabled or removed node reads as
 * skipped.
 */
export const NODE_RUN_STATUS: Record<NodeRunStatus, NodeStatus> = {
  [NodeRunStatus.not_started]: NodeStatus.NotStarted,
  [NodeRunStatus.running]: NodeStatus.Running,
  [NodeRunStatus.waiting]: NodeStatus.Waiting,
  [NodeRunStatus.succeeded]: NodeStatus.Success,
  [NodeRunStatus.partially_succeeded]: NodeStatus.PartialSuccess,
  [NodeRunStatus.failed]: NodeStatus.Failed,
  [NodeRunStatus.aborted]: NodeStatus.Aborted,
  [NodeRunStatus.rejected]: NodeStatus.Rejected,
  [NodeRunStatus.disabled]: NodeStatus.Skipped,
  [NodeRunStatus.removed]: NodeStatus.Skipped,
};

/** Labels of the statuses of a node that did not run. */
export const NODE_RUN_LABEL: Partial<Record<NodeRunStatus, string>> = {
  [NodeRunStatus.disabled]: 'Disabled',
  [NodeRunStatus.removed]: 'Removed',
};

/** The path of the root run, under which the API has its sub-runs. */
export function rootRunPath(details: ApiDAGRunDetails): {
  name: string;
  dagRunId: string;
} {
  return isSubDAGRun(details)
    ? {
        name: details.rootDAGRunName as string,
        dagRunId: details.rootDAGRunId as string,
      }
    : { name: details.name, dagRunId: details.dagRunId };
}

/** The runs of one step in a page of node runs, in the order of the page. */
export function hostRuns(
  list: NodeRunList | undefined,
  step: string
): HostRun[] {
  return (list?.items ?? []).flatMap(({ node, runs }) => {
    const run = runs.find((r) => r.step === step);
    return run ? [{ host: node, run }] : [];
  });
}

/**
 * Reads one page of the node runs of a run, a root run or a sub-run. `step`
 * and `node` narrow it to one step and to a part of the node names. The
 * page is read again when the counts in the run details change: the details
 * follow the run live, so the page does too without polling. `enabled` false
 * reads nothing.
 */
export function useNodeRuns(
  details: ApiDAGRunDetails,
  query: {
    failedOnly: boolean;
    page: number;
    perPage?: number;
    step?: string;
    node?: string;
  },
  enabled = true
) {
  const remoteNode = useRemoteNode();
  const sub = isSubDAGRun(details);
  const path = rootRunPath(details);
  const queryParams = {
    remoteNode,
    failedOnly: query.failedOnly || undefined,
    page: query.page,
    perPage: query.perPage ?? NODE_RUNS_PER_PAGE,
    step: query.step,
    node: query.node,
  };
  const options = { keepPreviousData: true, revalidateOnFocus: false };
  const rootQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/node-runs',
    whenEnabled(enabled && !sub, { params: { query: queryParams, path } }),
    options
  );
  const subQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/node-runs',
    whenEnabled(enabled && sub, {
      params: {
        query: queryParams,
        path: { ...path, subDAGRunId: details.dagRunId },
      },
    }),
    options
  );
  const result = sub ? subQuery : rootQuery;

  const counts = JSON.stringify(
    stepsWithNodeRuns(details).map((node) => [node.step.name, node.nodeRuns])
  );
  const seen = useRef(counts);
  const { mutate } = result;
  useEffect(() => {
    if (seen.current === counts) return;
    seen.current = counts;
    void mutate();
  }, [counts, mutate]);
  return result;
}

/**
 * The number of the last page of `list`, undefined before the first read.
 * Fewer rows, such as failed ones that a retry fixed, can leave `page` past
 * it: the hook then turns to the last page.
 */
export function useLastPage(
  list: NodeRunList | undefined,
  page: number,
  setPage: (page: number) => void
): number | undefined {
  const lastPage = list ? Math.max(1, list.pagination.totalPages) : undefined;
  useEffect(() => {
    if (lastPage !== undefined && page > lastPage) setPage(lastPage);
  }, [lastPage, page, setPage]);
  return lastPage;
}

/**
 * The run of one host: `listed`, the one that a shown page has, else a read of
 * its own, so that a host off the page stays up to date. Until that read is
 * there, it is the last run known.
 */
export function useHostRun(
  details: ApiDAGRunDetails,
  step: string,
  host: string,
  listed: NodeRun | undefined
): NodeRun | undefined {
  // The filter takes a part of a name: `web-1` finds `web-10` too.
  const { data } = useNodeRuns(
    details,
    {
      failedOnly: false,
      page: 1,
      perPage: MAX_NODE_RUNS_PER_PAGE,
      step,
      node: host,
    },
    !listed
  );
  const run = listed ?? hostRuns(data, step).find((h) => h.host === host)?.run;
  const known = useRef(run);
  if (run) known.current = run;
  return known.current;
}
