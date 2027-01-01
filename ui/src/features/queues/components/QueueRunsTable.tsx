// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { components, DAGRunConditionStatus, Status } from '@/api/v1/schema';
import { Checkbox } from '@/components/ui/checkbox';
import { useConfig } from '@/contexts/ConfigContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import {
  humanizeIdentifier,
  runtimeConditionLabel,
  RuntimeCondition,
} from '@/features/dag-runs/components/common/runtimeConditions';
import { PEEK_SHOWN_ROW, usePeekShown } from '@/features/peek/usePeekOrOpen';
import dayjs from '@/lib/dayjs';
import { cn } from '@/lib/utils';
import { RunStatusChip } from '@/features/dag-runs/components/common/RunStatusChip';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueueSelectionKey } from '../hooks/useQueueSelection';
import { otherNamespace } from '../lib/otherNamespace';
import RunNamespaceLabel from './RunNamespaceLabel';

type QueueDAGRun = components['schemas']['DAGRunSummary'];

interface QueueRunsTableProps {
  items: QueueDAGRun[];
  /**
   * Gets the event, whose Ctrl or Cmd key asks for a new tab. A run of
   * another namespace does not open here.
   */
  onDAGRunClick: (
    dagRun: QueueDAGRun,
    event?: { ctrlKey?: boolean; metaKey?: boolean }
  ) => void;
  selectable?: boolean;
  disableSelection?: boolean;
  headerCheckboxState?: boolean | 'indeterminate';
  isSelected?: (dagRun: QueueDAGRun) => boolean;
  onToggleSelection?: (dagRun: QueueDAGRun) => void;
  onToggleAll?: (checked: boolean) => void;
  showQueuedAt?: boolean;
}

const QUEUED_CONDITION_FALLBACK_PRIORITY = [
  'QueueReady',
  'RunRecordReady',
  'ConcurrencyReady',
  'WorkerReady',
  'WorkerAssignmentReady',
  'StartObserved',
];

function queuedConditionFallbackRank(condition: RuntimeCondition): number {
  const index = QUEUED_CONDITION_FALLBACK_PRIORITY.indexOf(condition.type);
  return index === -1 ? QUEUED_CONDITION_FALLBACK_PRIORITY.length : index;
}

function compareQueuedConditionFallback(
  left: RuntimeCondition,
  right: RuntimeCondition
): number {
  return (
    queuedConditionFallbackRank(left) - queuedConditionFallbackRank(right) ||
    left.type.localeCompare(right.type) ||
    left.status.localeCompare(right.status) ||
    (left.reason ?? '').localeCompare(right.reason ?? '') ||
    (left.checkedAt ?? '').localeCompare(right.checkedAt ?? '')
  );
}

function getQueuedConditionSummary(
  conditions: RuntimeCondition[] | undefined
): RuntimeCondition | undefined {
  const runnable = conditions?.find(
    (condition) =>
      condition.type === 'Runnable' &&
      condition.status !== DAGRunConditionStatus.True
  );
  return (
    runnable ??
    conditions
      ?.filter((condition) => condition.status !== DAGRunConditionStatus.True)
      .sort(compareQueuedConditionFallback)[0]
  );
}

function QueueRunsTable({
  items,
  onDAGRunClick,
  selectable = false,
  disableSelection = false,
  headerCheckboxState = false,
  isSelected,
  onToggleSelection,
  onToggleAll,
  showQueuedAt = false,
}: QueueRunsTableProps) {
  const { ts } = useI18n();
  const config = useConfig();
  const isShown = usePeekShown();
  const pageNamespace = useRequestNamespace();

  const formatDateTime = React.useCallback(
    (datetime: string | undefined): string => {
      if (!datetime) {
        return 'N/A';
      }
      const date = dayjs(datetime);
      const offset = config.tzOffsetInSec;
      const format = 'MMM D, HH:mm:ss';
      return offset !== undefined
        ? date.utcOffset(offset / 60).format(format)
        : date.format(format);
    },
    [config.tzOffsetInSec]
  );

  return (
    <div className="overflow-x-auto">
      <table className="w-full text-xs">
        <thead>
          <tr className="border-b border-border">
            {selectable && (
              <th className="w-10 py-1 px-2 align-middle">
                <div className="flex h-8 w-8 items-center justify-center">
                  <I18nProps>
                    <Checkbox
                      aria-label="Select all loaded queue items"
                      checked={headerCheckboxState}
                      disabled={disableSelection || items.length === 0}
                      onCheckedChange={(checked) =>
                        onToggleAll?.(Boolean(checked))
                      }
                    />
                  </I18nProps>
                </div>
              </th>
            )}
            <th className="text-left py-1 px-2 font-medium text-muted-foreground">
              <I18nText text={'Workflow'} />
            </th>
            <th className="text-left py-1 px-2 font-medium text-muted-foreground">
              <I18nText text={'Status'} />
            </th>
            <th className="text-left py-1 px-2 font-medium text-muted-foreground">
              <I18nText text={'Timing'} />
            </th>
            <th className="text-left py-1 px-2 font-medium text-muted-foreground">
              <I18nText text={'Run ID'} />
            </th>
          </tr>
        </thead>
        <tbody className="divide-y divide-border/50">
          {items.map((dagRun) => {
            const selected = selectable && Boolean(isSelected?.(dagRun));
            // The run pages read the page's namespace only, so a run of
            // another namespace does not open, and its row says why.
            const namespace = otherNamespace(dagRun, pageNamespace);
            const shown =
              !namespace && isShown({ dag: dagRun.name, run: dagRun.dagRunId });
            const queuedConditionSummary =
              dagRun.status === Status.Queued
                ? getQueuedConditionSummary(dagRun.conditions)
                : undefined;

            return (
              <tr
                key={getQueueSelectionKey(dagRun)}
                onClick={
                  namespace
                    ? undefined
                    : (event) => onDAGRunClick(dagRun, event)
                }
                onKeyDown={
                  namespace
                    ? undefined
                    : (event) => {
                        if (event.key === 'Enter' || event.key === ' ') {
                          event.preventDefault();
                          onDAGRunClick(dagRun, event);
                        }
                      }
                }
                role={namespace ? undefined : 'button'}
                tabIndex={namespace ? undefined : 0}
                title={
                  namespace
                    ? ts('This run belongs to namespace {namespace}', {
                        namespace,
                      })
                    : undefined
                }
                data-peek-shown={shown || undefined}
                className={cn(
                  'transition-colors focus:bg-muted/50 focus:outline-none',
                  namespace
                    ? 'cursor-not-allowed'
                    : 'cursor-pointer hover:bg-muted/30',
                  selected && 'bg-muted/20',
                  shown && PEEK_SHOWN_ROW
                )}
              >
                {selectable && (
                  <td
                    className="w-10 py-1.5 px-2 align-middle"
                    onClick={(event) => event.stopPropagation()}
                    onKeyDown={(event) => event.stopPropagation()}
                  >
                    <div className="flex h-8 w-8 items-center justify-center">
                      <Checkbox
                        aria-label={ts('Select {name} {runId}', {
                          name: dagRun.name,
                          runId: dagRun.dagRunId,
                        })}
                        checked={selected}
                        disabled={disableSelection}
                        onCheckedChange={() => onToggleSelection?.(dagRun)}
                      />
                    </div>
                  </td>
                )}
                <td className="py-1.5 px-2 text-xs font-medium">
                  {dagRun.name}
                  <RunNamespaceLabel dagRun={dagRun} />
                  {dagRun.backfillId && (
                    <span
                      className="ml-1.5 rounded border px-1 py-px text-[10px] font-normal text-muted-foreground"
                      title={ts('Backfill {id}', { id: dagRun.backfillId })}
                    >
                      {ts('Backfill')}
                    </span>
                  )}
                </td>
                <td className="py-1.5 px-2">
                  <RunStatusChip
                    name={dagRun.name}
                    dagRunId={namespace ? undefined : dagRun.dagRunId}
                    status={dagRun.status}
                    waitingFor={dagRun.waitingFor}
                    size="xs"
                  >
                    {dagRun.statusLabel}
                  </RunStatusChip>
                </td>
                <td className="py-1.5 px-2 text-xs text-muted-foreground tabular-nums">
                  <div className="flex flex-col gap-0.5">
                    {dagRun.scheduleTime && (
                      <span>
                        <span className="text-muted-foreground">
                          <I18nText text={'Scheduled'} />{' '}
                        </span>
                        {formatDateTime(dagRun.scheduleTime)}
                      </span>
                    )}
                    <span>
                      <span className="text-muted-foreground">
                        {showQueuedAt ? (
                          <I18nText text={'Queued '} />
                        ) : (
                          <I18nText text={'Started '} />
                        )}
                      </span>
                      {formatDateTime(
                        showQueuedAt ? dagRun.queuedAt : dagRun.startedAt
                      )}
                    </span>
                    {queuedConditionSummary && (
                      <span className="max-w-[28rem] whitespace-normal break-words leading-snug">
                        <span className="font-medium text-foreground">
                          {runtimeConditionLabel(queuedConditionSummary)}
                        </span>
                        <span className="text-muted-foreground">: </span>
                        <span className="text-muted-foreground">
                          {queuedConditionSummary.message}
                        </span>
                        {queuedConditionSummary.reason && (
                          <span className="ml-1 text-muted-foreground">
                            <I18nText text={'Reason:'} />{' '}
                            {humanizeIdentifier(queuedConditionSummary.reason)}
                          </span>
                        )}
                        <span className="ml-1 text-muted-foreground">
                          <I18nText text={'Checked'} />{' '}
                          {formatDateTime(queuedConditionSummary.checkedAt)}
                        </span>
                      </span>
                    )}
                  </div>
                </td>
                <td className="py-1.5 px-2 text-xs text-muted-foreground font-mono">
                  {dagRun.dagRunId}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

export default QueueRunsTable;
