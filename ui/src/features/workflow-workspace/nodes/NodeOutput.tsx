// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import { NodeRunStatus, type components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import NodeStatusChip from '@/features/dags/components/common/NodeStatusChip';
import { isSubDAGRun } from '@/features/dags/hooks/useStepLogQuery';
import { useQuery } from '@/hooks/api';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';
import { readFailure } from '@/lib/queryErrors';
import { isActiveNodeStatus } from '@/lib/status-utils';
import { nodesByStep, stepsWithLog } from '../data/runFacts';
import type { ApiDAGRunDetails, ApiNode } from '../data/types';
import { LoadFailure } from './LoadFailure';
import { NODE_RUN_LABEL, NODE_RUN_STATUS, useNodeRuns } from './nodeRuns';
import { holdOnUse, useShownStep } from './shownStep';
import { StepPicker } from './StepPicker';
import { StepTail } from './StepTail';

type NodeRun = components['schemas']['NodeRun'];

// Each host on the page reads its child run and its logs: a small page keeps
// that cost the same for a step with 1,000 hosts.
const HOSTS_PER_PAGE = 4;
const SEARCH_DELAY_MS = 250;
const CHILD_REFRESH_MS = 3000;
const CHILD_RETRY_MS = 1000;

/** The output of a step with nodes: one block for each host, failed first. */
export function NodeOutput({
  details,
  step,
}: {
  /** The run that holds the step. */
  details: ApiDAGRunDetails;
  step: ApiNode;
}) {
  const { ts } = useI18n();
  const [failedOnly, setFailedOnly] = useState(false);
  const [page, setPage] = useState(1);
  const [search, setSearch] = useState('');
  const node = useDebouncedValue(search.trim(), SEARCH_DELAY_MS);
  const { data, error, mutate } = useNodeRuns(details, {
    failedOnly,
    page,
    perPage: HOSTS_PER_PAGE,
    step: step.step.name,
    node: node || undefined,
  });
  // Fewer hosts, such as failed ones that a retry fixed, can leave the page
  // past the last one: it reads the last page instead.
  const lastPage = data ? Math.max(1, data.pagination.totalPages) : undefined;
  useEffect(() => {
    if (lastPage !== undefined && page > lastPage) setPage(lastPage);
  }, [lastPage, page]);

  return (
    <div className="space-y-2 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <Input
          type="search"
          aria-label={ts('Search nodes')}
          placeholder={ts('Search nodes')}
          className="h-7 w-40"
          value={search}
          onChange={(e) => {
            setSearch(e.target.value);
            setPage(1);
          }}
        />
        <label className="flex items-center gap-1">
          <input
            type="checkbox"
            checked={failedOnly}
            onChange={(e) => {
              setFailedOnly(e.target.checked);
              setPage(1);
            }}
          />
          {ts('Failed only')}
        </label>
        {lastPage !== undefined && lastPage > 1 && (
          <div className="ml-auto flex items-center gap-2 tabular-nums">
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={page <= 1}
              onClick={() => setPage(page - 1)}
            >
              {ts('Previous')}
            </Button>
            {page} / {lastPage}
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={page >= lastPage}
              onClick={() => setPage(page + 1)}
            >
              {ts('Next')}
            </Button>
          </div>
        )}
      </div>
      {error && (
        <LoadFailure onRetry={() => void mutate()}>
          {ts('Could not load the node runs.')}
        </LoadFailure>
      )}
      {!data && !error && <p>{ts('Loading node runs...')}</p>}
      {data?.items.length === 0 && <p>{ts('No nodes found')}</p>}
      {data?.items.map((row) => {
        const run = row.runs.find((r) => r.step === step.step.name);
        return (
          run && (
            <HostOutput
              key={`${row.node}:${run.dagRunId}`}
              parent={details}
              host={row.node}
              run={run}
            />
          )
        );
      })}
    </div>
  );
}

/** Statuses of a host whose child run, if it names one, is of an earlier attempt. */
const DID_NOT_RUN: ReadonlySet<NodeRunStatus> = new Set([
  NodeRunStatus.not_started,
  NodeRunStatus.disabled,
  NodeRunStatus.removed,
]);

function HostOutput({
  parent,
  host,
  run,
}: {
  parent: ApiDAGRunDetails;
  host: string;
  run: NodeRun;
}) {
  const { ts } = useI18n();
  return (
    <section aria-label={host} className="rounded border">
      <header className="flex items-center gap-2 bg-muted/50 px-2 py-1">
        <span className="break-all font-mono font-semibold">{host}</span>
        <NodeStatusChip status={NODE_RUN_STATUS[run.status]} size="sm">
          {NODE_RUN_LABEL[run.status] ?? run.status}
        </NodeStatusChip>
        {run.failedStep && (
          <span className="text-destructive">
            {ts('Failed at {step}', { step: run.failedStep })}
          </span>
        )}
      </header>
      {run.dagRunId && !DID_NOT_RUN.has(run.status) && (
        <ChildOutput parent={parent} run={run} childRunId={run.dagRunId} />
      )}
    </section>
  );
}

/** The output of the child run of a host, one step at a time. */
function ChildOutput({
  parent,
  run,
  childRunId,
}: {
  parent: ApiDAGRunDetails;
  run: NodeRun;
  childRunId: string;
}) {
  const { ts } = useI18n();
  const live = run.status === NodeRunStatus.running;
  const { child, failed, isLoading, reread } = useChildRun(
    parent,
    childRunId,
    live
  );
  const steps = child ? stepsWithLog(child) : [];
  const { step, pick, hold } = useShownStep(steps, run.failedStep);

  return (
    <div className="space-y-1 p-2" {...holdOnUse(hold)}>
      {failed && (
        <LoadFailure onRetry={reread}>
          {ts('Failed to load DAG run details')}
        </LoadFailure>
      )}
      {child && step ? (
        <>
          {steps.length > 1 && (
            <StepPicker steps={steps} step={step} onPick={pick} />
          )}
          <StepTail
            key={step.step.name}
            details={child}
            step={step}
            // The status of the host is newer than that of its only step.
            live={live && (isOneStep(child) || isActiveNodeStatus(step.status))}
          />
        </>
      ) : (
        !failed && (
          <p className="text-muted-foreground">
            {child?.error ||
              ts(
                isLoading
                  ? 'Loading...'
                  : live
                    ? 'Waiting for execution...'
                    : 'No output recorded.'
              )}
          </p>
        )
      )}
    </div>
  );
}

function isOneStep(details: ApiDAGRunDetails): boolean {
  return nodesByStep(details).size === 1;
}

/**
 * Reads the child run of a host. While `live`, it reads the steps again as
 * they change, except for a run of one step: once that step has its log, the
 * host's own status tells the rest.
 */
function useChildRun(
  parent: ApiDAGRunDetails,
  childRunId: string,
  live: boolean
) {
  const remoteNode = useRemoteNode();
  const sub = isSubDAGRun(parent);
  // SWR starts its timer again for a new function: one made in each render
  // would put off the next read as long as the parent run keeps changing.
  const refreshInterval = useCallback(
    (latest?: { dagRunDetails?: ApiDAGRunDetails }) => {
      const child = latest?.dagRunDetails;
      const known =
        !!child && isOneStep(child) && stepsWithLog(child).length === 1;
      return live && !known ? CHILD_REFRESH_MS : 0;
    },
    [live]
  );
  const { data, error, isLoading, mutate } = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}',
    {
      params: {
        path: {
          name: sub ? (parent.rootDAGRunName as string) : parent.name,
          dagRunId: sub ? (parent.rootDAGRunId as string) : parent.dagRunId,
          subDAGRunId: childRunId,
        },
        query: { remoteNode },
      },
    },
    {
      refreshInterval,
      revalidateOnFocus: false,
      // A host is running for a moment before its child run is recorded.
      shouldRetryOnError: live,
      errorRetryInterval: CHILD_RETRY_MS,
    }
  );
  // The host can end between two reads: the last one has the final statuses.
  const wasLive = useRef(live);
  useEffect(() => {
    if (wasLive.current && !live) void mutate();
    wasLive.current = live;
  }, [live, mutate]);
  return {
    child: data?.dagRunDetails,
    failed: !!readFailure(error),
    isLoading,
    reread: () => void mutate(),
  };
}
