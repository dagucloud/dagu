// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * DAGActions component provides action buttons for DAG operations (start, stop, retry).
 *
 * @module features/dags/components/common
 */

import { Checkbox } from '@/components/ui/checkbox';
import { useErrorModal } from '@/components/ui/error-modal';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'; // Import Shadcn Tooltip
import dayjs from '@/lib/dayjs';
import { cn } from '@/lib/utils';
import ActionButton from '@/components/ui/action-button';
import StatusChip from '@/components/ui/status-chip';
import { CircleStop, Play, RotateCcw, X } from 'lucide-react';
import React from 'react';
import { components, Status } from '../../../../api/v1/schema';
import {
  useCanExecute,
  useCanManageProfiles,
} from '../../../../contexts/AuthContext';
import { useRemoteNode } from '../../../../contexts/RemoteNodeContext';
import { useRequestNamespace } from '../../../../contexts/NamespaceContext';
import { useUnsavedChanges } from '../../../../contexts/UnsavedChangesContext';
import { useClient, useQuery } from '../../../../hooks/api';
import { whenEnabled } from '../../../../hooks/queryUtils';
import ConfirmModal from '@/components/ui/confirm-dialog';
import LabeledItem from '@/components/ui/labeled-item';
import { getManualActionState } from '@/features/dag-runs/lib/manualActionState';
import { getDAGRunTerminateActionDetails } from '../../../dag-runs/components/common/terminateAction';
import {
  getRestartAfterStopSec,
  hasActiveServiceRun,
  isServiceDAG,
  restartsByItself,
  type ServiceRestartFields,
} from '@/lib/dagSchedule';
import { DAGContext } from '../../contexts/DAGContext';
import { useProfiles } from '../../hooks/useProfiles';
import { pushRunProgress } from '../dag-execution/RunProgressStack';
import { startRequestBody } from '../dag-execution/startRequest';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';
import { UnsavedRunDialog } from './UnsavedRunDialog';

// The run form holds the schema form libraries: it loads when first opened.
const StartDAGModal = React.lazy(
  () => import('../dag-execution/StartDAGModal')
);

// The Start dialog keeps the last answers through its exit.
const START_MODAL_QUERY_OPTIONS = { keepPreviousData: true } as const;

/**
 * Props for the DAGActions component
 */
type Props = {
  /** Current status of the DAG */
  status?:
    | components['schemas']['DAGRunSummary']
    | components['schemas']['DAGRunDetails'];
  /** File ID of the DAG */
  fileName: string;
  /** DAG definition */
  dag?: components['schemas']['DAG'] | components['schemas']['DAGDetails'];
  /** Whether to show text labels on buttons */
  label?: boolean;
  /** Function to refresh data after actions */
  refresh?: () => void;
  /** Display mode: 'compact' for icon-only, 'full' for text+icon buttons */
  displayMode?: 'compact' | 'full';
  /**
   * Shows only these buttons, with their dialogs. A parent that splits the
   * actions in two places renders two copies, so the one that has the Start
   * button is the only one that opens the start dialog on request.
   */
  only?: ReadonlyArray<'start' | 'stop' | 'retry'>;
  /**
   * Marks the Start, Stop and Retry buttons with a data-ww-action attribute,
   * so that the command palette of the workspace can find them.
   */
  markActions?: boolean;
  /**
   * The Start button is a bar button in the primary style: its text shows on
   * a wide bar, as the text of Retry does, and its icon alone below, with
   * 'Start' as its accessible name and its tooltip.
   */
  barStart?: boolean;
  /**
   * The Start button keeps its Play icon in the layout but does not show it.
   * A host that draws a feedback icon over the button sets it.
   */
  startIconHidden?: boolean;
  /**
   * The service DAG, when the host knows it. While the scheduler starts its
   * runs, it takes the places of Start and Retry.
   */
  service?: ServiceRestartFields;
};

/**
 * DAGActions component provides buttons to start, stop, and retry DAG executions
 */
function DAGActions({
  status,
  fileName,
  dag,
  refresh,
  displayMode = 'compact',
  only,
  markActions = false,
  barStart = false,
  startIconHidden = false,
  service,
}: Props) {
  const shows = (action: 'start' | 'stop' | 'retry') =>
    !only || only.includes(action);
  const hasStartButton = shows('start');
  // A service workflow has one run at a time, and the scheduler starts its
  // next run by itself. Start and Retry do not apply then.
  const isService = dag ? isServiceDAG(dag) : false;
  const serviceActive = hasActiveServiceRun(dag, status);
  const serviceRestarts = isService && restartsByItself(service);
  const startBlocked = serviceActive || serviceRestarts;
  const mark = (action: 'start' | 'stop' | 'retry') =>
    markActions ? action : undefined;
  const { ts } = useI18n();
  const dagContext = React.useContext(DAGContext);
  // Start, Stop, and Retry take the operator role in the namespace.
  const canExecute = useCanExecute();
  const { hasUnsavedChanges, canSave, save } = useUnsavedChanges();
  const { showError } = useErrorModal();
  const { showToast } = useSimpleToast();
  const canManageProfiles = useCanManageProfiles();
  const [isEnqueueModal, setIsEnqueueModal] = React.useState(false);
  // Once opened, the modal stays mounted, so that it can close with its exit.
  const [startModalOpened, setStartModalOpened] = React.useState(false);
  if (isEnqueueModal && !startModalOpened) setStartModalOpened(true);
  // The DAG as the Start dialog read it, or why it could not. Each open reads
  // it again, so that a save just before the open shows in the dialog; the
  // dialog keeps the last read through its exit.
  const [startModalRead, setStartModalRead] = React.useState<{
    dag?: components['schemas']['DAGDetails'];
    error: string | null;
  } | null>(null);
  const [startModalWasOpen, setStartModalWasOpen] = React.useState(false);
  if (isEnqueueModal !== startModalWasOpen) {
    setStartModalWasOpen(isEnqueueModal);
    if (isEnqueueModal) setStartModalRead(null);
  }
  const [isStopModal, setIsStopModal] = React.useState(false);
  const [isRetryModal, setIsRetryModal] = React.useState(false);
  const [isUnsavedChangesModal, setIsUnsavedChangesModal] =
    React.useState(false);
  const [retryDagRunId, setRetryDagRunId] = React.useState<string>('');
  const [stopAllRunning, setStopAllRunning] = React.useState(false);
  // Retry-as-new modal state
  const [retryAsNew, setRetryAsNew] = React.useState(false);
  const [newRunId, setNewRunId] = React.useState('');
  const [dagNameOverride, setDagNameOverride] = React.useState('');
  const [specFromFile, setSpecFromFile] = React.useState(false);
  const [useCurrentDagFile, setUseCurrentDagFile] = React.useState(false);
  const [rescheduleSourceLoading, setRescheduleSourceLoading] =
    React.useState(false);

  const client = useClient();
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const { profiles: runtimeProfiles, isLoading: profilesLoading } = useProfiles(
    { enabled: canManageProfiles }
  );
  const dagSettingsQuery = React.useMemo(
    () =>
      whenEnabled(isEnqueueModal && !!fileName, {
        params: {
          path: { fileName },
          query: { remoteNode },
        },
      }),
    [fileName, isEnqueueModal, remoteNode]
  );
  const { data: dagSettingsData, isLoading: dagSettingsLoading } = useQuery(
    '/dags/{fileName}/settings',
    dagSettingsQuery,
    START_MODAL_QUERY_OPTIONS
  );
  // A workflow that declares dates shows the dates of its default slot in the
  // dialog. This reads them into the cache the dialog's preview reads from.
  const startModalHasDates = (startModalRead?.dag?.dateNames?.length ?? 0) > 0;
  const slotPreviewQuery = React.useMemo(
    () =>
      whenEnabled(isEnqueueModal && startModalHasDates, {
        params: {
          path: { fileName },
          query: { remoteNode },
        },
      }),
    [fileName, isEnqueueModal, remoteNode, startModalHasDates]
  );
  const { isLoading: slotPreviewLoading } = useQuery(
    '/dags/{fileName}/slot-preview',
    slotPreviewQuery
  );
  // A run of any DAG with a dag.run step can be limited to nodes, so the
  // dialog leaves the limit out where this server lists no node. The nodes of
  // a remote server are unknown.
  const isLocal = remoteNode === 'local';
  const canTargetNodes = startModalRead?.dag?.canTargetNodes ?? false;
  const nodeCountQuery = React.useMemo(
    () =>
      whenEnabled(isEnqueueModal && canTargetNodes && isLocal, {
        params: { query: { perPage: 1 } },
      }),
    [canTargetNodes, isEnqueueModal, isLocal]
  );
  const { data: nodeList, error: nodesError } = useQuery(
    '/nodes',
    nodeCountQuery,
    START_MODAL_QUERY_OPTIONS
  );
  const offerNodeLimit =
    canTargetNodes &&
    (!isLocal || !!nodesError || (nodeList?.nodeCount ?? 0) > 0);
  // A retry after an error loads again, which must not close the dialog.
  const nodeCountPending = !!nodeCountQuery && !nodeList && !nodesError;
  // The Start dialog opens once what it lays out is in. A centered dialog
  // that changes height moves its top edge.
  const startModalReady =
    startModalRead !== null &&
    !dagSettingsLoading &&
    !profilesLoading &&
    !slotPreviewLoading &&
    !nodeCountPending;

  React.useEffect(() => {
    if (!isRetryModal || !status?.name || !retryDagRunId) {
      return;
    }

    let cancelled = false;
    setRescheduleSourceLoading(true);

    void (async () => {
      try {
        const { data } = await client.GET('/dag-runs/{name}/{dagRunId}', {
          params: {
            path: {
              name: status.name,
              dagRunId: retryDagRunId,
            },
            query: {
              remoteNode,
            },
          },
        });
        if (cancelled) {
          return;
        }
        const available = Boolean(data?.dagRunDetails?.specFromFile);
        setSpecFromFile(available);
        setUseCurrentDagFile(available);
      } catch {
        if (cancelled) {
          return;
        }
        setSpecFromFile(false);
        setUseCurrentDagFile(false);
      } finally {
        if (!cancelled) {
          setRescheduleSourceLoading(false);
        }
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [client, isRetryModal, remoteNode, retryDagRunId, status?.name]);

  // Auto-open start modal when requested (e.g., from cockpit preview)
  React.useEffect(() => {
    if (dagContext.autoOpenStartModal && hasStartButton && !startBlocked) {
      setIsEnqueueModal(true);
    }
  }, [dagContext.autoOpenStartModal, hasStartButton, startBlocked]);

  React.useEffect(() => {
    if (!isEnqueueModal) {
      return;
    }

    let cancelled = false;
    void (async () => {
      let read: NonNullable<typeof startModalRead>;
      try {
        const { data, error } = await client.GET('/dags/{fileName}', {
          params: {
            path: { fileName },
            query: {
              remoteNode,
            },
          },
        });
        read =
          error || !data?.dag
            ? {
                error:
                  error?.message || 'Failed to load DAG details for execution.',
              }
            : { dag: data.dag, error: null };
      } catch (error) {
        read = {
          error:
            error instanceof Error
              ? error.message
              : 'Failed to load DAG details for execution.',
        };
      }
      if (!cancelled) {
        setStartModalRead(read);
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [client, fileName, isEnqueueModal, remoteNode]);

  /**
   * Reload DAG data after an action is performed
   */
  const reloadData = () => {
    if (refresh) {
      refresh();
    }
  };

  const { isWaiting } = getManualActionState(status);
  const terminateDetails = getDAGRunTerminateActionDetails(status, {
    copy: {
      stopTooltipText: 'Stop the latest run',
      cancelTooltipText: 'Cancel auto-retry for the latest run',
      stopConfirmText: ts('Running steps are canceled.'),
      waitingStopConfirmText: ts(
        'Waiting steps are canceled and the remaining steps do not run.'
      ),
      cancelConfirmText: ts(
        'The failed run will not be retried automatically.'
      ),
    },
  });
  const terminateAction = terminateDetails.action;
  const isSubDAGRun = Boolean(
    status &&
      'rootDAGRunId' in status &&
      status.rootDAGRunId &&
      status.rootDAGRunId !== status.dagRunId
  );

  function showRunProgress(dagRunId: string): void {
    const dagName = startModalRead?.dag?.name || dag?.name || fileName;
    if (!dagName || !dagRunId) {
      return;
    }
    pushRunProgress({ dagName, fileName, dagRunId, remoteNode, namespace });
  }

  // Determine which buttons should be enabled based on current status
  // A DAG that sets disabled: true gets no new run, so it can be neither
  // started nor retried.
  const disabled = dag?.disabled === true;
  const buttonState = {
    enqueue: !disabled,
    terminate: terminateAction !== 'none',
    retry:
      Boolean(status?.dagRunId) &&
      status?.status !== Status.Running &&
      status?.status !== Status.Queued &&
      !isWaiting &&
      !disabled,
  };

  const restartAfterSec = getRestartAfterStopSec(dag, service);

  if (!dag || !canExecute) {
    return <></>;
  }

  const openStart = () => {
    if (hasUnsavedChanges) {
      setIsUnsavedChangesModal(true);
    } else {
      setIsEnqueueModal(true);
    }
  };

  const openRetry = async () => {
    // Get the current URL parameters
    const urlParams = new URLSearchParams(window.location.search);
    const idxParam = urlParams.get('idx');

    // Default to current status dagRunId
    let dagRunIdToUse = status?.dagRunId || '';

    // If we're in the history page or modal history tab with a specific run selected
    const isInHistoryPage = window.location.pathname.includes('/history');
    const isInModalHistoryTab =
      document.querySelector('.dag-modal-content [data-tab="history"]') !==
      null;

    if ((isInHistoryPage || isInModalHistoryTab) && idxParam !== null) {
      try {
        // Get all dag-runs for this DAG to find the correct dagRunId
        const { data } = await client.GET('/dags/{fileName}/dag-runs', {
          params: {
            path: {
              fileName: fileName,
            },
            query: {
              remoteNode,
            },
          },
        });

        if (data?.dagRuns && data.dagRuns.length > 0) {
          // Convert idx to integer
          const selectedIdx = parseInt(idxParam);

          // Get the dag-run at the selected index (reversed order)
          const selectedDagRun = [...data.dagRuns].reverse()[selectedIdx];

          if (selectedDagRun && selectedDagRun.dagRunId) {
            dagRunIdToUse = selectedDagRun.dagRunId;
          }
        }
      } catch (err) {
        console.error('Error fetching dag-runs for retry:', err);
      }
    }

    // Set the dagRunId to use for retry
    setRetryDagRunId(dagRunIdToUse);

    // Show the modal
    setIsRetryModal(true);
  };

  // A disabled button takes no pointer or focus, so on a disabled DAG the
  // wrappers of Start and Retry do, letting the tooltip say why.
  const disabledReason = (
    <I18nText text={'This DAG is disabled, so it gets no new run.'} />
  );

  const startButton = (
    <Tooltip>
      <TooltipTrigger asChild>
        <span tabIndex={disabled ? 0 : undefined}>
          <ActionButton
            label={barStart ? 'wide' : displayMode !== 'compact'}
            variant={
              displayMode !== 'compact' || barStart ? 'primary' : undefined
            }
            icon={
              <Play className={cn('h-4 w-4', startIconHidden && 'invisible')} />
            }
            aria-label={barStart ? ts('Start') : undefined}
            disabled={!buttonState['enqueue']}
            data-ww-action={mark('start')}
            onClick={openStart}
            className="cursor-pointer"
          >
            {/* Hidden with the icon, under the feedback of the host. */}
            <span className={cn(startIconHidden && 'invisible')}>
              <I18nText text={'Start'} />
            </span>
          </ActionButton>
        </span>
      </TooltipTrigger>
      <TooltipContent>
        <p>
          {disabled ? disabledReason : <I18nText text={'Start a new run'} />}
        </p>
      </TooltipContent>
    </Tooltip>
  );

  const stopButton = (
    <Tooltip>
      <TooltipTrigger asChild>
        <ActionButton
          label={displayMode !== 'compact'}
          icon={
            terminateAction === 'cancel' ? (
              <X className="h-4 w-4" />
            ) : (
              <CircleStop className="h-4 w-4" />
            )
          }
          disabled={!buttonState['terminate']}
          data-ww-action={mark('stop')}
          onClick={() => {
            setStopAllRunning(false);
            setIsStopModal(true);
          }}
          className="cursor-pointer"
        >
          {terminateDetails.buttonText}
        </ActionButton>
      </TooltipTrigger>
      <TooltipContent>
        <p>
          {terminateAction === 'stop' && restartAfterSec !== null
            ? ts(
                'Stop this run. It restarts after {seconds} s. Suspend the restarts to stop it for good.',
                { seconds: restartAfterSec }
              )
            : terminateDetails.tooltipText}
        </p>
      </TooltipContent>
    </Tooltip>
  );

  const retryButton = (
    <Tooltip>
      <TooltipTrigger asChild>
        <span tabIndex={disabled ? 0 : undefined}>
          <ActionButton
            label={displayMode !== 'compact'}
            icon={<RotateCcw className="h-4 w-4" />}
            disabled={!buttonState['retry']}
            data-ww-action={mark('retry')}
            onClick={() => void openRetry()}
            className="cursor-pointer"
          >
            <I18nText text={'Retry'} />
          </ActionButton>
        </span>
      </TooltipTrigger>
      <TooltipContent>
        <p>
          {disabled ? disabledReason : <I18nText text={'Retry this run'} />}
        </p>
      </TooltipContent>
    </Tooltip>
  );

  return (
    <TooltipProvider delayDuration={300}>
      <div
        className={cn(
          'flex items-center',
          barStart && (displayMode === 'compact' ? 'space-x-1' : 'space-x-2')
        )}
      >
        {barStart ? (
          // A bar has no Auto mark: it has no Start while the scheduler starts
          // the runs.
          hasStartButton && !startBlocked && startButton
        ) : (
          // A list row or a card keeps Start, Retry and Stop in fixed slots.
          // While the scheduler starts the runs, it takes the slots of Start
          // and Retry.
          <>
            {startBlocked ? (
              (shows('start') || shows('retry')) && <SchedulerSlot />
            ) : (
              <>
                {shows('start') && <ActionSlot>{startButton}</ActionSlot>}
                {shows('retry') && !isSubDAGRun && (
                  <ActionSlot>{retryButton}</ActionSlot>
                )}
              </>
            )}
            {shows('stop') && <ActionSlot>{stopButton}</ActionSlot>}
          </>
        )}

        <I18nProps>
          <ConfirmModal
            title={
              terminateAction === 'cancel'
                ? 'Cancel auto-retry?'
                : stopAllRunning
                  ? 'Stop all running instances?'
                  : 'Stop this run?'
            }
            buttonText={terminateDetails.buttonText}
            visible={isStopModal}
            dismissModal={() => {
              setIsStopModal(false);
              setStopAllRunning(false);
            }}
            onSubmit={async () => {
              setIsStopModal(false);

              // If stopAllRunning is checked, use the stop-all endpoint
              if (terminateDetails.offersStopAll && stopAllRunning) {
                const { error } = await client.POST(
                  '/dags/{fileName}/stop-all',
                  {
                    params: {
                      path: { fileName },
                      query: {
                        remoteNode,
                      },
                    },
                  }
                );
                if (error) {
                  console.error('Stop all API error:', error);
                  showError(
                    error.message || 'Failed to stop all DAG instances',
                    'Some instances may have already completed or the worker is unavailable.'
                  );
                  return;
                }
                setStopAllRunning(false);
                showToast('Stop signal sent to all running instances');
                reloadData();
              } else {
                // Use dag-run API - requires DAG name and ID
                if (status?.name && status?.dagRunId) {
                  const { error } = await client.POST(
                    '/dag-runs/{name}/{dagRunId}/stop',
                    {
                      params: {
                        query: {
                          remoteNode,
                        },
                        path: {
                          name: status.name,
                          dagRunId: status.dagRunId,
                        },
                      },
                    }
                  );
                  if (error) {
                    console.error('Stop dag-run API error:', error);
                    showError(
                      error.message || terminateDetails.errorTitle,
                      terminateDetails.errorDescription
                    );
                    return;
                  }
                  showToast(terminateDetails.successText);
                  reloadData();
                } else {
                  console.error('Cannot stop DAG: missing DAG name or run ID');
                  showError(
                    'Cannot stop DAG: missing DAG name or run ID',
                    'Please ensure you have selected a valid DAG run.'
                  );
                }
              }
            }}
          >
            <div>
              <p className="mb-2">
                {terminateDetails.offersStopAll && stopAllRunning ? (
                  <I18nText
                    text={
                      'Running steps in every instance of this workflow are canceled.'
                    }
                  />
                ) : (
                  terminateDetails.confirmText
                )}
              </p>
              {!stopAllRunning && status?.name && (
                <I18nProps>
                  <LabeledItem label="Workflow">
                    <span className="font-mono text-sm">{status.name}</span>
                  </LabeledItem>
                </I18nProps>
              )}
              {!stopAllRunning && status?.dagRunId && (
                <I18nProps>
                  <LabeledItem label="Run ID">
                    <span className="font-mono text-sm">{status.dagRunId}</span>
                  </LabeledItem>
                </I18nProps>
              )}
              {!stopAllRunning && status?.startedAt && (
                <I18nProps>
                  <LabeledItem label="Started At">
                    <span className="text-sm">
                      {dayjs(status.startedAt).format('YYYY-MM-DD HH:mm:ss Z')}
                    </span>
                  </LabeledItem>
                </I18nProps>
              )}
              {!stopAllRunning && status?.status !== undefined && (
                <I18nProps>
                  <LabeledItem label="Status">
                    <StatusChip
                      status={status.status}
                      waitingFor={status.waitingFor}
                      size="sm"
                    >
                      {status.statusLabel || ''}
                    </StatusChip>
                  </LabeledItem>
                </I18nProps>
              )}
              {terminateDetails.offersStopAll && (
                <div className="mt-4 flex items-center space-x-2 p-2 bg-warning-muted rounded border border-warning/30">
                  <Checkbox
                    id="stop-all"
                    checked={stopAllRunning}
                    onCheckedChange={(checked) =>
                      setStopAllRunning(checked as boolean)
                    }
                    className="border-warning data-[state=checked]:bg-warning data-[state=checked]:border-warning data-[state=checked]:text-black"
                  />
                  <label
                    htmlFor="stop-all"
                    className="text-sm font-medium leading-none peer-disabled:cursor-not-allowed peer-disabled:opacity-70 text-warning"
                  >
                    <I18nText text={'Stop all running instances'} />
                  </label>
                </div>
              )}
            </div>
          </ConfirmModal>
        </I18nProps>
        <I18nProps>
          <ConfirmModal
            title={retryAsNew ? 'Reschedule as a new run?' : 'Retry this run?'}
            buttonText={retryAsNew ? 'Reschedule' : 'Retry'}
            visible={isRetryModal}
            dismissModal={() => {
              setIsRetryModal(false);
              setRetryAsNew(false);
              setNewRunId('');
              setDagNameOverride('');
              setSpecFromFile(false);
              setUseCurrentDagFile(false);
            }}
            onSubmit={async () => {
              setIsRetryModal(false);

              // Use dag-run API - requires DAG name and ID
              if (status?.name && retryDagRunId) {
                if (retryAsNew) {
                  // Use reschedule endpoint for retry-as-new
                  const { error, data } = await client.POST(
                    '/dag-runs/{name}/{dagRunId}/reschedule',
                    {
                      params: {
                        path: {
                          name: status.name,
                          dagRunId: retryDagRunId,
                        },
                        query: {
                          remoteNode,
                        },
                      },
                      body: {
                        dagRunId: newRunId || undefined, // Auto-generate if empty
                        ...(dagNameOverride
                          ? { dagName: dagNameOverride }
                          : {}),
                        useCurrentDagFile,
                      },
                    }
                  );
                  if (error) {
                    showError(
                      error.message || 'Failed to reschedule DAG run',
                      'Check if the worker is running and the DAG definition is valid.'
                    );
                    // Reset state on error
                    setRetryAsNew(false);
                    setNewRunId('');
                    setDagNameOverride('');
                    setSpecFromFile(false);
                    setUseCurrentDagFile(false);
                    return;
                  }
                  // Show success message with new run ID
                  if (data?.dagRunId) {
                    showToast(`New DAG run created: ${data.dagRunId}`);
                  }
                  // Reset state after success
                  setRetryAsNew(false);
                  setNewRunId('');
                  setDagNameOverride('');
                  setSpecFromFile(false);
                  setUseCurrentDagFile(false);
                } else {
                  // Use retry endpoint for regular retry
                  const { error } = await client.POST(
                    '/dag-runs/{name}/{dagRunId}/retry',
                    {
                      params: {
                        path: {
                          name: status.name,
                          dagRunId: retryDagRunId,
                        },
                        query: {
                          remoteNode,
                        },
                      },
                      body: {
                        dagRunId: retryDagRunId,
                      },
                    }
                  );
                  if (error) {
                    showError(
                      error.message || 'Failed to retry DAG run',
                      'Check if the worker is running and accessible.'
                    );
                    return;
                  }
                  showToast('Retry started');
                }
                reloadData();
              } else {
                console.error('Cannot retry DAG: missing DAG name or run ID');
                showError(
                  'Cannot retry DAG: missing DAG name or run ID',
                  'Please ensure you have selected a valid DAG run.'
                );
              }
            }}
          >
            {/* Keep modal content structure */}
            <div className="space-y-3">
              <I18nProps>
                <LabeledItem label="Workflow">
                  <span className="font-mono text-sm">
                    {status?.name || 'N/A'}
                  </span>
                </LabeledItem>
              </I18nProps>
              <I18nProps>
                <LabeledItem label="Run ID">
                  <span className="font-mono text-sm">
                    {retryDagRunId || status?.dagRunId || 'N/A'}
                  </span>
                </LabeledItem>
              </I18nProps>
              {status?.startedAt && (
                <I18nProps>
                  <LabeledItem label="Started At">
                    <span className="text-sm">
                      {dayjs(status.startedAt).format('YYYY-MM-DD HH:mm:ss Z')}
                    </span>
                  </LabeledItem>
                </I18nProps>
              )}
              {status?.status !== undefined && (
                <I18nProps>
                  <LabeledItem label="Status">
                    <StatusChip
                      status={status.status}
                      waitingFor={status.waitingFor}
                      size="sm"
                    >
                      {status.statusLabel || ''}
                    </StatusChip>
                  </LabeledItem>
                </I18nProps>
              )}

              {/* Reschedule checkbox */}
              <div className="flex items-center space-x-2 pt-2 border-t">
                <Checkbox
                  id="reschedule-dag"
                  checked={retryAsNew}
                  onCheckedChange={(checked) =>
                    setRetryAsNew(checked as boolean)
                  }
                  className="border-border"
                />
                <Label
                  htmlFor="reschedule-dag"
                  className="cursor-pointer text-sm"
                >
                  <I18nText text={'Reschedule as a new run'} />
                </Label>
              </div>

              {/* Conditional inputs when reschedule is checked */}
              {retryAsNew && (
                <div className="space-y-3 pt-2">
                  <div className="space-y-1.5">
                    <Label htmlFor="new-dagrun-id-dag" className="text-sm">
                      <I18nText text={'New run ID (optional)'} />
                    </Label>
                    <I18nProps>
                      <Input
                        id="new-dagrun-id-dag"
                        placeholder="Auto-generated if empty"
                        value={newRunId}
                        onChange={(e) => setNewRunId(e.target.value)}
                        className="h-8 text-sm"
                      />
                    </I18nProps>
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="dag-name-override-dag" className="text-sm">
                      <I18nText text={'DAG Name Override (optional)'} />
                    </Label>
                    <Input
                      id="dag-name-override-dag"
                      placeholder={`Leave empty to use: ${status?.name || 'original'}`}
                      value={dagNameOverride}
                      onChange={(e) => setDagNameOverride(e.target.value)}
                      className="h-8 text-sm"
                    />
                  </div>
                  <div className="flex items-center space-x-2">
                    <Checkbox
                      id="use-current-dag-file-dag"
                      checked={useCurrentDagFile}
                      disabled={rescheduleSourceLoading || !specFromFile}
                      onCheckedChange={(checked) =>
                        setUseCurrentDagFile(checked as boolean)
                      }
                      className="border-border"
                    />
                    <div className="space-y-0.5">
                      <Label
                        htmlFor="use-current-dag-file-dag"
                        className="cursor-pointer text-sm"
                      >
                        <I18nText text={'Use original DAG file'} />
                      </Label>
                      <p className="text-xs text-muted-foreground">
                        {specFromFile ? (
                          <I18nText
                            text={
                              'Use the current spec from the original DAG file instead of the stored YAML snapshot.'
                            }
                          />
                        ) : (
                          <I18nText
                            text={
                              'Stored YAML snapshot will be used because the original DAG file is not available.'
                            }
                          />
                        )}
                      </p>
                    </div>
                  </div>
                </div>
              )}
            </div>
          </ConfirmModal>
        </I18nProps>
        {(isEnqueueModal || startModalOpened) && (
          <React.Suspense fallback={null}>
            <StartDAGModal
              dag={startModalRead?.dag}
              fileName={fileName}
              visible={isEnqueueModal && startModalReady}
              loadError={startModalRead?.error ?? null}
              action={dagContext.forceEnqueue ? 'enqueue' : undefined}
              profiles={runtimeProfiles}
              defaultProfile={dagSettingsData?.profile}
              offerNodeLimit={offerNodeLimit}
              onSubmit={async (request) => {
                const { immediate } = request;
                if (dagContext.onEnqueue) {
                  const result = await dagContext.onEnqueue(request);
                  const startedRunId =
                    typeof result === 'string' && result
                      ? result
                      : request.dagRunId;
                  if (startedRunId) {
                    showRunProgress(startedRunId);
                  }
                  showToast(immediate ? 'DAG run started' : 'DAG run enqueued');
                  reloadData();
                  return;
                }

                const body = startRequestBody(request);

                // Use /start endpoint if immediate is true, otherwise use /enqueue
                const { data, error } = await (immediate
                  ? client.POST('/dags/{fileName}/start', {
                      params: {
                        path: {
                          fileName: fileName,
                        },
                        query: {
                          remoteNode,
                        },
                      },
                      body,
                    })
                  : client.POST('/dags/{fileName}/enqueue', {
                      params: {
                        path: {
                          fileName: fileName,
                        },
                        query: {
                          remoteNode,
                        },
                      },
                      body,
                    }));
                if (error) {
                  throw new Error(
                    error.message || 'Failed to start DAG execution.'
                  );
                }

                if (data?.dagRunId) {
                  showRunProgress(data.dagRunId);
                }
                showToast(immediate ? 'DAG run started' : 'DAG run enqueued');
                for (const warning of data?.warnings ?? []) {
                  showToast(warning, { variant: 'info' });
                }
                // Just refresh the current page data
                reloadData();
              }}
              dismissModal={() => setIsEnqueueModal(false)}
            />
          </React.Suspense>
        )}
        <UnsavedRunDialog
          visible={isUnsavedChangesModal}
          canSave={canSave}
          onDismiss={() => setIsUnsavedChangesModal(false)}
          onRunSaved={() => {
            setIsUnsavedChangesModal(false);
            setIsEnqueueModal(true);
          }}
          onSaveAndRun={() => {
            // The dialog closes first: a failed save shows its errors.
            setIsUnsavedChangesModal(false);
            void save().then((saved) => {
              if (saved) setIsEnqueueModal(true);
            });
          }}
        />
      </div>
    </TooltipProvider>
  );
}

/** The fixed slot of one action in a list row or card. */
function ActionSlot({ children }: { children: React.ReactNode }) {
  return <span className="flex w-10 shrink-0 justify-center">{children}</span>;
}

/**
 * Takes the slots of Start and Retry while the scheduler starts the runs of a
 * service DAG.
 */
function SchedulerSlot() {
  return (
    <span className="flex w-20 shrink-0 justify-center">
      <span className="flex h-6 w-16 items-center justify-center rounded-full bg-muted text-xs text-muted-foreground">
        <I18nText text={'Auto'} />
      </span>
    </span>
  );
}

export default DAGActions;
