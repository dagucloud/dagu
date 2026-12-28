import React from 'react';
import { ChevronRight } from 'lucide-react';
import type { components } from '../../../api/v1/schema';
import RelativeTime from '@/components/ui/relative-time';
import { cn } from '../../../lib/utils';
import {
  countNotResponding,
  WorkerBadges,
} from '../../workers/components/WorkerBadges';
import {
  countWorkersBehind,
  WorkerVersion,
} from '../../workers/components/WorkerVersion';
import { WorkerConnection } from '../../workers/components/WorkerConnection';
import {
  WorkerActionsNote,
  WorkerRemovalProgress,
  WorkerRemoveAction,
} from '../../workers/components/WorkerRemoval';
import {
  AddWorker,
  AddWorkerDialog,
  useCanAddWorker,
} from '../../workers/add-worker/AddWorker';
import { useRemoteNode } from '../../../contexts/RemoteNodeContext';
import { buildRunningTaskURL } from '../../dag-runs/lib/dagRunUrls';
import { useOpenPage } from '../../dag-runs/lib/useOpenPage';
import { otherNamespace } from '../../queues/lib/otherNamespace';
import RunNamespaceLabel from '../../queues/components/RunNamespaceLabel';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { namespaceLink } from '@/lib/namespace';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';

type Worker = components['schemas']['Worker'];
type RunningTask = components['schemas']['RunningTask'];

// The columns of a wide list. A narrow one keeps the worker and its runs, and
// puts the labels and the platform under the worker ID.
const WIDE_GRID =
  '@3xl:grid-cols-[1rem_minmax(0,5fr)_minmax(0,6fr)_7rem_5rem_1.75rem]';
const GRID = cn(
  'grid grid-cols-[1rem_minmax(0,1fr)_auto_1.75rem] items-center gap-x-3 px-3',
  WIDE_GRID
);

// The labels every worker sets by itself.
const PLATFORM_LABELS = ['os', 'arch'];

interface WorkersSummaryProps {
  workers: Worker[];
  isLoading: boolean;
  errors?: string[];
}

function WorkersSummary({ workers, isLoading, errors }: WorkersSummaryProps) {
  const { ts } = useI18n();
  const [expandedWorkers, setExpandedWorkers] = React.useState<Set<string>>(
    new Set()
  );
  // A plaintext worker's line opens Add worker for the invite it needs.
  const [adding, setAdding] = React.useState(false);
  const onAddWorker = useCanAddWorker() ? () => setAdding(true) : undefined;

  const toggleExpanded = (workerId: string) => {
    setExpandedWorkers((prev) => {
      const next = new Set(prev);
      if (next.has(workerId)) {
        next.delete(workerId);
      } else {
        next.add(workerId);
      }
      return next;
    });
  };

  const running = workers.reduce((sum, w) => sum + runningCount(w), 0);
  const pollers = workers.reduce((sum, w) => sum + w.totalPollers, 0);
  const notResponding = countNotResponding(workers);
  const behind = countWorkersBehind(workers);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Header with metrics. They keep a 16rem basis, so a narrow row puts
          the action below them. */}
      <div className="flex flex-shrink-0 flex-wrap items-center gap-2 border-b px-3 py-2">
        {/* Counts of a list not yet read, or not read in full, would pass for
            measured ones. */}
        <div className="flex min-w-0 flex-1 basis-64 flex-wrap items-center gap-x-4 gap-y-1 text-sm">
          {!isLoading && !errors?.length && (
            <>
              <span>
                {workers.length}{' '}
                {ts(workers.length === 1 ? 'worker' : 'workers')}
              </span>
              <span className="text-muted-foreground">
                {ts('{running} of {total} running', {
                  running,
                  total: pollers,
                })}
              </span>
              {notResponding > 0 && (
                <span className="text-error">
                  {ts('{count} not responding', { count: notResponding })}
                </span>
              )}
              {behind > 0 && (
                <span className="text-warning">
                  {ts('{count} on an older version', { count: behind })}
                </span>
              )}
            </>
          )}
        </div>
        <div className="ml-auto flex min-w-0 flex-wrap items-center justify-end gap-2">
          <AddWorker workers={workers} refreshFailed={!!errors?.length} />
        </div>
      </div>
      {adding && (
        <AddWorkerDialog
          workers={workers}
          refreshFailed={!!errors?.length}
          onClose={() => setAdding(false)}
        />
      )}

      {/* Worker list */}
      <div className="flex min-h-0 flex-1 flex-col overflow-auto">
        {isLoading && workers.length === 0 ? (
          <div className="flex flex-1 items-center justify-center py-6 text-sm text-muted-foreground">
            <I18nText text={'Loading workers...'} />
          </div>
        ) : errors && errors.length > 0 ? (
          <div className="p-2 text-sm text-warning">
            {errors.map((err, idx) => (
              <div key={idx}>{err}</div>
            ))}
          </div>
        ) : workers.length === 0 ? (
          <div className="flex flex-1 items-center justify-center py-6 text-sm text-muted-foreground">
            <I18nText text={'No workers connected'} />
          </div>
        ) : (
          <div className="@container">
            <div
              className={cn(
                GRID,
                'sticky top-0 z-10 border-b bg-card py-1.5 text-xs text-muted-foreground'
              )}
            >
              <span className="col-start-2">
                <I18nText text="Worker" />
              </span>
              <span className="hidden @3xl:block">
                <I18nText text="Labels" />
              </span>
              <span className="hidden @3xl:block">
                <I18nText text="Platform" />
              </span>
              <span className="text-right">
                <I18nText text="Running" />
              </span>
            </div>
            <ul className="divide-y">
              {workers.map((worker) => (
                <WorkerRow
                  key={worker.id}
                  worker={worker}
                  expanded={expandedWorkers.has(worker.id)}
                  onToggle={() => toggleExpanded(worker.id)}
                  onAddWorker={onAddWorker}
                />
              ))}
            </ul>
            <WorkerActionsNote workers={workers} />
          </div>
        )}
      </div>
    </div>
  );
}

function runningCount(worker: Worker): number {
  return worker.runningTasks?.length ?? 0;
}

// WorkerRow is one line for a worker with nothing to report. What every
// healthy worker has in common shows once the row is open.
function WorkerRow({
  worker,
  expanded,
  onToggle,
  onAddWorker,
}: {
  worker: Worker;
  expanded: boolean;
  onToggle: () => void;
  onAddWorker?: () => void;
}) {
  const { ts } = useI18n();
  const running = runningCount(worker);
  const labels = Object.entries(worker.labels ?? {}).filter(
    ([key]) => !PLATFORM_LABELS.includes(key)
  );
  const platform = PLATFORM_LABELS.map((key) => worker.labels?.[key])
    .filter(Boolean)
    .join('/');

  return (
    <li>
      <div
        className={cn(
          GRID,
          'min-h-11 cursor-pointer gap-y-1 py-2 text-sm transition-colors hover:bg-muted/50',
          expanded && 'bg-muted/30'
        )}
        onClick={onToggle}
      >
        {/* The click reaches the row, which toggles. */}
        <button
          type="button"
          aria-expanded={expanded}
          aria-label={ts('Details of {name}', { name: worker.id })}
          className="rounded-sm text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <ChevronRight
            className={cn(
              'h-4 w-4 transition-transform',
              expanded && 'rotate-90'
            )}
          />
        </button>

        {/* A long ID wraps instead of being cut. */}
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <span className="break-all font-mono">{worker.id}</span>
          <WorkerBadges worker={worker} />
          <WorkerRemovalProgress worker={worker} />
        </div>

        <div className="col-span-3 col-start-2 row-start-2 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 @3xl:contents">
          <div className="flex min-w-0 flex-wrap gap-1">
            {labels.map(([key, value]) => (
              <span
                key={key}
                className="max-w-full truncate rounded bg-accent px-1.5 py-0.5 text-xs"
                title={`${key}=${value}`}
              >
                {key}={value}
              </span>
            ))}
          </div>
          <span className="min-w-0 truncate text-xs text-muted-foreground">
            {platform}
          </span>
        </div>

        <span
          className={cn(
            'text-right text-xs tabular-nums',
            running === 0 && 'text-muted-foreground'
          )}
        >
          {ts('{running} of {total}', { running, total: worker.totalPollers })}
        </span>

        <WorkerRemoveAction worker={worker} />
      </div>

      {expanded && (
        <div className="space-y-2 border-t bg-muted/20 py-2 pl-10 pr-3 text-xs">
          {running > 0 && (
            <div className="-mx-1.5">
              {worker.runningTasks.map((task) => (
                <TaskRow key={task.dagRunId} task={task} />
              ))}
            </div>
          )}
          <dl className="flex flex-wrap gap-x-8 gap-y-2">
            <Detail label="Version">
              <WorkerVersion worker={worker} />
            </Detail>
            <Detail label="Connection">
              <WorkerConnection worker={worker} onAddWorker={onAddWorker} />
            </Detail>
            <Detail label="Last heartbeat">
              <RelativeTime
                timestamp={worker.lastHeartbeatAt}
                fallback={ts('Never')}
                compact
                ago
              />
            </Detail>
          </dl>
        </div>
      )}
    </li>
  );
}

function Detail({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}) {
  return (
    <div className="flex min-w-0 gap-x-2">
      <dt className="shrink-0 text-muted-foreground">
        <I18nText text={label} />
      </dt>
      <dd className="min-w-0">{children}</dd>
    </div>
  );
}

function TaskRow({ task }: { task: RunningTask }) {
  const remoteNode = useRemoteNode();
  const openPage = useOpenPage();
  // Workers run the tasks of every namespace; one of another namespace than the
  // page's opens its run in that namespace.
  const namespace = otherNamespace(task, useRequestNamespace()) ?? '';
  const duration = React.useMemo(() => {
    if (!task.startedAt) return '';
    const start = new Date(task.startedAt).getTime();
    const now = new Date().getTime();
    const seconds = Math.floor((now - start) / 1000);

    if (seconds < 60) return `${seconds}s`;
    if (seconds < 3600) return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
    return `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;
  }, [task.startedAt]);

  // A task opens its run on the workflow page; Cmd or Ctrl opens a new tab.
  const handleClick = (e: React.MouseEvent) => {
    e.stopPropagation();
    openPage(
      namespaceLink(buildRunningTaskURL(task, remoteNode), namespace),
      e
    );
  };

  return (
    <div
      className="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 transition-colors hover:bg-muted"
      onClick={handleClick}
    >
      <span className="font-medium truncate">{task.dagName}</span>
      {/* Outside the name, so a long name does not cut it off. */}
      <RunNamespaceLabel dagRun={task} />
      <span className="text-muted-foreground font-mono truncate">
        {task.dagRunId}
      </span>
      <span className="ml-auto text-muted-foreground tabular-nums">
        {duration}
      </span>
    </div>
  );
}

export default WorkersSummary;
