import React from 'react';
import { components } from '../../../../api/v1/schema';
import { useRemoteNode } from '../../../../contexts/RemoteNodeContext';
import DAGStatus from '../../../../features/dags/components/DAGStatus';
import type { StatusTab } from '../../../../features/dags/components/DAGStatus';
import { cn } from '../../../../lib/utils';
import { DAGRunContext } from '../../contexts/DAGRunContext';
import { useBoundedDAGRunDetails } from '../../hooks/useBoundedDAGRunDetails';
import { useLiveRetryParentUnavailable } from '../../hooks/useLiveRetryParentUnavailable';
import DAGRunHeader from './DAGRunHeader';

type DAGRunDetailsContentProps = {
  name: string;
  dagRun: components['schemas']['DAGRunDetails'];
  refreshFn: (retriedAttemptId?: string) => void;
  dagRunId?: string;
  initialTab?: StatusTab;
  activeTab?: StatusTab;
  onTabChange?: (tab: StatusTab) => void;
  fillHeight?: boolean;
  onTabSelect?: (tab: StatusTab) => void;
  initialStepName?: string;
  onStepSelect?: (stepName: string | undefined) => void;
};

const DAGRunDetailsContent: React.FC<DAGRunDetailsContentProps> = ({
  name,
  dagRun,
  refreshFn,
  dagRunId = 'latest',
  initialTab = 'status',
  activeTab,
  onTabChange,
  fillHeight = false,
  onTabSelect,
  initialStepName,
  onStepSelect,
}) => {
  const remoteNode = useRemoteNode();
  const isSubDAGRun =
    dagRun.rootDAGRunId !== dagRun.dagRunId &&
    Boolean(dagRun.rootDAGRunId && dagRun.rootDAGRunName);
  const { data: rootDAGRun, refresh: refreshRootDAGRun } =
    useBoundedDAGRunDetails({
      target: isSubDAGRun
        ? {
            remoteNode,
            name: dagRun.rootDAGRunName,
            dagRunId: dagRun.rootDAGRunId,
          }
        : null,
      enabled: isSubDAGRun,
      pollIntervalMs: isSubDAGRun ? 2000 : 0,
    });
  const liveParentUnavailable = useLiveRetryParentUnavailable(dagRun, rootDAGRun);
  const refresh = React.useCallback(
    (retriedAttemptId?: string) => {
      refreshFn(retriedAttemptId);
      void refreshRootDAGRun();
    },
    [refreshFn, refreshRootDAGRun]
  );

  return (
    <DAGRunContext.Provider
      value={{
        refresh,
        name: name || '',
        dagRunId: dagRunId || '',
        rootStatus: rootDAGRun?.status,
        rootRetryDisabled: rootDAGRun?.retryDisabled,
        liveParentUnavailable,
      }}
    >
      <div
        className={cn('flex w-full flex-col', fillHeight && 'h-full min-h-0')}
      >
        {/* Display breadcrumbs and DAG-run details in the header */}
        <DAGRunHeader
          dagRun={dagRun}
          rootDAGRun={rootDAGRun ?? undefined}
          refreshFn={refresh}
        />

        <div className={cn('flex-1', fillHeight && 'min-h-0')}>
          <DAGStatus
            dagRun={dagRun}
            fileName={name || ''}
            initialTab={initialTab}
            activeTab={activeTab}
            onTabChange={onTabChange}
            fillHeight={fillHeight}
            onTabSelect={onTabSelect}
            initialStepName={initialStepName}
            onStepSelect={onStepSelect}
            showRunMeta={false}
          />
        </div>
      </div>
    </DAGRunContext.Provider>
  );
};

export default DAGRunDetailsContent;
