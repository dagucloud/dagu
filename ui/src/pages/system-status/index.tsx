import {
  Activity,
  Calendar,
  RefreshCw,
  Server,
  SquareTerminal,
} from 'lucide-react';
import { Link } from 'react-router-dom';
import { useCanOpenTerminal } from '@/contexts/AuthContext';
import React from 'react';
import type { components } from '../../api/v1/schema';
import { PageControls } from '@/components/PageControls';
import Title from '@/components/ui/title';
import { Button } from '@/components/ui/button';
import { AppBarContext } from '../../contexts/AppBarContext';
import { useConfig } from '../../contexts/ConfigContext';
import WorkersSummary from '../../features/dashboard/components/WorkersSummary';
import WorkerInvites, {
  inviteBaseline,
} from '../../features/workers/components/WorkerInvites';
import { WorkerActionsHost } from '../../features/workers/components/WorkerRemoval';
import { useWorkersList } from '../../features/workers/hooks/useWorkersList';
import H2CCallers from '../../features/system-status/components/H2CCallers';
import PathsCard from '../../features/system-status/components/PathsCard';
import ResourceChart from '../../features/system-status/components/ResourceChart';
import SchedulerPauseControl from '../../features/system-status/components/SchedulerPauseControl';
import ServiceCard from '../../features/system-status/components/ServiceCard';
import TunnelStatusCard from '../../features/system-status/components/TunnelStatusCard';
import { useQuery } from '../../hooks/api';
import { cn } from '../../lib/utils';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';

type SchedulerInstance = components['schemas']['SchedulerInstance'];
type CoordinatorInstance = components['schemas']['CoordinatorInstance'];
type TunnelStatusResponse = components['schemas']['TunnelStatusResponse'];

/**
 * Render the System Status view showing service health, resource usage charts, and refresh controls.
 *
 * Displays Scheduler and Coordinator service cards, four resource usage charts (CPU, Memory, Disk, Load Average),
 * and controls for toggling auto-refresh and triggering a manual refresh. Data is fetched for the currently
 * selected remote node and the "last updated" timestamp reflects the most recent automatic or manual refresh.
 *
 * @returns The rendered System Status UI containing service cards, resource charts, and refresh controls.
 */
function SystemStatus() {
  const { t, ts } = useI18n();
  const errorText = (error: unknown): string | undefined =>
    error ? getQueryErrorMessage(error, t('common.requestFailed')) : undefined;
  const appBarContext = React.useContext(AppBarContext);
  const config = useConfig();
  // The terminal is a shell on this server, so another node's status has none.
  const canOpenTerminal =
    useCanOpenTerminal() &&
    (appBarContext.selectedRemoteNode || 'local') === 'local';
  const [isRefreshing, setIsRefreshing] = React.useState(false);
  const [autoRefresh, setAutoRefresh] = React.useState(true);
  const [lastUpdateTime, setLastUpdateTime] = React.useState<Date>(new Date());
  // Each manual refresh reads the invites list again.
  const [refreshes, setRefreshes] = React.useState(0);

  React.useEffect(() => {
    appBarContext.setTitle('System Status');
  }, [appBarContext]);

  // Fetch all data with remoteNode support and auto-refresh
  const {
    data: schedulerData,
    error: schedulerError,
    mutate: mutateScheduler,
  } = useQuery(
    '/services/scheduler',
    {
      params: {
        query: {
          remoteNode: appBarContext.selectedRemoteNode || 'local',
        },
      },
    },
    {
      refreshInterval: autoRefresh ? 5000 : 0,
    }
  );

  const {
    data: coordinatorData,
    error: coordinatorError,
    mutate: mutateCoordinator,
  } = useQuery(
    '/services/coordinator',
    {
      params: {
        query: {
          remoteNode: appBarContext.selectedRemoteNode || 'local',
        },
      },
    },
    {
      refreshInterval: autoRefresh ? 5000 : 0,
    }
  );

  const {
    data: resourceData,
    error: resourceError,
    mutate: mutateResource,
  } = useQuery(
    '/services/resources/history',
    {
      params: {
        query: {
          remoteNode: appBarContext.selectedRemoteNode || 'local',
        },
      },
    },
    {
      refreshInterval: autoRefresh ? 5000 : 0,
    }
  );

  const workersList = useWorkersList(
    appBarContext.selectedRemoteNode || 'local',
    autoRefresh
  );

  const {
    data: tunnelData,
    error: tunnelError,
    mutate: mutateTunnel,
  } = useQuery(
    '/services/tunnel',
    {
      params: {
        query: {
          remoteNode: appBarContext.selectedRemoteNode || 'local',
        },
      },
    },
    {
      refreshInterval: autoRefresh ? 5000 : 0,
    }
  );

  const handleRefresh = async () => {
    setIsRefreshing(true);
    setRefreshes((count) => count + 1);
    try {
      await Promise.all([
        mutateResource(),
        mutateScheduler(),
        mutateCoordinator(),
        workersList.mutate(),
        mutateTunnel(),
      ]);
      setLastUpdateTime(new Date());
    } finally {
      setIsRefreshing(false);
    }
  };

  // Update timestamp when data changes from auto-refresh
  React.useEffect(() => {
    if (resourceData) {
      setLastUpdateTime(new Date());
    }
  }, [resourceData]);

  return (
    <div className="flex flex-col gap-4">
      {/* Header */}
      <div className="flex flex-col sm:flex-row items-start sm:items-center justify-between gap-3">
        <div>
          <Title>
            <I18nText text={'System Status'} />
          </Title>
          <p className="text-sm text-muted-foreground">
            <I18nText
              text={'Monitor and manage Dagu services and system health'}
            />
          </p>
        </div>
        <PageControls className="flex items-center gap-2">
          <PathsCard />
          {canOpenTerminal && (
            <Button asChild>
              <Link to="/terminal">
                <SquareTerminal className="h-4 w-4" />
                {t('navigation.terminal')}
              </Link>
            </Button>
          )}
          <SchedulerPauseControl />
          <Button
            onClick={() => setAutoRefresh(!autoRefresh)}
            aria-pressed={autoRefresh}
            aria-label={ts('Auto-refresh {state}', {
              state: ts(autoRefresh ? 'enabled' : 'disabled'),
            })}
            title={ts('Toggle auto-refresh (currently {state})', {
              state: ts(autoRefresh ? 'ON' : 'OFF'),
            })}
          >
            <Activity
              className={cn('h-4 w-4', autoRefresh && 'text-success')}
            />
            {autoRefresh ? (
              <I18nText text={'Live'} />
            ) : (
              <I18nText text={'Paused'} />
            )}
          </Button>
          <I18nProps>
            <Button
              size="icon"
              className="in-data-window-toolbar:border-transparent in-data-window-toolbar:bg-transparent"
              onClick={handleRefresh}
              disabled={isRefreshing}
              aria-label="Refresh system status"
              title="Refresh system status"
            >
              <RefreshCw
                className={cn('h-4 w-4', isRefreshing && 'animate-spin')}
              />
            </Button>
          </I18nProps>
        </PageControls>
      </div>

      {/* Services */}
      <div className="flex flex-col gap-4">
        {/* Scheduler Service */}
        <I18nProps>
          <ServiceCard
            title="Scheduler Service"
            instances={
              schedulerData?.schedulers?.map((s: SchedulerInstance) => ({
                instanceId: s.instanceId,
                host: s.host,
                status: s.status,
                startedAt: s.startedAt,
              })) || []
            }
            icon={<Calendar className="h-4 w-4" />}
            isLoading={!schedulerData && !schedulerError}
            error={errorText(schedulerError)}
          />
        </I18nProps>

        {/* Coordinator Service */}
        <I18nProps>
          <ServiceCard
            title="Coordinator Service"
            instances={
              coordinatorData?.coordinators?.map((c: CoordinatorInstance) => ({
                instanceId: c.instanceId,
                host: c.host,
                port: c.port,
                status: c.status,
                startedAt: c.startedAt,
                detail: c.h2cCallers?.length ? (
                  <H2CCallers callers={c.h2cCallers} />
                ) : undefined,
              })) || []
            }
            icon={<Server className="h-4 w-4" />}
            isLoading={!coordinatorData && !coordinatorError}
            error={errorText(coordinatorError)}
          />
        </I18nProps>

        {/* Tunnel Service */}
        <TunnelStatusCard
          data={tunnelData as TunnelStatusResponse}
          isLoading={!tunnelData && !tunnelError}
          error={errorText(tunnelError)}
        />
      </div>

      {/* Workers Status */}
      <h2 className="text-xl font-semibold mt-8 mb-4">
        <I18nText text={'Workers'} />
      </h2>
      {/* Bounded so a long worker list scrolls inside the card. */}
      <div
        className="card-obsidian flex max-h-[60vh] flex-col overflow-hidden"
        style={{ minHeight: '200px' }}
      >
        <WorkerActionsHost
          workers={workersList.workers || []}
          available={workersList.available}
        >
          <WorkersSummary
            workers={workersList.workers || []}
            isLoading={workersList.isLoading}
            errors={workersList.errors}
          />
        </WorkerActionsHost>
      </div>
      <WorkerInvites
        workers={inviteBaseline(workersList)}
        live={autoRefresh}
        refreshes={refreshes}
      />

      {/* Resource Usage */}
      <h2 className="text-xl font-semibold mt-8 mb-4">
        <I18nText text={'Resource Usage'} />
      </h2>
      <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4">
        <I18nProps>
          <ResourceChart
            title="CPU Usage"
            data={resourceData?.cpu}
            color="#73BF69"
            isLoading={!resourceData && !resourceError}
            error={errorText(resourceError)}
          />
        </I18nProps>
        <I18nProps>
          <ResourceChart
            title="Memory Usage"
            data={resourceData?.memory}
            color="#73BF69"
            isLoading={!resourceData && !resourceError}
            error={errorText(resourceError)}
            totalBytes={resourceData?.memoryTotalBytes}
            usedBytes={resourceData?.memoryUsedBytes}
          />
        </I18nProps>
        <I18nProps>
          <ResourceChart
            title="Disk Usage"
            data={resourceData?.disk}
            color="#73BF69"
            isLoading={!resourceData && !resourceError}
            error={errorText(resourceError)}
            totalBytes={resourceData?.diskTotalBytes}
            usedBytes={resourceData?.diskUsedBytes}
          />
        </I18nProps>
        <I18nProps>
          <ResourceChart
            title="Load average"
            data={resourceData?.load}
            color="#73BF69"
            unit=""
            isLoading={!resourceData && !resourceError}
            error={errorText(resourceError)}
          />
        </I18nProps>
      </div>

      {/* Footer */}
      <div className="text-xs text-muted-foreground text-center space-y-1 mb-4">
        <div>
          <I18nText text={'Last updated:'} />{' '}
          {lastUpdateTime.toLocaleTimeString()}
          {autoRefresh && <I18nText text={' • Refreshing every 5 seconds'} />}
        </div>
        <div>
          <I18nText text={'Dagu v'} />
          {config.version}
        </div>
      </div>
    </div>
  );
}

export default SystemStatus;
