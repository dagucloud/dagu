// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * ExecutionLog component displays the execution log for a DAG run.
 *
 * @module features/dags/components/dag-execution
 */
import React, {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from 'react';
import { Download, FileArchive } from 'lucide-react';
import { components, Status } from '../../../../api/v1/schema';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { RefreshButton } from '@/components/ui/refresh-button';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { downloadFile } from '@/lib/download';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useConfig } from '../../../../contexts/ConfigContext';
import { useRemoteNode } from '../../../../contexts/RemoteNodeContext';
import { useRequestNamespace } from '../../../../contexts/NamespaceContext';
import { NAMESPACE_PARAM } from '@/lib/namespace';
import { useUserPreferences } from '../../../../contexts/UserPreference';
import { useQuery } from '../../../../hooks/api';
import { whenEnabled } from '../../../../hooks/queryUtils';
import { useDAGRunLogsSSE } from '../../../../hooks/useDAGRunLogsSSE';
import { AnsiLine } from '@/lib/ansi';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { parseSchedulerLogLine } from '@/lib/scheduler-log';
import LoadingIndicator from '@/components/ui/loading-indicator';
import { ActivityLine } from './ActivityLine';
import LogPageSizeSelect from './LogPageSizeSelect';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';
import { LogChunks } from './LogChunks';
import {
  awayKeys,
  distanceFromLiveEnd,
  lineAt,
  LogOrderToggle,
  useLogOrder,
} from './LogOrderToggle';
import { LogViewModeSwitch, type LogViewMode } from './LogViewModeSwitch';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';

// Largest tail size streamed over SSE; larger page sizes fall back to REST
// polling so a live stream does not push very large payloads on every update.
const MAX_SSE_TAIL_LINES = 10000;
/** Distance from the bottom, in pixels, that still counts as following. */
const TAIL_THRESHOLD_PX = 4;

// Extended Log type with pagination fields
interface LogWithPagination {
  content: string;
  lineCount?: number;
  totalLines?: number;
  hasMore?: boolean;
  isEstimate?: boolean;
}

function calculateTotalPages(totalLines: number, pageSize: number): number {
  return Math.ceil(totalLines / pageSize);
}

/**
 * Props for the ExecutionLog component
 */
type Props = {
  /** DAG name or fileName */
  name: string;
  /** DAG-run ID of the execution */
  dagRunId: string;
  /** Full DAG-run details (optional) - used to determine if this is a sub DAG-run */
  dagRun?: components['schemas']['DAGRunDetails'];
  /**
   * Lines that ran before the run, such as the logs of the steps that it
   * reused. They scroll with the lines of the log: before them when the
   * oldest line is at the top, after them when the newest line is.
   */
  cachedLines?:
    | React.ReactNode
    | ((mode: 'activity' | 'raw') => React.ReactNode);
  /** Offers the Page View switch (default true). Without it only the tail shows. */
  pageView?: boolean;
  /** Controls of the host at the end of the toolbar, such as a link to the log page. */
  toolbarExtra?: React.ReactNode;
};

/**
 * ExecutionLog displays the log output for a DAG run
 * Fetches log data from the API and refreshes every 30 seconds
 */
function ExecutionLog({
  name,
  dagRunId,
  dagRun,
  cachedLines,
  pageView = true,
  toolbarExtra,
}: Props) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const config = useConfig();
  const { showToast } = useSimpleToast();
  const { preferences, updatePreference } = useUserPreferences();
  const [viewMode, setViewMode] = useState<LogViewMode>('tail');
  const { newestFirst, toggle: toggleOrder } = useLogOrder();
  const [pageSize, setPageSize] = useState(1000);
  const [currentPage, setCurrentPage] = useState(1);
  const [pageInput, setPageInput] = useState<number | ''>(1);
  const [jumpToLine, setJumpToLine] = useState<number | ''>('');
  const [displayMode, setDisplayMode] = useState<'activity' | 'raw'>(
    'activity'
  );

  const isRunning = dagRun?.status === Status.Running;
  const [isLiveMode, setIsLiveMode] = useState(isRunning);

  // Sync isLiveMode when run finishes
  useEffect(() => {
    if (!isRunning) {
      setIsLiveMode(false);
    }
  }, [isRunning]);

  // Following keeps the newest lines in view. Reading earlier lines pauses
  // it and holds the shown lines, since a live tail drops its oldest lines.
  const [following, setFollowing] = useState(true);
  // Lines held while reading, with the range they were read from.
  const [pausedData, setPausedData] = useState<{
    range: string;
    data: LogWithPagination;
  } | null>(null);
  // The range a reader moved through while the log was not live. There is
  // nothing to hold or resume, but their place is kept when lines change.
  const [readerAwayRange, setReaderAwayRange] = useState<string | null>(null);

  // The log stays mounted when the page moves to another run, which starts
  // again from its newest lines.
  const runKey = JSON.stringify([name, dagRunId, dagRun?.dagRunId]);
  const [shownRunKey, setShownRunKey] = useState(runKey);
  if (shownRunKey !== runKey) {
    setShownRunKey(runKey);
    setFollowing(true);
    setPausedData(null);
    setReaderAwayRange(null);
    setIsLiveMode(isRunning);
  }

  // Keep track of previous data to prevent flashing
  const [cachedData, setCachedData] = useState<LogWithPagination | null>(null);
  const [isNavigating, setIsNavigating] = useState(false);

  // Refs to track component state
  const isInitialLoad = useRef(true);
  const navigationTimeoutRef = useRef<NodeJS.Timeout | null>(null);
  const logContainerRef = useRef<HTMLDivElement>(null);

  // Determine if this is a sub dagRun - check both rootDAGRunId AND rootDAGRunName
  const isSubDAGRun =
    dagRun &&
    dagRun.rootDAGRunId &&
    dagRun.rootDAGRunName &&
    dagRun.rootDAGRunId !== dagRun.dagRunId;

  // SSE is used for tail mode with live updates (not supported for sub-DAG runs)
  const useSSE =
    viewMode === 'tail' &&
    isLiveMode &&
    !isSubDAGRun &&
    pageSize <= MAX_SSE_TAIL_LINES;
  const sseResult = useDAGRunLogsSSE(
    name,
    dagRunId,
    useSSE,
    pageSize,
    remoteNode
  );

  // Fall back to REST polling when SSE is unavailable or disconnected
  const usePolling =
    !useSSE || sseResult.shouldUseFallback || !sseResult.isConnected;

  // Build query params based on view mode
  const tail = viewMode === 'tail' ? pageSize : undefined;
  const offset =
    viewMode === 'page' ? (currentPage - 1) * pageSize + 1 : undefined;
  const limit = viewMode === 'page' ? pageSize : undefined;

  // SWR options: only poll when SSE is unavailable
  const swrOptions = React.useMemo(
    () => ({
      refreshInterval: usePolling && isLiveMode ? 2000 : 0,
      keepPreviousData: true,
      revalidateOnFocus: false,
      dedupingInterval: 1000,
    }),
    [isLiveMode, usePolling]
  );

  // Fetch sub-DAG-run log (only when isSubDAGRun is true)
  const subDAGQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/log',
    whenEnabled(!!isSubDAGRun, {
      params: {
        query: {
          remoteNode,
          tail,
          offset,
          limit,
        },
        path: {
          name: dagRun?.rootDAGRunName as string,
          dagRunId: dagRun?.rootDAGRunId as string,
          subDAGRunId: dagRun?.dagRunId as string,
        },
      },
    }),
    swrOptions
  );

  // Fetch regular DAG-run log (only when isSubDAGRun is false)
  const dagRunQuery = useQuery(
    '/dag-runs/{name}/{dagRunId}/log',
    whenEnabled(!isSubDAGRun, {
      params: {
        query: {
          remoteNode,
          tail,
          offset,
          limit,
        },
        path: {
          name,
          dagRunId,
        },
      },
    }),
    swrOptions
  );

  // Use the appropriate query based on whether this is a sub-DAG-run
  const { data, isLoading, error, mutate } = isSubDAGRun
    ? subDAGQuery
    : dagRunQuery;

  // Don't copy this object. The effect below would see a new value on every
  // render and loop forever.
  const sseLogData: LogWithPagination | null =
    useSSE && sseResult.data ? sseResult.data.schedulerLog : null;

  // The live end of the log: the bottom when the oldest line is at the top,
  // the top when the newest line is.
  const scrollToLiveEnd = useCallback(() => {
    const container = logContainerRef.current;
    if (container) {
      container.scrollTop = newestFirst ? 0 : container.scrollHeight;
    }
  }, [newestFirst]);

  const latestData = (sseLogData || data || cachedData) as
    | LogWithPagination
    | null
    | undefined;
  const canFollow = viewMode === 'tail' && isLiveMode;
  const range = `${viewMode}:${pageSize}:${currentPage}`;

  const pauseFollowing = useCallback(() => {
    if (!canFollow) {
      setReaderAwayRange(range);
      return;
    }
    if (!following) return;
    setFollowing(false);
    setPausedData(latestData ? { range, data: latestData } : null);
  }, [canFollow, following, latestData, range]);

  const resumeFollowing = useCallback(() => {
    setPausedData(null);
    setViewMode('tail');
    setCurrentPage(1);
    setFollowing(true);
  }, []);

  // Switching how lines render keeps a live reader on the newest line but
  // leaves a finished log where its reader is. A finished log opens on its
  // newest lines and keeps following them until its reader moves.
  const followedDisplayMode = canFollow ? displayMode : undefined;
  const keepsReaderPlace = !isLiveMode && readerAwayRange === range;
  useLayoutEffect(() => {
    if (following && viewMode === 'tail' && !keepsReaderPlace) {
      scrollToLiveEnd();
    }
  }, [
    latestData?.content,
    followedDisplayMode,
    following,
    keepsReaderPlace,
    viewMode,
    scrollToLiveEnd,
  ]);

  // Handle data loading and navigation state
  useEffect(() => {
    const activeData = sseLogData || data;

    if (activeData) {
      setCachedData(activeData as LogWithPagination);
      setIsNavigating(false);
      isInitialLoad.current = false;

      if (navigationTimeoutRef.current) {
        clearTimeout(navigationTimeoutRef.current);
        navigationTimeoutRef.current = null;
      }
    }

    if (!isLoading && !activeData && cachedData && !isInitialLoad.current) {
      setIsNavigating(false);
    }
  }, [data, sseLogData, isLoading, cachedData]);

  // Track navigation state when view parameters change
  useEffect(() => {
    if (!isInitialLoad.current) {
      setIsNavigating(true);

      if (navigationTimeoutRef.current) {
        clearTimeout(navigationTimeoutRef.current);
      }

      navigationTimeoutRef.current = setTimeout(() => {
        setIsNavigating(false);
        navigationTimeoutRef.current = null;
      }, 3000);
    }

    return () => {
      if (navigationTimeoutRef.current) {
        clearTimeout(navigationTimeoutRef.current);
        navigationTimeoutRef.current = null;
      }
    };
  }, [viewMode, currentPage, pageSize]);

  // Keep the page-jump input in sync with the applied page
  useEffect(() => {
    setPageInput(currentPage);
  }, [currentPage]);

  function handleViewModeChange(mode: LogViewMode): void {
    if (mode === viewMode) return;
    setViewMode(mode);
    setCurrentPage(1);
  }

  function handlePageChange(newPage: number): void {
    setCurrentPage(newPage);
  }

  function handleJumpToLine(): void {
    if (
      jumpToLine === '' ||
      jumpToLine <= 0 ||
      jumpToLine > (cachedData?.totalLines || 0)
    ) {
      return;
    }

    const lineNum = jumpToLine;
    const targetPage = Math.ceil(lineNum / pageSize);

    setCurrentPage(targetPage);
    setViewMode('page');

    // Scroll to the line after DOM updates
    setTimeout(() => {
      const lineElements =
        logContainerRef.current?.querySelectorAll('[data-line-number]') ?? [];
      for (const element of lineElements) {
        const htmlElement = element as HTMLElement;
        const lineNumber = parseInt(
          htmlElement.getAttribute('data-line-number') || '0',
          10
        );
        if (lineNumber === lineNum) {
          htmlElement.scrollIntoView({ behavior: 'smooth', block: 'center' });
          htmlElement.classList.add('bg-primary/20');
          setTimeout(() => {
            htmlElement.classList.remove('bg-primary/20');
          }, 2000);
          break;
        }
      }
    }, 500);
  }

  const showDownloadError = useCallback(
    (err: unknown) =>
      showToast(getQueryErrorMessage(err, ts('Could not request download')), {
        variant: 'error',
      }),
    [showToast, ts]
  );

  const handleDownload = useCallback(async () => {
    const endpoint = isSubDAGRun
      ? `${config.apiURL}/dag-runs/${dagRun?.rootDAGRunName}/${dagRun?.rootDAGRunId}/sub-dag-runs/${dagRun?.dagRunId}/log/download`
      : `${config.apiURL}/dag-runs/${name}/${dagRunId}/log/download`;

    const url = new URL(endpoint, window.location.origin);
    url.searchParams.set('remoteNode', remoteNode);
    if (namespace) url.searchParams.set(NAMESPACE_PARAM, namespace);

    try {
      await downloadFile(url.toString(), `${name}-${dagRunId}-scheduler.log`);
    } catch (err) {
      showDownloadError(err);
    }
  }, [
    config.apiURL,
    name,
    dagRunId,
    dagRun,
    isSubDAGRun,
    namespace,
    remoteNode,
    showDownloadError,
  ]);

  const handleDownloadStepLogs = useCallback(
    async (event: React.MouseEvent<HTMLButtonElement>) => {
      const button = event.currentTarget;
      button.disabled = true;
      try {
        const endpoint = isSubDAGRun
          ? `${config.apiURL}/dag-runs/${dagRun?.rootDAGRunName}/${dagRun?.rootDAGRunId}/sub-dag-runs/${dagRun?.dagRunId}/steps/log/download`
          : `${config.apiURL}/dag-runs/${name}/${dagRunId}/steps/log/download`;
        const url = new URL(endpoint, window.location.origin);
        url.searchParams.set('remoteNode', remoteNode);
        if (namespace) url.searchParams.set(NAMESPACE_PARAM, namespace);
        const outcome = await downloadFile(
          url.toString(),
          `${name}-${dagRunId}-steps.zip`,
          'form'
        );
        // A browser saves out of sight; Dagu Desktop asked for the file.
        if (outcome === 'started') {
          showToast('Download requested. Check your browser downloads.', {
            variant: 'info',
          });
        }
      } catch (err) {
        showDownloadError(err);
      } finally {
        button.disabled = false;
      }
    },
    [
      config.apiURL,
      name,
      dagRunId,
      dagRun,
      isSubDAGRun,
      namespace,
      remoteNode,
      showToast,
      showDownloadError,
    ]
  );

  // Show loading indicator only on initial load
  if (isLoading && !cachedData && isInitialLoad.current) {
    return <LoadingIndicator />;
  }

  // Prioritize lines held for the shown range, then SSE, REST, and cached data
  const heldData = pausedData?.range === range ? pausedData.data : null;
  const logData = (heldData || latestData) as LogWithPagination;
  // A tail of repeated lines can read the same after a line is added, so the
  // line count is compared too.
  const hasNewOutput =
    !!heldData &&
    (latestData?.content !== heldData.content ||
      latestData?.totalLines !== heldData.totalLines);

  // Handle error state (but not 404 - that just means no log file exists yet)
  if (error && !logData) {
    const isNotFound = error.message?.includes('not found');
    if (!isNotFound) {
      return (
        <div className="w-full h-full flex items-center justify-center">
          <div className="text-error">
            <I18nText text={'Error loading log data:'} />{' '}
            {error.message || <I18nText text={'Unknown error'} />}
          </div>
        </div>
      );
    }
  }

  // Process log data
  const content = logData?.content || '';
  const totalLines = logData?.totalLines || 0;
  const hasMore = logData?.hasMore || false;
  const isEstimate = logData?.isEstimate || false;

  // Split content into lines, removing trailing empty line from trailing newline
  const rawLines = content ? content.split('\n') : ['<No log output>'];
  const lines =
    rawLines[rawLines.length - 1] === '' ? rawLines.slice(0, -1) : rawLines;

  // API may count trailing newline as extra line; use lines.length if within 1
  const effectiveTotalLines =
    !hasMore && totalLines - lines.length <= 1 ? lines.length : totalLines;

  const totalPages = calculateTotalPages(effectiveTotalLines, pageSize);
  const showNavigation = effectiveTotalLines > lines.length || hasMore;
  const activityLines = lines.map(parseSchedulerLogLine);
  const shownCachedLines =
    typeof cachedLines === 'function' ? cachedLines(displayMode) : cachedLines;

  function handlePageJump(): void {
    if (pageInput === '' || !Number.isFinite(pageInput)) {
      return;
    }
    const page = Math.min(Math.max(Math.floor(pageInput), 1), totalPages);
    setPageInput(page);
    handlePageChange(page);
  }

  function getLineNumber(index: number): number {
    switch (viewMode) {
      case 'tail':
        return Math.max(1, effectiveTotalLines - lines.length + 1) + index;
      case 'page':
        return (currentPage - 1) * pageSize + index + 1;
    }
  }

  return (
    <div className="w-full h-full flex flex-col">
      {/* Controls for log navigation */}
      <div
        data-testid="execution-log-toolbar"
        className="@container/logbar mb-1 flex shrink-0 flex-col gap-1 rounded bg-muted px-2 py-1"
      >
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <ToggleGroup aria-label={ts('Log display')} className="p-0.5">
            <ToggleButton
              value="activity"
              groupValue={displayMode}
              onClick={() => setDisplayMode('activity')}
              className="h-6 px-2"
            >
              {ts('Activity')}
            </ToggleButton>
            <ToggleButton
              value="raw"
              groupValue={displayMode}
              onClick={() => setDisplayMode('raw')}
              className="h-6 px-2"
            >
              {ts('Raw')}
            </ToggleButton>
          </ToggleGroup>

          <LogOrderToggle newestFirst={newestFirst} onToggle={toggleOrder} />

          {showNavigation && (
            <>
              {pageView && (
                <LogViewModeSwitch
                  value={viewMode}
                  onChange={handleViewModeChange}
                  disabled={isNavigating}
                />
              )}

              <LogPageSizeSelect
                pageSize={pageSize}
                disabled={isNavigating}
                onPageSizeChange={(size) => {
                  setPageSize(size);
                  setCurrentPage(1);
                }}
              />

              <span className="whitespace-nowrap text-xs text-muted-foreground">
                <I18nText
                  text="Showing {visible} of {total} lines"
                  values={{ visible: lines.length, total: effectiveTotalLines }}
                />{' '}
                {isEstimate ? <I18nText text={'(estimated)'} /> : ''}{' '}
                {hasMore ? <I18nText text={'(more available)'} /> : ''}
              </span>
            </>
          )}

          <div className="ml-auto flex items-center gap-2">
            {displayMode === 'raw' && (
              <div className="flex items-center gap-1.5">
                <span className="text-xs text-muted-foreground">
                  <I18nText text={'Wrap'} />
                </span>
                <Switch
                  checked={preferences.logWrap}
                  onCheckedChange={(checked) =>
                    updatePreference('logWrap', checked)
                  }
                />
              </div>
            )}

            {/* Reload button */}
            <I18nProps>
              <RefreshButton
                onRefresh={async () => {
                  if (mutate) {
                    await mutate();
                  }
                }}
                isLoading={isNavigating || isLoading}
                description="Reload logs"
              />
            </I18nProps>

            {/* Download button */}
            <I18nProps>
              <Button
                size="icon-sm"
                variant="outline"
                onClick={handleDownload}
                disabled={isNavigating}
                title="Download full log"
              >
                <Download className="h-4 w-4" />
              </Button>
            </I18nProps>

            {/* Download step log archive */}
            <I18nProps>
              <Button
                size="icon-sm"
                variant="outline"
                onClick={handleDownloadStepLogs}
                disabled={isNavigating}
                title="Download step logs (ZIP)"
              >
                <FileArchive className="h-4 w-4" />
              </Button>
            </I18nProps>
            {toolbarExtra}

            {/* Live mode toggle - only visible when DAG is running */}
            {isRunning && (
              <Button
                size="xs"
                variant={isLiveMode ? 'primary' : 'default'}
                onClick={() => setIsLiveMode(!isLiveMode)}
              >
                <span
                  className={`inline-block w-2 h-2 rounded-full ${isLiveMode ? 'bg-white animate-pulse' : 'bg-muted-foreground'}`}
                />
                <I18nText text={'LIVE'} />
              </Button>
            )}
            {!following && (
              <>
                {hasNewOutput && (
                  <span role="status" className="text-xs text-muted-foreground">
                    <I18nText text={'New output available'} />
                  </span>
                )}
                <Button size="xs" onClick={resumeFollowing}>
                  <I18nText text="Back to live" />
                </Button>
              </>
            )}
          </div>
        </div>

        {/* The count is for screen readers: a view that shows all the lines
            has no visible count, and a partial view says so in the row. */}
        <span className="sr-only">
          <I18nText
            text={effectiveTotalLines === 1 ? '{count} line' : '{count} lines'}
            values={{ count: effectiveTotalLines }}
          />
        </span>

        {/* Page navigation controls */}
        {showNavigation && viewMode === 'page' && totalLines > 0 && (
          <div className="flex items-center gap-2 mt-2">
            <Button
              size="sm"
              onClick={() => handlePageChange(Math.max(1, currentPage - 1))}
              disabled={currentPage <= 1 || isNavigating}
            >
              <I18nText text={'Previous'} />
            </Button>
            <span className="flex items-center gap-1 text-xs">
              <I18nText text={'Page'} />
              <I18nProps>
                <Input
                  aria-label="Page"
                  type="number"
                  min={1}
                  max={totalPages}
                  value={pageInput}
                  onChange={(e) =>
                    setPageInput(
                      e.target.value === '' ? '' : Number(e.target.value)
                    )
                  }
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && !isNavigating) {
                      handlePageJump();
                    }
                  }}
                  className="w-16 h-6 px-1 text-xs"
                  disabled={isNavigating}
                />
              </I18nProps>
              <I18nText text="of {total}" values={{ total: totalPages }} />
            </span>
            <Button
              size="sm"
              onClick={handlePageJump}
              disabled={
                isNavigating ||
                pageInput === '' ||
                (pageInput as number) < 1 ||
                (pageInput as number) > totalPages
              }
            >
              <I18nText text={'Go'} />
            </Button>
            <Button
              size="sm"
              onClick={() =>
                handlePageChange(Math.min(totalPages, currentPage + 1))
              }
              disabled={currentPage >= totalPages || isNavigating}
            >
              <I18nText text={'Next'} />
            </Button>
          </div>
        )}

        {/* A jump opens a page: a tail-only log has none. */}
        {showNavigation && pageView && (
          <div className="flex items-center gap-2 mt-2">
            <span className="text-xs text-muted-foreground">
              <I18nText text={'Jump to line:'} />
            </span>
            <Input
              type="number"
              min={1}
              max={effectiveTotalLines}
              value={jumpToLine}
              onChange={(e) =>
                setJumpToLine(
                  e.target.value === '' ? '' : Number(e.target.value)
                )
              }
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  if (
                    !isNavigating &&
                    jumpToLine !== '' &&
                    (jumpToLine as number) >= 1 &&
                    (jumpToLine as number) <= effectiveTotalLines
                  ) {
                    handleJumpToLine();
                  }
                }
              }}
              className="w-20 h-7 text-xs"
              disabled={isNavigating}
            />
            <Button
              size="sm"
              onClick={handleJumpToLine}
              disabled={
                isNavigating ||
                jumpToLine === '' ||
                (jumpToLine as number) < 1 ||
                (jumpToLine as number) > effectiveTotalLines
              }
            >
              <I18nText text={'Go'} />
            </Button>
          </div>
        )}
      </div>

      <div
        ref={logContainerRef}
        role="region"
        aria-label={ts('Run log')}
        tabIndex={0}
        onWheel={(event) => {
          // Reading away from the live end pauses the follow.
          if (newestFirst ? event.deltaY > 0 : event.deltaY < 0) {
            pauseFollowing();
          }
        }}
        onPointerDown={pauseFollowing}
        onTouchStart={pauseFollowing}
        onKeyDown={(event) => {
          if (awayKeys(newestFirst).includes(event.key)) {
            pauseFollowing();
          }
        }}
        onScroll={(event) => {
          if (
            distanceFromLiveEnd(event.currentTarget, newestFirst) >
            TAIL_THRESHOLD_PX
          ) {
            pauseFollowing();
          }
        }}
        className={`relative min-h-0 flex-1 overflow-auto rounded-lg ${displayMode === 'raw' ? `bg-muted pb-4 pr-4 pt-4 ${preferences.logWrap ? '' : 'overflow-x-auto'}` : 'border border-border bg-card'}`}
      >
        {isNavigating && (
          <div className="absolute inset-0 bg-black/20 flex items-center justify-center z-10 pointer-events-none">
            <div className="bg-card rounded-lg p-2">
              <Spinner className="size-5 text-primary" />
            </div>
          </div>
        )}
        {!newestFirst && shownCachedLines}
        {displayMode === 'activity' ? (
          <div>
            <LogChunks
              count={activityLines.length}
              renderLine={(row) => {
                const index = lineAt(row, activityLines.length, newestFirst);
                return (
                  <ActivityLine
                    key={getLineNumber(index)}
                    line={activityLines[index]!}
                    lineNumber={getLineNumber(index)}
                  />
                );
              }}
            />
          </div>
        ) : (
          <pre
            className={`h-full font-mono text-sm text-foreground log-content ${preferences.logWrap ? '' : 'min-w-max'}`}
          >
            <LogChunks
              count={lines.length}
              renderLine={(row) => {
                const index = lineAt(row, lines.length, newestFirst);
                const line = lines[index];
                return (
                  <div key={row} className="flex pr-2 py-0.5">
                    <span
                      className="text-muted-foreground mr-4 select-none w-14 text-right flex-shrink-0 self-start sticky left-0 bg-muted pl-4 pr-2 z-10"
                      data-line-number={getLineNumber(index)}
                    >
                      {getLineNumber(index)}
                    </span>
                    <span
                      className={`flex-grow select-text cursor-text ${preferences.logWrap ? 'whitespace-pre-wrap break-words' : 'whitespace-pre'}`}
                    >
                      {line ? <AnsiLine text={line} /> : ' '}
                    </span>
                  </div>
                );
              }}
            />
          </pre>
        )}
        {newestFirst && shownCachedLines}
      </div>
    </div>
  );
}

export default ExecutionLog;
