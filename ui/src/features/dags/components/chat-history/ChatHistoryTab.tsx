// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components, NodeStatus } from '@/api/v1/schema';
import { isActiveNodeStatus } from '@/lib/status-utils';
import { Loader2 } from 'lucide-react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { talksWithPerson } from '@/features/dag-runs/lib/manualActionState';
import { ChatStepConversation } from './ChatStepConversation';
import { StepMessagesTable } from './StepMessagesTable';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { statusLabelText } from '@/lib/status-utils';

type DAGRunDetails = components['schemas']['DAGRunDetails'];

/** Executor types whose steps persist an LLM transcript. */
const LLM_STEP_TYPES = ['chat', 'agent'];

/**
 * Whether the step persists an LLM transcript. Every chat step and ask_user
 * step does.
 */
export function hasChatHistory(node: DAGRunDetails['nodes'][number]): boolean {
  return (
    talksWithPerson(node.step) ||
    LLM_STEP_TYPES.includes(node.step.executorConfig?.type ?? '')
  );
}

interface ChatHistoryTabProps {
  dagRun: DAGRunDetails;
  /** Shows only the transcript of this step, without the step selector. */
  stepName?: string;
  /** Called after a message to a chat step or its end reached the server. */
  onChanged?: () => void;
}

export function ChatHistoryTab({
  dagRun,
  stepName,
  onChanged,
}: ChatHistoryTabProps) {
  const { ts } = useI18n();
  // Find all LLM-backed steps that persist message history.
  const historySteps = useMemo(() => {
    return dagRun.nodes?.filter(hasChatHistory) || [];
  }, [dagRun.nodes]);

  // Determine default selected step: a chat step that waits for a message,
  // else the last finished chat step
  const defaultStep = useMemo(() => {
    const waitingChat = historySteps.find(
      (n) =>
        talksWithPerson(n.step) &&
        n.status === NodeStatus.Waiting &&
        !n.chat?.endedAt
    );
    if (waitingChat) return waitingChat.step.name;

    const finishedStatuses = [
      NodeStatus.Success,
      NodeStatus.Failed,
      NodeStatus.Aborted,
    ];
    const finishedSteps = historySteps.filter((n) =>
      finishedStatuses.includes(n.status as NodeStatus)
    );

    // Last finished = highest index among finished (assumes nodes are in execution order)
    if (finishedSteps.length > 0) {
      return finishedSteps[finishedSteps.length - 1]?.step.name;
    }

    // Fallback to first history step if none finished
    return historySteps[0]?.step.name;
  }, [historySteps]);

  const [selectedStep, setSelectedStep] = useState<string | undefined>(
    defaultStep
  );
  const [userSelectedStep, setUserSelectedStep] = useState(false);
  const previousRunId = useRef(dagRun.dagRunId);

  // Update selectedStep when defaultStep changes (e.g., when nodes arrive or runs switch)
  useEffect(() => {
    if (previousRunId.current !== dagRun.dagRunId) {
      previousRunId.current = dagRun.dagRunId;
      setUserSelectedStep(false);
      setSelectedStep(defaultStep);
      return;
    }
    if (defaultStep && !userSelectedStep) {
      setSelectedStep(defaultStep);
    }
  }, [dagRun.dagRunId, defaultStep, userSelectedStep]);

  const selectedStepExists = useMemo(() => {
    return historySteps.some((n) => n.step.name === selectedStep);
  }, [historySteps, selectedStep]);

  useEffect(() => {
    if (selectedStep && !selectedStepExists) {
      setUserSelectedStep(false);
      setSelectedStep(defaultStep);
    }
  }, [defaultStep, selectedStep, selectedStepExists]);

  const resolvedStep = selectedStepExists ? selectedStep : defaultStep;

  // Get selected node info
  const selectedNode = historySteps.find((n) => n.step.name === resolvedStep);
  const isSelectedActive = isActiveNodeStatus(selectedNode?.status);

  // Determine if this is a sub-DAG run
  const isSubDAGRun =
    dagRun.rootDAGRunId &&
    dagRun.rootDAGRunName &&
    dagRun.rootDAGRunId !== dagRun.dagRunId;

  if (stepName !== undefined) {
    const node = historySteps.find((n) => n.step.name === stepName);
    if (!node) return null;
    if (talksWithPerson(node.step)) {
      return (
        <ChatStepConversation
          dagRun={dagRun}
          node={node}
          onChanged={onChanged}
        />
      );
    }
    return (
      <StepMessagesTable
        dagName={dagRun.name}
        dagRunId={dagRun.dagRunId}
        stepName={stepName}
        isActive={isActiveNodeStatus(node.status)}
        subDAGRunId={isSubDAGRun ? dagRun.dagRunId : undefined}
        rootDagName={isSubDAGRun ? dagRun.rootDAGRunName : undefined}
        rootDagRunId={isSubDAGRun ? dagRun.rootDAGRunId : undefined}
      />
    );
  }

  if (historySteps.length === 0) {
    return (
      <div className="text-xs text-muted-foreground p-2">
        <I18nText text={'No chat steps in this DAG run'} />
      </div>
    );
  }

  return (
    <div className="space-y-2">
      {/* Step selector dropdown */}
      <div className="flex items-center gap-2 text-xs">
        <label htmlFor="chat-step-select" className="text-muted-foreground">
          <I18nText text={'Step:'} />
        </label>
        <select
          id="chat-step-select"
          value={resolvedStep || ''}
          onChange={(e) => {
            setUserSelectedStep(true);
            setSelectedStep(e.target.value);
          }}
          className="h-6 px-2 text-xs border rounded bg-card focus:outline-none"
        >
          {historySteps.map((node) => (
            <option key={node.step.name} value={node.step.name}>
              {node.step.name} ({ts(statusLabelText(node.statusLabel))})
            </option>
          ))}
        </select>
        {isSelectedActive && (
          <Loader2 className="h-3 w-3 animate-spin text-muted-foreground" />
        )}
      </div>

      {/* Messages table - only for selected step */}
      {selectedNode && talksWithPerson(selectedNode.step) && (
        <ChatStepConversation
          dagRun={dagRun}
          node={selectedNode}
          onChanged={onChanged}
        />
      )}
      {resolvedStep &&
        !(selectedNode && talksWithPerson(selectedNode.step)) && (
          <StepMessagesTable
            dagName={dagRun.name}
            dagRunId={dagRun.dagRunId}
            stepName={resolvedStep}
            isActive={isSelectedActive}
            subDAGRunId={isSubDAGRun ? dagRun.dagRunId : undefined}
            rootDagName={isSubDAGRun ? dagRun.rootDAGRunName : undefined}
            rootDagRunId={isSubDAGRun ? dagRun.rootDAGRunId : undefined}
          />
        )}
    </div>
  );
}
