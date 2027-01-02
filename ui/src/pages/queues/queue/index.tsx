// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ArrowLeft,
  CheckCircle2,
  Layers,
  RefreshCw,
  Trash2,
} from 'lucide-react';
import React from 'react';
import { Link, useParams } from 'react-router-dom';
import { components, QueueType, RunBackfillFilter } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { RefreshButton } from '@/components/ui/refresh-button';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useConfig } from '@/contexts/ConfigContext';
import { PeekHost } from '@/features/peek/PeekHost';
import {
  usePeekOrOpen,
  usePeekSequence,
  useRevealShownRow,
} from '@/features/peek/usePeekOrOpen';
import {
  ServiceDAGStateBadge,
  ServiceDAGStatusText,
} from '@/features/service-dags/components/ServiceDAGState';
import {
  idleServiceDAGQueue,
  ownsQueue,
} from '@/features/queues/lib/serviceDAGQueue';
import { useServiceDAGs } from '@/features/service-dags/hooks/useServiceDAGs';
import { formatQueuedCount } from '@/features/queues/components/QueueCard';
import QueueRunsTable from '@/features/queues/components/QueueRunsTable';
import RunNamespaceLabel from '@/features/queues/components/RunNamespaceLabel';
import { BackfillRunsFilter } from '@/features/backfills/components/BackfillRunsFilter';
import {
  QueueBatchResult,
  useQueueBatchDequeue,
} from '@/features/queues/hooks/useQueueBatchDequeue';
import { useQueuedItemsFeed } from '@/features/queues/hooks/useQueuedItemsFeed';
import {
  getQueueSelectionKey,
  useQueueSelection,
} from '@/features/queues/hooks/useQueueSelection';
import { otherNamespace } from '@/features/queues/lib/otherNamespace';
import { namespaceOf } from '@/lib/namespace';
import { useQuery } from '@/hooks/api';
import Title from '@/components/ui/title';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { hiddenRuns, usedSlots } from '@/features/queues/lib/hiddenRuns';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { LoadErrorState, NotFoundState } from '@/components/PageStates';
import { isNotFoundQueryError } from '@/lib/queryErrors';

function useAutoLoadMore(
  sentinelRef: React.RefObject<HTMLDivElement | null>,
  enabled: boolean,
  onLoadMore: () => void
) {
  React.useEffect(() => {
    const element = sentinelRef.current;
    if (!element || !enabled || typeof IntersectionObserver === 'undefined') {
      return;
    }

    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry?.isIntersecting) {
          onLoadMore();
        }
      },
      { threshold: 0.1 }
    );

    observer.observe(element);
    return () => observer.disconnect();
  }, [enabled, onLoadMore, sentinelRef]);
}

function decodeQueueName(rawName: string | undefined): string {
  if (!rawName) {
    return '';
  }
  try {
    return decodeURIComponent(rawName);
  } catch {
    return rawName;
  }
}

function queueRefreshToken(
  queue: components['schemas']['Queue'] | undefined
): string {
  if (!queue) {
    return '';
  }
  return JSON.stringify({
    name: queue.name,
    queuedCount: queue.queuedCount,
    running: (queue.running ?? []).map(
      (dagRun) =>
        `${dagRun.namespace ?? ''}:${dagRun.name}:${dagRun.dagRunId}:${dagRun.status}`
    ),
  });
}

function QueueDetailsPage() {
  const { t, ts } = useI18n();
  const pageNamespace = useRequestNamespace();
  const canDequeue = useConfig().permissions.runDags;
  const { name } = useParams();
  const queueName = React.useMemo(() => decodeQueueName(name), [name]);
  const appBarContext = React.useContext(AppBarContext);
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const peekOrOpen = usePeekOrOpen(remoteNode);
  const sentinelRef = React.useRef<HTMLDivElement>(null);
  const { serviceDAGs } = useServiceDAGs();

  React.useEffect(() => {
    appBarContext.setTitle(queueName ? `Queue ${queueName}` : 'Queue');
  }, [appBarContext, queueName]);

  const {
    data: fetchedQueue,
    error,
    isLoading,
    isValidating,
    mutate,
  } = useQuery(
    '/queues/{name}',
    queueName
      ? {
          params: {
            path: { name: queueName },
            query: {
              remoteNode,
            },
          },
        }
      : null,
    {
      refreshInterval: 3000,
      keepPreviousData: true,
      revalidateIfStale: false,
      revalidateOnFocus: false,
      revalidateOnReconnect: false,
    }
  );

  // A global queue that has the name of a service DAG does not belong to it.
  // The server lists a DAG queue only while a run is alive or waiting, so for a
  // service DAG that is between two runs the queue is missing, and the page
  // shows it as idle.
  const owner = serviceDAGs.find(
    (candidate) => ownsQueue(candidate) && candidate.name === queueName
  );
  const dag = fetchedQueue
    ? fetchedQueue.type === QueueType.dag_based
      ? owner
      : undefined
    : error && isNotFoundQueryError(error)
      ? owner
      : undefined;
  const queue =
    fetchedQueue ?? (dag ? idleServiceDAGQueue(dag.name) : undefined);
  const refreshToken = React.useMemo(() => queueRefreshToken(queue), [queue]);
  const mayHaveQueuedItems =
    (queue?.queuedCount ?? 0) > 0 || queue?.queuedCountCapped === true;
  const [backfillFilter, setBackfillFilter] = React.useState(
    RunBackfillFilter.all
  );
  const {
    items: queuedItems,
    error: queuedItemsError,
    hasMore,
    isLoading: isQueuedItemsLoading,
    isLoadingMore,
    loadMore,
    reload,
  } = useQueuedItemsFeed({
    enabled: mayHaveQueuedItems,
    queueName,
    refreshToken,
    backfill: backfillFilter,
  });

  const handleLoadMore = React.useCallback(() => {
    void loadMore();
  }, [loadMore]);

  useAutoLoadMore(
    sentinelRef,
    hasMore && !isLoadingMore && !queuedItemsError,
    handleLoadMore
  );

  const {
    clearSelection,
    isSelected,
    replaceSelection,
    selectAllLoaded,
    selectedCount,
    selectedRuns,
    toggleSelection,
  } = useQueueSelection(queuedItems);

  const {
    activeBatch,
    closeDialog,
    isRunning,
    openBatchDialog,
    phase,
    progress,
    submitBatchDequeue,
  } = useQueueBatchDequeue({
    onActionComplete: async () => {
      await Promise.all([mutate(), reload()]);
    },
    onReplaceSelection: replaceSelection,
    selectedRuns,
  });

  React.useEffect(() => {
    if (!canDequeue) {
      clearSelection();
      if (phase !== null) {
        closeDialog();
      }
    }
  }, [canDequeue, clearSelection, closeDialog, phase]);

  const handleRefresh = React.useCallback(async () => {
    await Promise.all([mutate(), reload()]);
  }, [mutate, reload]);

  // A run opens over the queue; the overlay steps through the queued runs.
  const handleDAGRunClick = React.useCallback(
    (
      dagRun: components['schemas']['DAGRunSummary'],
      event?: { ctrlKey?: boolean; metaKey?: boolean }
    ) => {
      peekOrOpen({ dag: dagRun.name, run: dagRun.dagRunId }, event);
    },
    [peekOrOpen]
  );
  useRevealShownRow();
  usePeekSequence(
    [...(queue?.running ?? []), ...queuedItems]
      .filter((dagRun) => !otherNamespace(dagRun, pageNamespace))
      .map((dagRun) => ({
        dag: dagRun.name,
        run: dagRun.dagRunId,
      }))
  );

  const headerCheckboxState =
    queuedItems.length === 0
      ? false
      : selectedCount === queuedItems.length
        ? true
        : selectedCount > 0
          ? 'indeterminate'
          : false;

  const selectionSummary =
    canDequeue && selectedCount > 0
      ? `${selectedCount} selected of ${queuedItems.length} loaded`
      : `${queuedItems.length} loaded`;

  const totalBatchCount = activeBatch?.snapshot.length ?? 0;
  const isDialogLocked = phase === 'running' || progress.isRefreshing;
  const isProcessing = phase === 'running' || phase === 'complete';
  const slots = queue ? usedSlots(queue) : 0;
  const hidden = queue ? hiddenRuns(queue) : 0;
  const utilization = queue?.maxConcurrency
    ? Math.round((slots / queue.maxConcurrency) * 100)
    : null;

  const renderResultDetails = (result: QueueBatchResult): React.JSX.Element => {
    if (!result.ok) {
      return <div className="mt-2 text-sm text-error">{result.error}</div>;
    }

    return (
      <div className="mt-2 text-sm text-muted-foreground">
        {result.message ?? <I18nText text={'Dequeue request accepted.'} />}
      </div>
    );
  };

  if (!queueName) {
    return (
      <div className="flex h-full items-center justify-center">
        <div className="space-y-3 text-center">
          <Layers className="mx-auto h-10 w-10 text-muted-foreground" />
          <p className="text-sm text-muted-foreground">
            <I18nText text={'Queue name is missing.'} />
          </p>
          <Button variant="outline" asChild>
            <Link to="/queues">
              <I18nText text={'Back to queues'} />
            </Link>
          </Button>
        </div>
      </div>
    );
  }

  if (error && !queue) {
    if (isNotFoundQueryError(error)) {
      return (
        <NotFoundState
          title={ts('Queue not found')}
          description={
            <I18nTemplate
              text="No queue named {name} exists."
              values={{ name: <code>{queueName}</code> }}
            />
          }
          action={{ to: '/queues', label: ts('Back to queues') }}
        />
      );
    }
    return (
      <LoadErrorState
        title={ts('Failed to load queue details')}
        error={error}
        onRetry={() => void handleRefresh()}
      />
    );
  }

  return (
    <>
      <div className="flex h-full flex-col gap-4 overflow-hidden">
        <Title>
          <I18nText text={'Queue'} />
        </Title>

        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              asChild
              className="desktop:hidden"
            >
              <Link to="/queues">
                <ArrowLeft className="h-4 w-4" />
                <I18nText text={'Back'} />
              </Link>
            </Button>
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-lg font-medium">
                {queue?.name || queueName}
              </span>
              {dag && (
                <Link
                  to={`/dags/${encodeURIComponent(dag.fileName)}`}
                  className="flex items-center gap-2 rounded-md px-1.5 py-0.5 text-sm text-muted-foreground transition-colors hover:bg-accent/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                >
                  <ServiceDAGStateBadge state={dag.state} />
                  <ServiceDAGStatusText dag={dag} />
                </Link>
              )}
            </div>
          </div>

          <PageControls className="flex items-center gap-2">
            <RefreshButton onRefresh={handleRefresh} />
          </PageControls>
        </div>

        <div className="flex flex-wrap items-baseline gap-x-5 gap-y-1 text-sm text-muted-foreground">
          <div className="flex items-baseline gap-1">
            <span className="text-lg font-light tabular-nums text-foreground">
              {isLoading && !queue ? '-' : queue?.runningCount || 0}
            </span>
            <span className="text-xs">
              <I18nText text={'running'} />
            </span>
          </div>
          <div className="flex items-baseline gap-1">
            <span className="text-lg font-light tabular-nums text-foreground">
              {isLoading && !queue
                ? '-'
                : formatQueuedCount(
                    queue?.queuedCount || 0,
                    queue?.queuedCountCapped === true
                  )}
            </span>
            <span className="text-xs">
              <I18nText text={'queued'} />
            </span>
          </div>
          {/* A service DAG has one run at a time, so capacity says nothing. */}
          {queue?.maxConcurrency && !dag && (
            <div className="flex items-baseline gap-1">
              <span className="text-lg font-light tabular-nums text-foreground">
                {slots}/{queue.maxConcurrency}
              </span>
              <span className="text-xs">
                <I18nText text={'capacity'} />
              </span>
            </div>
          )}
          {utilization !== null && !dag && (
            <div className="flex items-baseline gap-1">
              <span className="text-lg font-light tabular-nums text-foreground">
                {utilization}%
              </span>
              <span className="text-xs">
                <I18nText text={'util'} />
              </span>
            </div>
          )}
          {hidden > 0 && (
            <span className="text-xs">
              {t('common.runsInOtherNamespaces', { count: hidden })}
            </span>
          )}
          {isValidating && queue && (
            <span className="text-xs text-muted-foreground">
              <I18nText text={'Refreshing...'} />
            </span>
          )}
        </div>

        <div className="flex-1 min-h-0 overflow-auto space-y-4 pr-1">
          <section className="card-obsidian">
            <div className="border-b px-3 py-2">
              <span className="text-xs font-medium text-muted-foreground">
                <I18nText text={'Running ('} />
                {queue?.runningCount || 0})
              </span>
            </div>
            <div className="px-3 py-2 bg-muted/10">
              {queue && queue.running.length > 0 ? (
                <QueueRunsTable
                  items={queue.running}
                  onDAGRunClick={handleDAGRunClick}
                />
              ) : (
                <div className="rounded-md border border-dashed px-3 py-4 text-sm text-muted-foreground">
                  <I18nText text={'No runs are executing in this queue.'} />
                </div>
              )}
            </div>
          </section>

          <section className="card-obsidian">
            <div className="border-b px-3 py-2">
              <div className="flex flex-col gap-2 lg:flex-row lg:items-center lg:justify-between">
                <div className="flex flex-wrap items-center gap-3">
                  <span className="text-xs font-medium text-muted-foreground">
                    <I18nText text={'Queued ('} />
                    {formatQueuedCount(
                      queue?.queuedCount || 0,
                      queue?.queuedCountCapped === true
                    )}
                    )
                  </span>
                  <span className="text-xs text-muted-foreground">
                    {selectionSummary}
                  </span>
                  <BackfillRunsFilter
                    value={backfillFilter}
                    onChange={(value) => {
                      clearSelection();
                      setBackfillFilter(value);
                    }}
                    className="h-7 w-[170px] text-xs"
                  />
                </div>
                {canDequeue && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      size="sm"
                      variant="outline"
                      onClick={selectAllLoaded}
                      disabled={queuedItems.length === 0 || isRunning}
                    >
                      <I18nText text={'Select all loaded'} />
                    </Button>
                    <Button
                      size="sm"
                      variant="outline"
                      onClick={clearSelection}
                      disabled={selectedCount === 0 || isRunning}
                    >
                      <I18nText text={'Clear selection'} />
                    </Button>
                    <Button
                      size="sm"
                      onClick={openBatchDialog}
                      disabled={selectedCount === 0 || isRunning}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                      <span className="ml-1">
                        <I18nText text={'Dequeue selected'} />
                      </span>
                    </Button>
                  </div>
                )}
              </div>
            </div>

            <div className="px-3 py-2 bg-muted/10">
              {isQueuedItemsLoading && queuedItems.length === 0 ? (
                <div className="flex items-center justify-center py-8 text-sm text-muted-foreground">
                  <I18nText text={'Loading queued items...'} />
                </div>
              ) : queuedItems.length > 0 ? (
                <>
                  <QueueRunsTable
                    items={queuedItems}
                    onDAGRunClick={handleDAGRunClick}
                    selectable={canDequeue}
                    disableSelection={isRunning}
                    headerCheckboxState={headerCheckboxState}
                    isSelected={isSelected}
                    onToggleAll={(checked) => {
                      if (checked) {
                        selectAllLoaded();
                        return;
                      }
                      clearSelection();
                    }}
                    onToggleSelection={(dagRun) =>
                      toggleSelection({
                        name: dagRun.name,
                        dagRunId: dagRun.dagRunId,
                        namespace: namespaceOf(dagRun),
                      })
                    }
                    showQueuedAt
                  />

                  {queuedItemsError && (
                    <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-md border border-error/30 bg-error-muted px-3 py-2 text-sm text-error">
                      <span>{queuedItemsError}</span>
                      <Button size="sm" variant="outline" onClick={reload}>
                        <I18nText text={'Retry'} />
                      </Button>
                    </div>
                  )}

                  {isLoadingMore && (
                    <div className="mt-3 flex items-center gap-2 text-sm text-muted-foreground">
                      <RefreshCw className="h-4 w-4 animate-spin" />
                      <I18nText text={'Loading more queued items...'} />
                    </div>
                  )}

                  {hasMore && <div ref={sentinelRef} className="h-4 w-full" />}

                  {!hasMore && (
                    <div className="mt-3 text-xs text-muted-foreground">
                      <I18nText text={'End of queued items'} />
                    </div>
                  )}
                </>
              ) : mayHaveQueuedItems ? (
                <div className="space-y-3 rounded-md border border-dashed px-3 py-4 text-sm text-muted-foreground">
                  <div>
                    <I18nText
                      text={
                        'No visible queued items were returned for this queue.'
                      }
                    />
                  </div>
                  {queuedItemsError && (
                    <div className="flex flex-wrap items-center gap-2">
                      <span>{queuedItemsError}</span>
                      <Button size="sm" variant="outline" onClick={reload}>
                        <I18nText text={'Retry'} />
                      </Button>
                    </div>
                  )}
                  {!queuedItemsError && hasMore && (
                    <Button
                      size="sm"
                      variant="outline"
                      onClick={handleLoadMore}
                      disabled={isLoadingMore}
                    >
                      {isLoadingMore && (
                        <RefreshCw className="h-3.5 w-3.5 animate-spin" />
                      )}
                      {isLoadingMore ? (
                        <I18nText text={'Scanning...'} />
                      ) : (
                        <I18nText text={'Continue scanning'} />
                      )}
                    </Button>
                  )}
                </div>
              ) : (
                <div className="rounded-md border border-dashed px-3 py-4 text-sm text-muted-foreground">
                  <I18nText text={'No queued items in this queue.'} />
                </div>
              )}
            </div>
          </section>
        </div>
      </div>

      <Dialog
        open={canDequeue && phase !== null}
        onOpenChange={(open) => {
          if (!open) {
            closeDialog();
          }
        }}
      >
        <DialogContent
          hideCloseButton
          className="sm:max-w-2xl"
          onPointerDownOutside={(event) => {
            if (isDialogLocked) {
              event.preventDefault();
            }
          }}
          onEscapeKeyDown={(event) => {
            if (isDialogLocked) {
              event.preventDefault();
            }
          }}
        >
          <DialogHeader>
            <DialogTitle>
              <I18nText text={'Dequeue selected'} />
            </DialogTitle>
            <DialogDescription>
              {phase === 'confirm'
                ? ts(
                    totalBatchCount === 1
                      ? 'Submit {count} dequeue request using the existing DAG-run API.'
                      : 'Submit {count} dequeue requests using the existing DAG-run API.',
                    { count: totalBatchCount }
                  )
                : isProcessing
                  ? ts(
                      totalBatchCount === 1
                        ? 'Processing {count} request using the existing DAG-run API.'
                        : 'Processing {count} requests using the existing DAG-run API.',
                      { count: totalBatchCount }
                    )
                  : ''}
            </DialogDescription>
          </DialogHeader>

          {phase === 'confirm' && activeBatch && (
            <div className="space-y-3">
              <p className="text-sm text-foreground">
                {ts(
                  activeBatch.snapshot.length === 1
                    ? 'Do you want to dequeue {count} selected DAG run?'
                    : 'Do you want to dequeue {count} selected DAG runs?',
                  { count: activeBatch.snapshot.length }
                )}
              </p>
              <div className="max-h-56 space-y-2 overflow-y-auto rounded-md border bg-muted/20 p-3">
                {activeBatch.snapshot.map((dagRun) => (
                  <div key={getQueueSelectionKey(dagRun)} className="text-sm">
                    <div className="font-medium">
                      {dagRun.name}
                      <RunNamespaceLabel dagRun={dagRun} />
                    </div>
                    <div className="font-mono text-xs text-muted-foreground">
                      {dagRun.dagRunId}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}

          {isProcessing && activeBatch && (
            <div className="space-y-4">
              <div className="rounded-md border bg-muted/20 p-4">
                <div className="flex items-start gap-3">
                  {isDialogLocked ? (
                    <RefreshCw className="mt-0.5 h-5 w-5 animate-spin text-muted-foreground" />
                  ) : (
                    <CheckCircle2 className="mt-0.5 h-5 w-5 text-success" />
                  )}
                  <div className="min-w-0 flex-1 space-y-2">
                    <div className="text-sm font-medium text-foreground">
                      {phase === 'running' ? (
                        <I18nText text={'Submitting requests...'} />
                      ) : progress.isRefreshing ? (
                        <I18nText text={'Refreshing queue data...'} />
                      ) : (
                        <I18nText text={'Finished submitting requests'} />
                      )}
                    </div>
                    <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
                      <span className="font-mono tabular-nums">
                        {progress.processedCount}/{totalBatchCount}{' '}
                        <I18nText text={'processed'} />
                      </span>
                      <span>
                        {progress.successCount} <I18nText text={'succeeded'} />
                      </span>
                      <span>
                        {progress.skippedCount} <I18nText text={'skipped'} />
                      </span>
                      <span>
                        {progress.failureCount} <I18nText text={'failed'} />
                      </span>
                    </div>
                  </div>
                </div>
              </div>

              <div className="rounded-md border bg-muted/20 p-3">
                <div className="mb-1 text-xs font-medium text-muted-foreground">
                  <I18nText text={'Current item'} />
                </div>
                {progress.currentItem ? (
                  <>
                    <div className="font-medium">
                      {progress.currentItem.name}
                      <RunNamespaceLabel dagRun={progress.currentItem} />
                    </div>
                    <div className="font-mono text-xs text-muted-foreground">
                      {progress.currentItem.dagRunId}
                    </div>
                  </>
                ) : (
                  <div className="text-sm text-muted-foreground">
                    {progress.isRefreshing ? (
                      <I18nText text={'Refreshing the queue detail page'} />
                    ) : (
                      <I18nText text={'All requests have been submitted'} />
                    )}
                  </div>
                )}
              </div>

              {progress.refreshError && (
                <div className="rounded-md border border-error/30 bg-error-muted p-3 text-sm text-error">
                  {progress.refreshError}
                </div>
              )}

              <div className="rounded-md border">
                <div className="border-b px-3 py-2 text-xs font-medium text-muted-foreground">
                  <I18nText text={'Results'} />
                </div>
                <div className="min-h-40 max-h-[45vh] space-y-3 overflow-y-auto p-3">
                  {progress.results.length === 0 ? (
                    <div className="flex min-h-32 items-center justify-center text-sm text-muted-foreground">
                      <I18nText
                        text={
                          'Results will appear here as each request finishes.'
                        }
                      />
                    </div>
                  ) : (
                    progress.results.map((result, index) => (
                      <div
                        key={`${result.name}-${result.dagRunId}-${index}`}
                        className="rounded-md border p-3"
                      >
                        <div className="flex items-start justify-between gap-3">
                          <div className="min-w-0">
                            <div className="font-medium">
                              {result.name}
                              <RunNamespaceLabel dagRun={result} />
                            </div>
                            <div className="font-mono text-xs text-muted-foreground">
                              {result.dagRunId}
                            </div>
                          </div>
                          <div
                            className={
                              result.ok
                                ? 'text-xs font-medium text-success'
                                : 'text-xs font-medium text-error'
                            }
                          >
                            {result.ok ? (
                              result.skipped ? (
                                <I18nText text={'Skipped'} />
                              ) : (
                                <I18nText text={'Succeeded'} />
                              )
                            ) : (
                              <I18nText text={'Failed'} />
                            )}
                          </div>
                        </div>
                        {renderResultDetails(result)}
                      </div>
                    ))
                  )}
                </div>
              </div>
            </div>
          )}

          <DialogFooter>
            {canDequeue && phase === 'confirm' && activeBatch && (
              <>
                <Button variant="outline" onClick={closeDialog}>
                  <I18nText text={'Cancel'} />
                </Button>
                <Button onClick={submitBatchDequeue}>
                  {ts(
                    activeBatch.snapshot.length === 1
                      ? 'Dequeue {count} Run'
                      : 'Dequeue {count} Runs',
                    { count: activeBatch.snapshot.length }
                  )}
                </Button>
              </>
            )}
            {(phase === 'running' || progress.isRefreshing) && (
              <Button disabled>
                <RefreshCw className="mr-2 h-4 w-4 animate-spin" />
                {phase === 'running' ? (
                  <I18nText text={'Submitting...'} />
                ) : (
                  <I18nText text={'Refreshing...'} />
                )}
              </Button>
            )}
            {phase === 'complete' && !progress.isRefreshing && (
              <Button variant="outline" onClick={closeDialog}>
                <I18nText text={'Close'} />
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}

function QueueDetails() {
  return (
    <PeekHost>
      <QueueDetailsPage />
    </PeekHost>
  );
}

export default QueueDetails;
