// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ServiceDAGState } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import { PageLoading } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { RefreshButton } from '@/components/ui/refresh-button';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';
import { Activity, Search } from 'lucide-react';
import { cn } from '@/lib/utils';
import React from 'react';
import { Link } from 'react-router-dom';
import { AppBarContext } from '../contexts/AppBarContext';
import { useConfig } from '../contexts/ConfigContext';
import { ActivityLanes } from '../features/activity/components/ActivityLanes';
import { GettingStartedChecklist } from '../features/activity/components/GettingStartedChecklist';
import { ConnectAgentDialog } from '../features/mcp-clients/ConnectAgentDialog';
import {
  ActivityCounts,
  InProgress,
  NeedsAttention,
  UpNext,
} from '../features/activity/components/ActivityPanels';
import {
  type ActivityWindow,
  useDAGRunActivity,
} from '../features/activity/hooks/useDAGRunActivity';
import { useGettingStarted } from '../features/activity/hooks/useGettingStarted';
import { ServiceDAGStrip } from '../features/service-dags/components/ServiceDAGStrip';
import { useServiceDAGs } from '../features/service-dags/hooks/useServiceDAGs';
import { filterServiceDAGsByName } from '../features/service-dags/lib/filterServiceDAGs';
import {
  attentionItems,
  fitRange,
  inProgressRuns,
  systemAlerts,
  type TimeRange,
  withEarlierActiveRuns,
} from '../features/activity/lib/activityModel';
import {
  DAG_SAMPLE_SIZE,
  isExampleDAGName,
} from '../features/activity/lib/gettingStarted';
import { CreateDAGButton } from '../features/dags/components/common';
import PathsCard from '../features/system-status/components/PathsCard';
import { useQuery } from '../hooks/api';
import { useClock } from '../hooks/useClock';
import { useSchedulerPause } from '../hooks/useSchedulerPause';
import dayjs from '../lib/dayjs';
import { I18nText } from '@/i18n/I18nText';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';

/** How often the "now" line and attention timings move forward. */
const NOW_TICK_MS = 30_000;

type LaneScale = 'fit' | 'window';

function getDayBounds(
  date: dayjs.Dayjs,
  tzOffsetInSec: number | undefined
): { startOfDay: dayjs.Dayjs; endOfDay: dayjs.Dayjs } {
  // The picked date is a day in the server's time zone, not the browser's.
  const adjusted =
    tzOffsetInSec !== undefined
      ? date.utcOffset(tzOffsetInSec / 60, true)
      : date;
  return {
    startOfDay: adjusted.startOf('day'),
    endOfDay: adjusted.endOf('day'),
  };
}

function useNowSeconds(): number {
  return useClock(NOW_TICK_MS, (now) => Math.floor(now / 1000));
}

function GettingStartedPanel(): React.ReactElement {
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-3 rounded-xl border border-border bg-surface p-8 text-center">
      <h2 className="text-xl font-semibold text-foreground">
        <I18nText text={'Create your first workflow'} />
      </h2>
      <p className="max-w-md text-base text-muted-foreground">
        <I18nText
          text={
            'Dagu runs workflows defined in YAML. Create one from scratch or start from the documentation examples.'
          }
        />
      </p>
      <CreateDAGButton />
      <div className="flex flex-wrap items-center justify-center gap-4 text-sm">
        <a
          href="https://docs.dagu.sh"
          target="_blank"
          rel="noreferrer"
          className="text-primary hover:underline"
        >
          <I18nText text={'Documentation'} />
        </a>
        <a
          href="https://docs.dagu.sh/writing-workflows/examples"
          target="_blank"
          rel="noreferrer"
          className="text-primary hover:underline"
        >
          <I18nText text={'Example workflows'} />
        </a>
      </div>
    </div>
  );
}

function NoRunsNotice({
  live,
  hasExampleDAGs,
}: {
  live: boolean;
  hasExampleDAGs: boolean;
}): React.ReactElement {
  return (
    <div className="flex flex-col items-center justify-center gap-3 rounded-lg border border-border p-10 text-center">
      <Activity
        className="h-8 w-8 text-muted-foreground/50"
        aria-hidden="true"
      />
      <h2 className="text-base font-medium text-foreground">
        {live ? (
          <I18nText text={'No runs in the last 24 hours'} />
        ) : (
          <I18nText text={'No runs in this range'} />
        )}
      </h2>
      <p className="text-sm text-muted-foreground">
        <I18nTemplate
          text={
            hasExampleDAGs
              ? 'Run one of the example workflows from the {link} to see activity here.'
              : 'Start a workflow from the {link} to see activity here.'
          }
          values={{
            link: (
              <Link to="/dags" className="text-primary hover:underline">
                <I18nText text="Workflows page" />
              </Link>
            ),
          }}
        />
      </p>
    </div>
  );
}

function UnavailableNotice({
  onRetry,
}: {
  onRetry: () => void;
}): React.ReactElement {
  return (
    <div className="flex flex-col items-center gap-3 rounded-lg border border-border p-10 text-center">
      <h2 className="text-base font-medium text-foreground">
        <I18nText text={'Activity is not available from this node'} />
      </h2>
      <p className="max-w-md text-sm text-muted-foreground">
        <I18nText
          text={
            'The node may run an older Dagu version. Its runs are still listed on the Executions page.'
          }
        />
      </p>
      <div className="flex gap-2">
        <Button variant="outline" onClick={onRetry}>
          <I18nText text={'Try again'} />
        </Button>
        <Button asChild variant="outline">
          <Link to="/dag-runs">
            <I18nText text={'Open Executions'} />
          </Link>
        </Button>
      </div>
    </div>
  );
}

/** Overview of recent runs: what needs attention, what runs, what is next. */
function Dashboard(): React.ReactElement {
  const { ts } = useI18n();
  const appBarContext = React.useContext(AppBarContext);
  const config = useConfig();
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const tzOffset = config.tzOffsetInSec ?? 0;
  const [activityWindow, setActivityWindow] = React.useState<ActivityWindow>({
    kind: 'live',
  });
  const [filter, setFilter] = React.useState('');
  const [scale, setScale] = React.useState<LaneScale>('fit');
  const nowSeconds = useNowSeconds();
  const live = activityWindow.kind === 'live';

  React.useEffect(() => {
    appBarContext.setTitle('Activity');
  }, [appBarContext]);

  const {
    activity,
    runs,
    isLoading,
    unavailable,
    refresh,
    hasMore,
    loadMore,
    isLoadingMore,
    loadMoreError,
    paused,
    resume,
  } = useDAGRunActivity(activityWindow, remoteNode);
  // A service DAG restarts all the time, so the lists leave its runs out
  // and a strip of cards shows it instead.
  const { serviceDAGs, error: serviceDAGsError } = useServiceDAGs();
  // Shares the pause banner's request, so it costs nothing extra.
  const { schedulerRunning } = useSchedulerPause();
  const gettingStarted = useGettingStarted();
  // The dialog lives apart from the checklist, which goes once its last
  // step is done, as when the dialog makes a key: the key's one-time setup
  // stays on screen until the user closes the dialog.
  const [agentDialog, setAgentDialog] = React.useState<{
    canUseCloud: boolean;
  } | null>(null);
  const connectAgentDialog = agentDialog && (
    <ConnectAgentDialog
      canUseCloud={agentDialog.canUseCloud}
      onClose={() => setAgentDialog(null)}
    />
  );

  const { filteredActivity, filteredRuns } = React.useMemo(() => {
    const query = filter.trim().toLowerCase();
    if (!activity || !query) {
      return { filteredActivity: activity, filteredRuns: runs };
    }
    const matches = (name: string) => name.toLowerCase().includes(query);
    return {
      filteredActivity: {
        ...activity,
        attention: activity.attention.filter((run) => matches(run.name)),
        active: activity.active.filter((run) => matches(run.name)),
        upcoming: activity.upcoming.filter((item) => matches(item.name)),
        // A shared queue is named after none of its workflows, so it also
        // stays while it holds a matching run.
        queues: activity.queues.filter(
          (queue) =>
            matches(queue.name) ||
            activity.active.some(
              (run) => run.queue === queue.name && matches(run.name)
            )
        ),
      },
      filteredRuns: runs.filter((run) => matches(run.name)),
    };
  }, [activity, runs, filter]);
  const filteredServiceDAGs = React.useMemo(
    () => filterServiceDAGsByName(serviceDAGs, filter),
    [serviceDAGs, filter]
  );

  // The lanes also draw runs still going from before the window, which the
  // window's run list leaves out, so the empty states count them too.
  const laneRuns = React.useMemo(
    () =>
      activity
        ? withEarlierActiveRuns(runs, activity.active, activity.from)
        : runs,
    [activity, runs]
  );
  const filteredLaneRuns = React.useMemo(
    () =>
      filteredActivity
        ? withEarlierActiveRuns(
            filteredRuns,
            filteredActivity.active,
            filteredActivity.from
          )
        : filteredRuns,
    [filteredActivity, filteredRuns]
  );

  // Telling "no workflows" from "no runs" costs one small request, sent only
  // when the window is empty. A few names are enough to spot the examples.
  // A live window also keeps the page for what its side panels list, such as
  // scheduled runs or a full disk, which can explain why nothing ran. A fixed
  // window shows only runs.
  const isEmpty =
    !!activity &&
    laneRuns.length === 0 &&
    serviceDAGs.length === 0 &&
    !serviceDAGsError &&
    (!live ||
      (activity.active.length === 0 &&
        activity.attention.length === 0 &&
        activity.queues.length === 0 &&
        activity.upcoming.length === 0 &&
        activity.diskUsedPercent === undefined));
  const { data: dagList } = useQuery(
    '/dags',
    isEmpty
      ? {
          params: {
            query: {
              perPage: DAG_SAMPLE_SIZE,
              remoteNode,
            },
          },
        }
      : null,
    { revalidateOnFocus: false }
  );
  const hasNoWorkflows = isEmpty && dagList?.pagination?.totalRecords === 0;
  const hasExampleDAGs = !!dagList?.dags.some((dag) =>
    isExampleDAGName(dag.dag.name)
  );

  let windowRange: TimeRange | null = null;
  let range: TimeRange | null = null;
  if (filteredActivity) {
    windowRange = { from: filteredActivity.from, to: filteredActivity.to };
    range =
      scale === 'fit' && live
        ? fitRange(windowRange, filteredRuns)
        : windowRange;
  }

  const selectDay = (value: string) => {
    if (!value) return;
    const date = dayjs(value);
    if (!date.isValid()) return;
    const { startOfDay, endOfDay } = getDayBounds(date, config.tzOffsetInSec);
    setActivityWindow({
      kind: 'fixed',
      from: startOfDay.unix(),
      to: endOfDay.unix(),
    });
  };

  const dayValue =
    activityWindow.kind === 'fixed'
      ? dayjs
          .unix(activityWindow.from)
          .utcOffset(tzOffset / 60)
          .format('YYYY-MM-DD')
      : '';

  let body: React.ReactNode;
  if (unavailable) {
    body = <UnavailableNotice onRetry={() => void refresh()} />;
  } else if (
    isLoading ||
    !filteredActivity ||
    !windowRange ||
    !range ||
    gettingStarted.status === 'pending'
  ) {
    // The page shows once its runs and the checklist above them are in, so
    // that the checklist does not push the runs down when it comes in.
    return (
      <div className="flex h-full min-h-0 flex-col p-1">
        <PageLoading />
        {connectAgentDialog}
      </div>
    );
  } else if (isEmpty && gettingStarted.status === 'visible') {
    // The checklist already says what to do first; this only reports the
    // window.
    body = (
      <p className="text-sm text-muted-foreground">
        {live ? (
          <I18nText text={'No runs in the last 24 hours'} />
        ) : (
          <I18nText text={'No runs in this range'} />
        )}
      </p>
    );
  } else if (hasNoWorkflows) {
    body = <GettingStartedPanel />;
  } else if (isEmpty) {
    body = <NoRunsNotice live={live} hasExampleDAGs={hasExampleDAGs} />;
  } else {
    body = (
      <>
        <ActivityCounts
          runs={filteredRuns}
          window={windowRange}
          hasMore={hasMore}
        />
        <div
          className={cn(
            'grid min-w-0 gap-6',
            live &&
              'xl:grid-cols-[minmax(0,1fr)_18rem] desktop:xl:grid-cols-[minmax(0,1fr)_19.5rem]'
          )}
        >
          <div className="flex min-w-0 flex-col gap-6">
            {live && (
              <NeedsAttention
                alerts={
                  activity ? systemAlerts(activity, schedulerRunning) : []
                }
                items={attentionItems(
                  filteredActivity,
                  filteredRuns,
                  nowSeconds,
                  filteredServiceDAGs
                )}
                remoteNode={remoteNode}
                onChanged={() => void refresh()}
              />
            )}
            <ServiceDAGStrip nameFilter={filter} className="px-0" />
            <section className="flex min-w-0 flex-col gap-2">
              <div className="flex items-center justify-between gap-2">
                <h2 className="text-sm font-medium text-foreground">
                  <I18nText text={'Runs over time'} />
                </h2>
                {live && (
                  <ToggleGroup aria-label={ts('Time range')} className="p-0.5">
                    <ToggleButton
                      value="fit"
                      groupValue={scale}
                      onClick={() => setScale('fit')}
                      className="h-7 px-2.5"
                    >
                      <I18nText text={'Fit'} />
                    </ToggleButton>
                    <ToggleButton
                      value="window"
                      groupValue={scale}
                      onClick={() => setScale('window')}
                      className="h-7 px-2.5"
                    >
                      <I18nText text={'24h'} />
                    </ToggleButton>
                  </ToggleGroup>
                )}
              </div>
              {laneRuns.length === 0 ? (
                <p className="text-sm text-muted-foreground">
                  {live ? (
                    <I18nText text={'No runs in the last 24 hours'} />
                  ) : (
                    <I18nText text={'No runs in this range'} />
                  )}
                </p>
              ) : filteredLaneRuns.length === 0 ? (
                <p className="text-sm text-muted-foreground">
                  <I18nText text={'No workflows match the filter.'} />
                </p>
              ) : (
                <div className="rounded-lg border border-border bg-card px-3">
                  <ActivityLanes
                    runs={filteredLaneRuns}
                    active={filteredActivity.active}
                    window={windowRange}
                    hasMore={hasMore}
                    range={range}
                    nowSeconds={nowSeconds}
                    remoteNode={remoteNode}
                    tzOffsetSeconds={tzOffset}
                    onZoom={(zoomed) =>
                      setActivityWindow({ kind: 'fixed', ...zoomed })
                    }
                  />
                </div>
              )}
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                <span>
                  {hasMore ? (
                    <I18nText
                      text={
                        'Showing the latest {count} runs. Drag across a lane to zoom in, or click a mark for one run.'
                      }
                      values={{ count: runs.length }}
                    />
                  ) : (
                    <I18nText
                      text={
                        'Drag across a lane to zoom in, or click a mark for one run.'
                      }
                    />
                  )}
                </span>
                {hasMore && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => void loadMore()}
                    disabled={isLoadingMore}
                  >
                    {isLoadingMore ? (
                      <I18nText text={'Loading more runs...'} />
                    ) : loadMoreError ? (
                      <I18nText text={'Retry loading more'} />
                    ) : (
                      <I18nText text={'Load more'} />
                    )}
                  </Button>
                )}
                {loadMoreError && !isLoadingMore && (
                  <span role="alert" className="text-error">
                    {loadMoreError}
                  </span>
                )}
              </div>
            </section>
          </div>
          {live && (
            <div className="flex flex-col gap-6 desktop:xl:border-l desktop:xl:border-border desktop:xl:pl-6">
              <InProgress
                runs={inProgressRuns(filteredActivity)}
                queues={filteredActivity.queues}
                remoteNode={remoteNode}
                nowSeconds={nowSeconds}
                serviceDAGsRunning={
                  filteredServiceDAGs.filter(
                    (dag) => dag.state === ServiceDAGState.running
                  ).length
                }
              />
              <UpNext
                upcoming={filteredActivity.upcoming}
                remoteNode={remoteNode}
                tzOffsetSeconds={tzOffset}
              />
            </div>
          )}
        </div>
      </>
    );
  }

  return (
    <div className="flex h-full min-h-0 flex-col gap-4 overflow-auto p-1 desktop:px-3 desktop:py-4">
      {gettingStarted.status === 'visible' && (
        <GettingStartedChecklist
          steps={gettingStarted.steps}
          onDismiss={gettingStarted.dismiss}
          onConnectAgent={(canUseCloud) => setAgentDialog({ canUseCloud })}
        />
      )}
      {connectAgentDialog}
      <PageControls className="flex flex-wrap items-center gap-2">
        <div className="relative desktop:w-44 desktop:min-w-24 desktop:shrink-[99]">
          <Search
            className="pointer-events-none absolute left-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground"
            aria-hidden="true"
          />
          <Input
            value={filter}
            onChange={(event) => setFilter(event.target.value)}
            placeholder={ts('Filter workflows...')}
            aria-label={ts('Filter workflows')}
            className="h-9 w-56 pl-8 desktop:w-full"
          />
        </div>
        <Input
          type="date"
          aria-label={ts('Date')}
          value={dayValue}
          onChange={(event) => selectDay(event.target.value)}
          className="h-9 w-[150px] desktop:w-[130px]"
        />
        {live && !paused ? (
          <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
            <Activity className="h-3.5 w-3.5 text-success" aria-hidden="true" />
            <span className="desktop:max-xl:sr-only">
              <I18nText text={'Live, last 24 hours'} />
            </span>
          </span>
        ) : (
          <Button
            variant="outline"
            onClick={() => {
              resume();
              setActivityWindow({ kind: 'live' });
            }}
          >
            <I18nText text={'Back to live'} />
          </Button>
        )}
        <div className="flex-1 desktop:hidden" />
        <PathsCard />
        <RefreshButton
          onRefresh={async () => {
            await refresh();
          }}
        />
      </PageControls>
      {body}
    </div>
  );
}

export default Dashboard;
