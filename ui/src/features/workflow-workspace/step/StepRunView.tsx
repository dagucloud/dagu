// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import {
  ChatHistoryTab,
  hasChatHistory,
} from '@/features/dags/components/chat-history/ChatHistoryTab';
import {
  findRunNode,
  isRunActive,
} from '@/features/visual-editor/run/stepRunInfo';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import { isUnstartedNodeStatus } from '@/lib/status-utils';
import type { ApiDAGRunDetails, ApiNode } from '../contracts';
import { useWorkspaceData } from '../data/context';
import { StepDeclared } from './StepDeclared';
import { StepFacts } from './StepFacts';
import { StepLogPane } from './StepLogPane';
import { StepManualActions } from './StepManualActions';

export interface StepRunTarget {
  /** Server step name in the selected run. */
  step: string;
  stream?: 'stdout' | 'stderr';
  /** -> ForeachBodyStepLog with { stepName: step, item } */
  foreach?: { item: string; bodyStep: string };
  /** The step belongs to this sub run of the selected root run. */
  subRun?: { dagName: string; subDAGRunId: string };
}

export interface StepRunViewProps {
  target: StepRunTarget;
  /** Only 'logs' mounts StepLog or ForeachBodyStepLog. */
  variant: 'facts' | 'logs';
  onOpenLogs?(t: StepRunTarget): void;
}

const ACTIVE_SUB_RUN_REFRESH_MS = 2000;

/**
 * The run that holds the target step, the step's node in it, and, for a sub
 * run, a way to read it again after an action on it: a finished sub run is
 * not polled.
 */
function useTargetRun(target: StepRunTarget): {
  holder: ApiDAGRunDetails | null;
  node: ApiNode | undefined;
  reread?: () => void;
} {
  const { run } = useWorkspaceData('StepRunView');
  const remoteNode = useRemoteNode();
  const subDAGRunId = target.subRun?.subDAGRunId;
  const { data, mutate } = useQuery(
    '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}',
    whenEnabled(!!subDAGRunId && !!run.ref, {
      params: {
        path: {
          name: run.ref?.name ?? '',
          dagRunId: run.ref?.runId ?? '',
          subDAGRunId: subDAGRunId ?? '',
        },
        query: { remoteNode },
      },
    }),
    {
      refreshInterval: (latest) =>
        isRunActive(latest?.dagRunDetails) ? ACTIVE_SUB_RUN_REFRESH_MS : 0,
    }
  );
  if (subDAGRunId) {
    const details = data?.dagRunDetails ?? null;
    return {
      holder: details,
      node: findRunNode(details ?? undefined, target.step),
      reread: () => void mutate(),
    };
  }
  return { holder: run.details, node: run.nodeByStep.get(target.step) };
}

/**
 * The transcript of a chat or agent step that started, or of a chat step
 * whose message waits for its turn.
 */
function StepChat({
  holder,
  node,
  onChanged,
}: {
  holder: ApiDAGRunDetails | null;
  node: ApiNode | undefined;
  onChanged?(): void;
}) {
  const { ts } = useI18n();
  const { refresh } = useWorkspaceData('StepChat');
  if (!holder || !node || !hasChatHistory(node)) return null;
  if (isUnstartedNodeStatus(node.status) && !node.chat?.messagePending) {
    return null;
  }
  return (
    <section className="space-y-1" aria-label={ts('Chat')}>
      <div className="text-xs font-medium text-muted-foreground">
        {ts('Chat')}
      </div>
      <ChatHistoryTab
        dagRun={holder}
        stepName={node.step.name}
        onChanged={() => {
          onChanged?.();
          void refresh();
        }}
      />
    </section>
  );
}

/**
 * Every run fact and action of one step. 'facts' goes in the OUTPUT column
 * of the step view, as a region named '<step> run'; 'logs' goes in the dock
 * and is the only one with a log.
 */
export function StepRunView({ target, variant, onOpenLogs }: StepRunViewProps) {
  const { ts } = useI18n();
  const { holder, node, reread } = useTargetRun(target);
  return (
    <div
      role={variant === 'facts' ? 'region' : undefined}
      aria-label={
        variant === 'facts'
          ? ts('{step} run', { step: target.step })
          : undefined
      }
      data-testid="ww-step-run"
      data-step={target.step}
      data-variant={variant}
      className={variant === 'logs' ? 'h-full min-h-0' : undefined}
    >
      {variant === 'logs' ? (
        <StepLogPane target={target} holder={holder} node={node} />
      ) : (
        <div className="space-y-3">
          {/* What waits for a person comes before what the step is. */}
          <StepManualActions
            holder={holder}
            node={node}
            inSubRun={!!target.subRun}
            onChanged={reread}
          />
          <StepDeclared step={target.step} node={node} />
          <StepFacts
            target={target}
            holder={holder}
            node={node}
            onOpenLogs={onOpenLogs}
            onRunChanged={reread}
          />
          <StepChat holder={holder} node={node} onChanged={reread} />
        </div>
      )}
    </div>
  );
}
