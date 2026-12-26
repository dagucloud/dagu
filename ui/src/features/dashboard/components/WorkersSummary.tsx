import React from 'react';
import { Activity, ChevronDown, ChevronRight, Clock } from 'lucide-react';
import type { components } from '../../../api/v1/schema';
import RelativeTime from '@/components/ui/relative-time';
import { cn } from '../../../lib/utils';
import WorkerHealth from '../../workers/components/WorkerHealth';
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

  // Calculate metrics
  const metrics = React.useMemo(() => {
    const totalWorkers = workers.length;
    const totalPollers = workers.reduce(
      (sum, w) => sum + (w.totalPollers || 0),
      0
    );
    const busyPollers = workers.reduce(
      (sum, w) => sum + (w.busyPollers || 0),
      0
    );
    const totalTasks = workers.reduce(
      (sum, w) => sum + (w.runningTasks?.length || 0),
      0
    );
    const utilization =
      totalPollers > 0 ? Math.round((busyPollers / totalPollers) * 100) : 0;

    const healthyWorkers = workers.filter((worker) => {
      if (!worker.lastHeartbeatAt) return false;
      const lastHeartbeat = new Date(worker.lastHeartbeatAt).getTime();
      const now = new Date().getTime();
      return now - lastHeartbeat < 10000;
    }).length;

    return {
      totalWorkers,
      healthyWorkers,
      totalPollers,
      busyPollers,
      totalTasks,
      utilization,
      behind: countWorkersBehind(workers),
    };
  }, [workers]);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Header with metrics. They keep a 16rem basis, so a narrow row puts
          the action below them. */}
      <div className="flex flex-shrink-0 flex-wrap items-center gap-2 border-b px-3 py-2">
        <Activity className="h-4 w-4 shrink-0 text-muted-foreground" />
        {/* Counts of a list not yet read, or not read in full, would pass for
            measured ones. */}
        <div className="flex min-w-0 flex-1 basis-64 flex-wrap items-center gap-x-5 gap-y-1 text-xs text-muted-foreground">
          {!isLoading && !errors?.length && (
            <>
              <div className="flex items-baseline gap-1">
                <span className="text-sm font-light tabular-nums text-foreground">
                  {metrics.totalWorkers}
                </span>
                <span>
                  {ts(metrics.totalWorkers === 1 ? 'worker' : 'workers')}
                </span>
                <span className="text-muted-foreground">
                  {ts('({count} up)', { count: metrics.healthyWorkers })}
                </span>
              </div>
              <div className="flex items-baseline gap-1">
                <span className="text-sm font-light tabular-nums text-foreground">
                  {metrics.busyPollers}/{metrics.totalPollers}
                </span>
                <span>
                  <I18nText text={'pollers'} />
                </span>
              </div>
              <div className="flex items-baseline gap-1">
                <span className="text-sm font-light tabular-nums text-foreground">
                  {metrics.totalTasks}
                </span>
                <span>{ts(metrics.totalTasks === 1 ? 'task' : 'tasks')}</span>
              </div>
              <div className="flex items-baseline gap-1">
                <span className="text-sm font-light tabular-nums text-foreground">
                  {metrics.utilization}%
                </span>
                <span>
                  <I18nText text={'util'} />
                </span>
              </div>
              {metrics.behind > 0 && (
                <span className="text-warning">
                  {ts('{count} on an older version', { count: metrics.behind })}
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
          // The list is a container: the Connection column shows only where
          // the list is wide enough, and a narrower list shows the connection
          // under the worker ID.
          <div className="@container divide-y">
            {workers.map((worker) => {
              const isExpanded = expandedWorkers.has(worker.id);
              const hasRunningTasks =
                worker.runningTasks && worker.runningTasks.length > 0;
              const utilization =
                worker.totalPollers > 0
                  ? Math.round((worker.busyPollers / worker.totalPollers) * 100)
                  : 0;

              return (
                <div key={worker.id}>
                  <div
                    className={cn(
                      'px-3 py-2 flex items-center gap-2 cursor-pointer hover:bg-muted/50 transition-colors text-sm',
                      isExpanded && 'bg-muted/30'
                    )}
                    onClick={() => toggleExpanded(worker.id)}
                  >
                    <div className="w-4">
                      {hasRunningTasks ? (
                        isExpanded ? (
                          <ChevronDown className="h-4 w-4 text-muted-foreground" />
                        ) : (
                          <ChevronRight className="h-4 w-4 text-muted-foreground" />
                        )
                      ) : null}
                    </div>

                    {/* Labels take at most half of this column so the ID stays visible. */}
                    <div className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
                      <div className="min-w-0 sm:flex-1">
                        {/* A long ID wraps instead of being cut, also with
                            Remove under it. */}
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                          <span className="font-mono text-sm break-all">
                            {worker.id}
                          </span>
                          <WorkerHealth healthStatus={worker.healthStatus} />
                        </div>
                        <WorkerVersion worker={worker} />
                        <div className="@5xl:hidden">
                          <WorkerConnection
                            worker={worker}
                            onAddWorker={onAddWorker}
                          />
                        </div>
                        <WorkerRemovalProgress worker={worker} />
                        <WorkerRemoveAction worker={worker} layout="inline" />
                      </div>

                      <div className="flex min-w-0 flex-wrap gap-1 sm:max-w-[50%] sm:justify-end">
                        {worker.labels &&
                          Object.entries(worker.labels)
                            .sort(
                              ([keyA], [keyB]) =>
                                Number(keyA === 'os' || keyA === 'arch') -
                                Number(keyB === 'os' || keyB === 'arch')
                            )
                            .map(([key, value]) => (
                              <span
                                key={key}
                                className="max-w-full truncate px-1.5 py-0.5 rounded text-xs font-medium bg-accent"
                                title={`${key}=${value}`}
                              >
                                {key}={value}
                              </span>
                            ))}
                      </div>
                    </div>

                    <div className="hidden w-56 min-w-0 @5xl:block">
                      <WorkerConnection
                        worker={worker}
                        onAddWorker={onAddWorker}
                      />
                    </div>

                    <div className="w-20 flex items-center gap-1">
                      <div className="flex-1 h-1 bg-muted rounded-full overflow-hidden">
                        <div
                          className="h-full transition-[width] bg-foreground/40"
                          style={{ width: `${utilization}%` }}
                        />
                      </div>
                      <span className="text-xs text-muted-foreground w-8 text-right tabular-nums">
                        {utilization}%
                      </span>
                    </div>

                    <div className="w-14 text-right text-xs text-muted-foreground">
                      {worker.runningTasks?.length || 0}/{worker.totalPollers}
                    </div>

                    <RelativeTime
                      className="text-xs text-muted-foreground w-10 text-right"
                      timestamp={worker.lastHeartbeatAt}
                      fallback="Never"
                      compact
                    />

                    <WorkerRemoveAction worker={worker} layout="column" />
                  </div>

                  {isExpanded && hasRunningTasks && (
                    <div className="bg-muted/20 border-t px-8 py-2 space-y-1">
                      {worker.runningTasks.map((task: RunningTask) => (
                        <TaskRow key={task.dagRunId} task={task} />
                      ))}
                    </div>
                  )}
                </div>
              );
            })}
            <WorkerActionsNote workers={workers} />
          </div>
        )}
      </div>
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
      className="flex items-center gap-2 p-1.5 rounded bg-background/50 cursor-pointer hover:bg-background/80 transition-colors text-xs"
      onClick={handleClick}
    >
      <Clock className="h-3 w-3 text-muted-foreground flex-shrink-0" />
      <span className="font-medium truncate">{task.dagName}</span>
      {/* Outside the name, so a long name does not cut it off. */}
      <RunNamespaceLabel dagRun={task} />
      <span className="text-muted-foreground font-mono truncate">
        {task.dagRunId}
      </span>
      <span className="text-muted-foreground ml-auto">{duration}</span>
    </div>
  );
}

export default WorkersSummary;
