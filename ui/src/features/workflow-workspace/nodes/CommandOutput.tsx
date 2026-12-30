// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef, useState, type ReactNode } from 'react';
import {
  NodeRunStatus,
  NodeStatus,
  Stream,
  type components,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import NodeStatusChip from '@/features/dags/components/common/NodeStatusChip';
import StepLog from '@/features/dags/components/dag-execution/StepLog';
import { isSubDAGRun } from '@/features/dags/hooks/useStepLogQuery';
import { useStepLogTail } from '@/features/dags/hooks/useStepLogTail';
import { useQuery } from '@/hooks/api';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';
import { AnsiLine } from '@/lib/ansi';
import { isActiveNodeStatus, isUnstartedNodeStatus } from '@/lib/status-utils';
import { nodesByStep } from '../data/runFacts';
import type { ApiDAGRunDetails, ApiNode } from '../data/types';
import { NODE_RUN_STATUS, useNodeRuns } from './nodeRuns';

// Only the visible page reads child details and log tails, even for 1,000 hosts.
const PAGE_SIZE = 4;
const TAIL_LINES = 20;
type NodeRun = components['schemas']['NodeRun'];
type Source = { details: ApiDAGRunDetails; node: ApiNode };

function chooseStep(nodes: ApiNode[], selected?: string) {
  return (
    nodes.find((n) => n.step.name === selected) ??
    nodes.find(
      (n) => n.status === NodeStatus.Failed || n.status === NodeStatus.Rejected
    ) ??
    nodes.find((n) => isActiveNodeStatus(n.status)) ??
    nodes.find((n) => n.nodeRuns) ??
    nodes.find(
      (n) => n.status !== NodeStatus.Skipped && !isUnstartedNodeStatus(n.status)
    ) ??
    nodes[0]
  );
}

function StepSelect({
  nodes,
  current,
  select,
}: {
  nodes: ApiNode[];
  current: ApiNode;
  select: (name: string) => void;
}) {
  const { ts } = useI18n();
  if (nodes.length === 1)
    return (
      <span className="truncate text-xs font-medium">{current.step.name}</span>
    );
  return (
    <select
      className="h-7 max-w-52 rounded border bg-background px-2 text-xs"
      value={current.step.name}
      aria-label={ts('Step')}
      onChange={(e) => select(e.target.value)}
    >
      {nodes.map((n) => (
        <option key={n.step.name} value={n.step.name}>
          {n.step.name}
        </option>
      ))}
    </select>
  );
}

/** The original scheduler or summary log remains available in the same pane. */
export function CommandOutput({
  details,
  fixedStep,
  children,
  preferRaw = false,
}: {
  details: ApiDAGRunDetails;
  fixedStep?: ApiNode;
  children: ReactNode;
  preferRaw?: boolean;
}) {
  const { ts } = useI18n();
  const [raw, setRaw] = useState(preferRaw);
  const [selected, setSelected] = useState<string>();
  const steps = fixedStep
    ? [fixedStep]
    : [...nodesByStep(details).values()].filter(
        (n) => n.nodeRuns || n.stdout || n.stderr
      );
  const node = chooseStep(steps, selected);
  if (!node) return <>{children}</>;
  return (
    <section className="flex h-full min-h-0 flex-col">
      <div className="flex shrink-0 flex-wrap items-center gap-1 border-b px-2 py-1">
        <Button
          type="button"
          variant={raw ? 'ghost' : 'secondary'}
          size="xs"
          aria-pressed={!raw}
          onClick={() => setRaw(false)}
        >
          {ts('Command output')}
        </Button>
        <Button
          type="button"
          variant={raw ? 'secondary' : 'ghost'}
          size="xs"
          aria-pressed={raw}
          onClick={() => setRaw(true)}
        >
          {ts(fixedStep ? 'Step summary' : 'Scheduler log')}
        </Button>
        {!raw && !fixedStep && (
          <StepSelect nodes={steps} current={node} select={setSelected} />
        )}
      </div>
      {raw ? (
        <div className="min-h-0 flex-1">{children}</div>
      ) : (
        <div key={node.step.name} className="min-h-0 flex-1 overflow-auto p-2">
          {node.nodeRuns ? (
            <Hosts details={details} node={node} />
          ) : (
            <Tail details={details} node={node} />
          )}
        </div>
      )}
    </section>
  );
}

function Hosts({ details, node }: Source) {
  const { ts } = useI18n();
  const [failedOnly, setFailedOnly] = useState(false);
  const [page, setPage] = useState(1);
  const [search, setSearch] = useState('');
  const name = useDebouncedValue(search.trim(), 250);
  const { data, error, mutate } = useNodeRuns(details, {
    failedOnly,
    page,
    perPage: PAGE_SIZE,
    step: node.step.name,
    node: name || undefined,
  });
  const pages = data?.pagination.totalPages;
  useEffect(() => {
    if (pages !== undefined && page > Math.max(1, pages))
      setPage(Math.max(1, pages));
  }, [page, pages]);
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
        {pages !== undefined && pages > 1 && (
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
            {page} / {pages}
            <Button
              type="button"
              size="xs"
              variant="outline"
              disabled={page >= pages}
              onClick={() => setPage(page + 1)}
            >
              {ts('Next')}
            </Button>
          </div>
        )}
      </div>
      {error ? (
        <button
          type="button"
          onClick={() => void mutate()}
          className="text-destructive"
        >
          {ts('Could not load the node runs.')} {ts('Retry')}
        </button>
      ) : !data ? (
        <p>{ts('Loading node runs...')}</p>
      ) : !data.items.length ? (
        <p>{ts('No nodes found')}</p>
      ) : (
        data.items.map((row) => {
          const run = row.runs.find((r) => r.step === node.step.name);
          if (!run) return null;
          const readable =
            run.dagRunId &&
            run.status !== NodeRunStatus.disabled &&
            run.status !== NodeRunStatus.removed &&
            run.status !== NodeRunStatus.not_started;
          return (
            <section
              key={row.node + ':' + run.dagRunId}
              aria-label={row.node}
              className="rounded border"
            >
              <header className="flex items-center gap-2 bg-muted/50 px-2 py-1">
                <span className="break-all font-mono font-semibold">
                  {row.node}
                </span>
                <NodeStatusChip status={NODE_RUN_STATUS[run.status]} size="sm">
                  {run.status}
                </NodeStatusChip>
                {run.failedStep && (
                  <span className="text-destructive">
                    {ts('Failed at {step}', { step: run.failedStep })}
                  </span>
                )}
              </header>
              {readable && <ChildOutput parent={details} run={run} />}
            </section>
          );
        })
      )}
    </div>
  );
}

function ChildOutput({
  parent,
  run,
}: {
  parent: ApiDAGRunDetails;
  run: NodeRun;
}) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const sub = isSubDAGRun(parent);
  const [selected, setSelected] = useState<string>();
  const live = run.status === NodeRunStatus.running;
  const { data, error, mutate } = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}',
    {
      params: {
        path: {
          name: sub ? parent.rootDAGRunName! : parent.name,
          dagRunId: sub ? parent.rootDAGRunId! : parent.dagRunId,
          subDAGRunId: run.dagRunId!,
        },
        query: { remoteNode },
      },
    },
    {
      // A command child has one step. Its parent already reports its status.
      refreshInterval: (latest) =>
        live && latest?.dagRunDetails?.nodes?.length !== 1 ? 3000 : 0,
      revalidateOnFocus: false,
      shouldRetryOnError: live,
    }
  );
  // The child can finish between two reads. Fetch its final step statuses
  // before choosing a failed step or stopping the log tail.
  const wasLive = useRef(live);
  useEffect(() => {
    if (wasLive.current && !live) void mutate();
    wasLive.current = live;
  }, [live, mutate]);
  const details = data?.dagRunDetails;
  const nodes = details?.nodes ?? [];
  const node = chooseStep(nodes, selected ?? run.failedStep);
  if (error)
    return (
      <button
        type="button"
        className="p-2 text-destructive"
        onClick={() => void mutate()}
      >
        {ts('Failed to load DAG run details')} {ts('Retry')}
      </button>
    );
  if (!details || !node)
    return (
      <p className="p-2 text-muted-foreground">
        {details?.error || ts(details ? 'No output recorded.' : 'Loading...')}
      </p>
    );
  return (
    <div className="p-2">
      {nodes.length > 1 && (
        <StepSelect nodes={nodes} current={node} select={setSelected} />
      )}
      <Tail
        key={node.step.name}
        details={details}
        node={node}
        live={live && (nodes.length === 1 || isActiveNodeStatus(node.status))}
      />
    </div>
  );
}

function Tail({
  details,
  node,
  live = isActiveNodeStatus(node.status),
}: Source & { live?: boolean }) {
  const { ts } = useI18n();
  const [full, setFull] = useState(false);
  const source = {
    dagName: details.name,
    dagRunId: details.dagRunId,
    stepName: node.step.name,
    dagRun: details,
  };
  const options = { live, tail: TAIL_LINES, enabled: !full };
  const out = useStepLogTail(source, { ...options, stream: Stream.stdout });
  const err = useStepLogTail(source, { ...options, stream: Stream.stderr });
  return (
    <div className="space-y-1 text-xs">
      <div className="flex items-center justify-between gap-1">
        <span className="text-muted-foreground">
          {full
            ? ts('Full log')
            : ts('Last {count} lines per stream', { count: TAIL_LINES })}
        </span>
        <Button
          type="button"
          size="xs"
          variant="ghost"
          aria-expanded={full}
          onClick={() => setFull(!full)}
        >
          {ts(full ? 'Collapse' : 'Full log')}
        </Button>
      </div>
      {node.error && (
        <p className="break-words text-destructive">{node.error}</p>
      )}
      {full ? (
        <div className="h-96">
          <StepLog
            {...source}
            node={node}
            status={live ? NodeStatus.Running : node.status}
          />
        </div>
      ) : (
        <div className="rounded bg-muted/40 px-2 py-1 font-mono leading-5">
          {(
            [
              ['stdout', out],
              ['stderr', err],
            ] as const
          ).map(([stream, log]) =>
            log.error ? (
              <button
                type="button"
                className="block text-destructive"
                key={stream}
                onClick={log.retry}
              >
                {stream} · {ts('Retry')}
              </button>
            ) : log.data?.content ? (
              <div key={stream} className="flex items-start gap-2">
                <span
                  className={
                    stream === 'stderr'
                      ? 'text-destructive'
                      : 'text-muted-foreground'
                  }
                >
                  {stream}
                </span>
                <pre className="min-w-0 flex-1 whitespace-pre-wrap break-all">
                  <AnsiLine text={log.data.content} />
                </pre>
              </div>
            ) : null
          )}
          {!out.data?.content &&
            !err.data?.content &&
            !out.error &&
            !err.error && (
              <span className="text-muted-foreground">
                {ts(
                  out.isLoading || err.isLoading
                    ? 'Loading...'
                    : 'No output recorded.'
                )}
              </span>
            )}
        </div>
      )}
    </div>
  );
}
