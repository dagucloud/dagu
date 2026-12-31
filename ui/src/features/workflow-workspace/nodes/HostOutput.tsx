// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { X } from 'lucide-react';
import { useEffect, useRef } from 'react';
import { NodeRunStatus, type components } from '@/api/v1/schema';
import { IconButton } from '@/components/ui/icon-button';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useBoundedDAGRunDetails } from '@/features/dag-runs/hooks/useBoundedDAGRunDetails';
import NodeStatusChip from '@/features/dags/components/common/NodeStatusChip';
import { usePageVisible } from '@/hooks/usePageVisible';
import { useI18n } from '@/i18n/I18nProvider';
import { isNotFoundQueryError, readFailure } from '@/lib/queryErrors';
import { isActiveNodeStatus } from '@/lib/status-utils';
import { stepsWithLog } from '../data/runFacts';
import type { ApiDAGRunDetails, ApiNode } from '../data/types';
import { useDockHidden } from '../dock/FreezeWhenHidden';
import { LoadFailure } from './LoadFailure';
import {
  NODE_RUN_LABEL,
  NODE_RUN_STATUS,
  rootRunPath,
  useHostRun,
} from './nodeRuns';
import { holdOnUse, useShownStep } from './shownStep';
import { StepPicker } from './StepPicker';
import { StepTail } from './StepTail';

type NodeRun = components['schemas']['NodeRun'];

const CHILD_POLL_MS = 2000;
const CHILD_RETRY_MS = 1000;

/** Statuses of a host whose child run, if it names one, is of an earlier attempt. */
const DID_NOT_RUN: ReadonlySet<NodeRunStatus> = new Set([
  NodeRunStatus.not_started,
  NodeRunStatus.disabled,
  NodeRunStatus.removed,
]);

/** The output of one host of a step with nodes. */
export function HostOutput({
  details,
  step,
  host,
  listed,
  onClose,
}: {
  /** The run that holds the step. */
  details: ApiDAGRunDetails;
  step: ApiNode;
  host: string;
  /** The run of the host, when the host list has it. */
  listed: NodeRun | undefined;
  /** Closes the output. Without it, the output cannot be closed. */
  onClose?(): void;
}) {
  const { ts } = useI18n();
  const run = useHostRun(details, step.step.name, host, listed);
  return (
    <section aria-label={host} className="min-w-0 rounded border">
      <header className="flex min-h-8 flex-wrap items-center gap-2 bg-muted/50 px-2 py-1">
        <span className="break-all font-mono font-semibold">{host}</span>
        {run && (
          <NodeStatusChip status={NODE_RUN_STATUS[run.status]} size="sm">
            {NODE_RUN_LABEL[run.status] ?? run.status}
          </NodeStatusChip>
        )}
        {run?.failedStep && (
          <span className="text-destructive">
            {ts('Failed at {step}', { step: run.failedStep })}
          </span>
        )}
        {onClose && (
          <IconButton
            icon={X}
            size="sm"
            label={ts('Close {name}', { name: host })}
            onClick={onClose}
            className="ml-auto"
          />
        )}
      </header>
      {run?.dagRunId && !DID_NOT_RUN.has(run.status) ? (
        <ChildOutput
          key={run.dagRunId}
          parent={details}
          run={run}
          childRunId={run.dagRunId}
        />
      ) : (
        <p className="p-2 text-muted-foreground">
          {ts(
            run?.status === NodeRunStatus.not_started &&
              isActiveNodeStatus(step.status)
              ? 'Waiting for execution...'
              : 'No output recorded.'
          )}
        </p>
      )}
    </section>
  );
}

/** The output of the child run of a host, one step at a time. */
function ChildOutput({
  parent,
  run,
  childRunId,
}: {
  parent: ApiDAGRunDetails;
  run: NodeRun;
  childRunId: string;
}) {
  const { ts } = useI18n();
  const live = run.status === NodeRunStatus.running;
  const { child, error, reread } = useChildRun(parent, run, childRunId, live);
  const failed = !!readFailure(error);
  const steps = child ? stepsWithLog(child) : [];
  const { step, pick, hold } = useShownStep(steps, run.failedStep);

  return (
    <div className="space-y-1 px-2 pb-2 pt-1" {...holdOnUse(hold)}>
      {failed && (
        <LoadFailure onRetry={reread}>
          {ts('Failed to load DAG run details')}
        </LoadFailure>
      )}
      {child && step ? (
        <StepTail
          key={step.step.name}
          details={child}
          step={step}
          live={live && isActiveNodeStatus(step.status)}
          picker={
            steps.length > 1 && (
              <StepPicker steps={steps} step={step} onPick={pick} />
            )
          }
        />
      ) : (
        !failed && (
          <p className="text-muted-foreground">
            {child?.error ||
              ts(
                !child && !error
                  ? 'Loading...'
                  : live
                    ? 'Waiting for execution...'
                    : 'No output recorded.'
              )}
          </p>
        )
      )}
    </div>
  );
}

/**
 * Follows the child run of a host over its live stream. While `live` and shown,
 * it polls instead when there is no stream.
 */
function useChildRun(
  parent: ApiDAGRunDetails,
  run: NodeRun,
  childRunId: string,
  live: boolean
) {
  const remoteNode = useRemoteNode();
  const root = rootRunPath(parent);
  const pageVisible = usePageVisible();
  const dockHidden = useDockHidden();
  const watched = live && pageVisible && !dockHidden;
  const { data, error, refresh } = useBoundedDAGRunDetails({
    target: {
      remoteNode,
      name: run.dagName ?? '',
      dagRunId: childRunId,
      parentName: root.name,
      parentDAGRunId: root.dagRunId,
      subDAGRunId: childRunId,
    },
    pollIntervalMs: watched ? CHILD_POLL_MS : 0,
  });

  // A host is running for a moment before its child run is recorded. Each read
  // that fails has a new error, which sets the timer of the next one.
  const unrecorded = !data && isNotFoundQueryError(error);
  useEffect(() => {
    if (!watched || !unrecorded) return;
    const timer = setTimeout(() => void refresh(), CHILD_RETRY_MS);
    return () => clearTimeout(timer);
  }, [watched, unrecorded, error, refresh]);

  // The host can end between two polls: the last read has the final statuses.
  const wasLive = useRef(live);
  useEffect(() => {
    if (wasLive.current && !live) void refresh();
    wasLive.current = live;
  }, [live, refresh]);

  return { child: data, error, reread: () => void refresh() };
}
