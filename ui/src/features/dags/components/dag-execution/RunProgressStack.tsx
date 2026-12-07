// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { X } from 'lucide-react';
import { createPortal } from 'react-dom';
import { useNavigate } from 'react-router-dom';
import { Status } from '@/api/v1/schema';
import LoadingIndicator from '@/components/ui/loading-indicator';
import { getNotificationRoot } from '@/components/ui/notification-root';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import {
  ProjectScopeProvider,
  usePageLeaveGuard,
  useRequestProject,
} from '@/contexts/ProjectContext';
import { RunStatusChip } from '@/features/dag-runs/components/common/RunStatusChip';
import { Button } from '@/components/ui/button';
import { useBoundedDAGRunDetails } from '@/features/dag-runs/hooks/useBoundedDAGRunDetails';
import { buildDAGPageURL } from '@/features/dag-runs/lib/dagRunUrls';
import { useI18n } from '@/i18n/I18nProvider';
import { projectLink } from '@/lib/project';

type RunProgressItem = {
  id: string;
  dagName: string;
  /** The workflow file of the run page; the DAG name when absent. */
  fileName?: string;
  dagRunId: string;
  remoteNode: string;
  /** The project the run started in, or '' while projects are off. */
  project: string;
};

export type AddRunProgressInput = Omit<RunProgressItem, 'id'>;

const RUN_PROGRESS_EVENT = 'dagu:run-progress';
const MAX_STACKED_RUNS = 5;
const SUCCESS_DISMISS_MS = 5000;

function shouldAutoDismiss(status: Status | undefined): boolean {
  return status === Status.Success || status === Status.PartialSuccess;
}

function runKey(run: AddRunProgressInput): string {
  return `${run.remoteNode}:${run.project}:${run.dagName}:${run.dagRunId}`;
}

export function pushRunProgress(run: AddRunProgressInput): void {
  window.dispatchEvent(
    new CustomEvent<AddRunProgressInput>(RUN_PROGRESS_EVENT, { detail: run })
  );
}

function RunProgressStack() {
  const { ts } = useI18n();
  const navigate = useNavigate();
  const project = useRequestProject();
  const guardLeave = usePageLeaveGuard();
  const [runs, setRuns] = React.useState<RunProgressItem[]>([]);

  const addRun = React.useCallback((run: AddRunProgressInput) => {
    const item = { ...run, id: runKey(run) };
    setRuns((current) =>
      [item, ...current.filter((existing) => existing.id !== item.id)].slice(
        0,
        MAX_STACKED_RUNS
      )
    );
  }, []);

  React.useEffect(() => {
    const handleRunProgress = (event: Event) => {
      const run = (event as CustomEvent<AddRunProgressInput>).detail;
      if (!run?.dagName || !run.dagRunId || !run.remoteNode) {
        return;
      }
      addRun(run);
    };

    window.addEventListener(RUN_PROGRESS_EVENT, handleRunProgress);
    return () =>
      window.removeEventListener(RUN_PROGRESS_EVENT, handleRunProgress);
  }, [addRun]);

  const dismissRun = React.useCallback((id: string) => {
    setRuns((current) => current.filter((run) => run.id !== id));
  }, []);

  // A click on a card leaves the notification: the run page shows the run.
  // A run of another project switches to it, so a page with a draft asks.
  const openRun = React.useCallback(
    (run: RunProgressItem) => {
      const open = () => {
        dismissRun(run.id);
        navigate(
          projectLink(
            buildDAGPageURL({
              fileName: run.fileName ?? run.dagName,
              remoteNode: run.remoteNode,
              run: run.dagRunId,
            }),
            run.project
          )
        );
      };
      if (run.project && run.project !== project) guardLeave(open);
      else open();
    },
    [dismissRun, guardLeave, navigate, project]
  );

  if (runs.length === 0) return null;
  // The cards are in the stack of the notifications, with the toasts.
  return createPortal(
    <div
      aria-label={ts('Run progress stack')}
      className="flex flex-col-reverse gap-2"
    >
      {runs.map((run) => (
        // A card reads its run in the project the run started in.
        <ProjectScopeProvider key={run.id} project={run.project}>
          <RunProgressCard
            run={run}
            // A stream per project would hold a browser connection each.
            live={run.project === project}
            onOpen={() => openRun(run)}
            onDismiss={() => dismissRun(run.id)}
          />
        </ProjectScopeProvider>
      ))}
    </div>,
    getNotificationRoot()
  );
}

function RunProgressCard({
  run,
  live,
  onOpen,
  onDismiss,
}: {
  run: RunProgressItem;
  /** Whether the card follows its run over the stream of the page. */
  live: boolean;
  onOpen: () => void;
  onDismiss: () => void;
}) {
  const { ts } = useI18n();
  const { data: dagRun, isLoading } = useBoundedDAGRunDetails({
    target: {
      remoteNode: run.remoteNode,
      name: run.dagName,
      dagRunId: run.dagRunId,
    },
    enabled: true,
    pollIntervalMs: 2000,
    live,
  });

  React.useEffect(() => {
    if (!shouldAutoDismiss(dagRun?.status)) {
      return;
    }
    const timer = window.setTimeout(onDismiss, SUCCESS_DISMISS_MS);
    return () => window.clearTimeout(timer);
  }, [dagRun?.status, onDismiss]);

  return (
    <div className="pointer-events-auto relative overflow-hidden rounded-lg border border-border bg-card text-card-foreground shadow-lg">
      <button
        type="button"
        aria-label={ts('Open run progress for {dagRunId}', {
          dagRunId: run.dagRunId,
        })}
        onClick={onOpen}
        className="block w-full px-4 py-3 pr-11 text-left transition-colors hover:bg-muted/70 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background"
      >
        <div className="flex items-center gap-2">
          <span className="min-w-0 flex-1 truncate text-sm font-medium">
            {dagRun?.name || run.dagName}
          </span>
          {dagRun?.status != null ? (
            // The chip reads the node of the run, not the one of the app bar.
            <RemoteNodeProvider remoteNode={run.remoteNode}>
              <RunStatusChip
                name={dagRun.name}
                dagRunId={dagRun.dagRunId}
                status={dagRun.status}
                size="xs"
              >
                {dagRun.statusLabel}
              </RunStatusChip>
            </RemoteNodeProvider>
          ) : isLoading ? (
            <LoadingIndicator />
          ) : null}
        </div>
        <div className="mt-1 truncate font-mono text-xs text-muted-foreground">
          {dagRun?.dagRunId || run.dagRunId}
        </div>
      </button>
      <Button
        type="button"
        variant="ghost"
        size="icon-sm"
        aria-label={ts('Dismiss run progress')}
        className="absolute right-2 top-2"
        onClick={onDismiss}
      >
        <X className="h-4 w-4" />
      </Button>
    </div>
  );
}

export default RunProgressStack;
