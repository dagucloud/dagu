// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle, Send, Square } from 'lucide-react';
import { useState } from 'react';

import { components, NodeStatus, Status, Stream } from '@/api/v1/schema';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Textarea } from '@/components/ui/textarea';
import { useCanExecuteForWorkspace } from '@/contexts/AuthContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import {
  getManualActionState,
  talksWithPerson,
} from '@/features/dag-runs/lib/manualActionState';
import { isSubDAGRun } from '@/features/dags/hooks/useStepLogQuery';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { isActiveNodeStatus, isLiveRunStatus } from '@/lib/status-utils';
import { InlineLogViewer } from '../common/InlineLogViewer';
import { StepMessagesTable } from './StepMessagesTable';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type NodeData = components['schemas']['Node'];

/**
 * Whether the step is a chat step or an ask_user step whose conversation has
 * not ended.
 */
function isOpenChat(node: NodeData): boolean {
  return talksWithPerson(node.step) && !node.chat?.endedAt;
}

interface ChatStepConversationProps {
  dagRun: DAGRunDetails;
  node: NodeData;
  /** Called after a message or the end of the chat reached the server. */
  onChanged?: () => void;
}

/**
 * The conversation of a chat step and, while the chat takes a message or
 * answers one, a field to send it a message and a button to end the chat.
 * The messages are read when it opens and again when the step's state in
 * `dagRun` changes, as the run's stream reports; the conversation is not
 * polled. While a turn runs, the step's log shows and the field is disabled.
 */
export function ChatStepConversation(props: ChatStepConversationProps) {
  // A draft, a request, and its error belong to one step of one run: another
  // step starts with none.
  const identity = `${props.dagRun.dagRunId}/${props.node.step.name}`;
  return <StepConversation key={identity} {...props} />;
}

function StepConversation({
  dagRun,
  node,
  onChanged,
}: ChatStepConversationProps) {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const canExecute = useCanExecuteForWorkspace(dagRun.workspace);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const stepName = node.step.name;
  const subRun = isSubDAGRun(dagRun);
  const open = isOpenChat(node);
  // The server takes a message only while the run waits, as the step does.
  const waiting =
    open &&
    dagRun.status === Status.Waiting &&
    node.status === NodeStatus.Waiting;
  const turnRuns = isActiveNodeStatus(node.status);
  // A sent message waits for its turn until the run ends.
  const pending =
    !!node.chat?.messagePending &&
    (dagRun.status === Status.Queued || isLiveRunStatus(dagRun.status));
  // A chat that its run stopped, by a failure or a cancel, keeps only its
  // conversation.
  const showField = open && (waiting || pending || turnRuns);
  const disabled = !waiting || busy || !canExecute;
  // A turn starts and ends with a change of the step's state, which is when
  // its messages change.
  const refreshKey = [node.status, node.startedAt, node.finishedAt].join('|');

  const path = {
    name: subRun ? dagRun.rootDAGRunName : dagRun.name,
    dagRunId: subRun ? dagRun.rootDAGRunId : dagRun.dagRunId,
    stepName,
  };

  const act = async (
    request: () => Promise<{ error?: { message?: string } }>,
    fallback: string
  ) => {
    setBusy(true);
    setError(null);
    try {
      const { error: requestError } = await request();
      if (requestError) {
        setError(requestError.message || fallback);
        return false;
      }
      onChanged?.();
      return true;
    } catch (err) {
      setError(err instanceof Error ? err.message : fallback);
      return false;
    } finally {
      setBusy(false);
    }
  };

  const send = async () => {
    const body = { message };
    const sent = await act(
      () =>
        subRun
          ? client.POST(
              '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/messages',
              {
                params: {
                  path: { ...path, subDAGRunId: dagRun.dagRunId },
                  query: { remoteNode },
                },
                body,
              }
            )
          : client.POST(
              '/dag-runs/{name}/{dagRunId}/steps/{stepName}/messages',
              {
                params: { path, query: { remoteNode } },
                body,
              }
            ),
      ts('Failed to send the message')
    );
    if (sent) setMessage('');
  };

  const end = () =>
    act(
      () =>
        subRun
          ? client.POST(
              '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/end-chat',
              {
                params: {
                  path: { ...path, subDAGRunId: dagRun.dagRunId },
                  query: { remoteNode },
                },
              }
            )
          : client.POST(
              '/dag-runs/{name}/{dagRunId}/steps/{stepName}/end-chat',
              {
                params: { path, query: { remoteNode } },
              }
            ),
      ts('Failed to end the chat')
    );

  return (
    <div className="space-y-3" data-testid="chat-step-conversation">
      <StepMessagesTable
        dagName={dagRun.name}
        dagRunId={dagRun.dagRunId}
        stepName={stepName}
        isActive={false}
        refreshKey={refreshKey}
        subDAGRunId={subRun ? dagRun.dagRunId : undefined}
        rootDagName={subRun ? dagRun.rootDAGRunName : undefined}
        rootDagRunId={subRun ? dagRun.rootDAGRunId : undefined}
      />
      {turnRuns && (
        <div>
          <div className="mb-1 text-xs font-medium text-muted-foreground">
            {ts('The agent is answering.')}
          </div>
          <InlineLogViewer
            dagName={dagRun.name}
            dagRunId={dagRun.dagRunId}
            stepName={stepName}
            stream={Stream.stdout}
            dagRun={dagRun}
            live
            sse
          />
        </div>
      )}
      {!open && (
        <p className="text-sm text-muted-foreground">
          {ts('The chat has ended.')}
        </p>
      )}
      {showField && (
        <form
          className="space-y-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (!disabled && message.trim()) void send();
          }}
        >
          <Textarea
            aria-label={ts('Message to {step}', { step: stepName })}
            placeholder={
              waiting ? ts('Write a message') : ts('Waiting for the reply')
            }
            value={message}
            disabled={disabled}
            onChange={(event) => setMessage(event.target.value)}
            className="min-h-16 resize-y overflow-auto"
          />
          {error && (
            <Alert variant="destructive">
              <AlertTriangle className="h-4 w-4" />
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          {!canExecute && (
            <p className="text-xs text-muted-foreground">
              {ts('Execute permission is required to chat with this step.')}
            </p>
          )}
          <div className="flex justify-end gap-2">
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={disabled}
              onClick={() => void end()}
            >
              <Square className="h-4 w-4" />
              {ts('End chat')}
            </Button>
            <Button
              type="submit"
              size="sm"
              variant="primary"
              disabled={disabled || !message.trim()}
            >
              <Send className="h-4 w-4" />
              {ts('Send')}
            </Button>
          </div>
        </form>
      )}
    </div>
  );
}

interface WaitingChatStepsProps {
  dagRun: DAGRunDetails;
  /**
   * The host is a padded panel: the cards have no frame, and a line apart
   * from the next one.
   */
  bare?: boolean;
  onChanged?: () => void;
}

/** A card for each chat step of the run that waits for a message. */
export function WaitingChatSteps({
  dagRun,
  bare,
  onChanged,
}: WaitingChatStepsProps) {
  const { waitingChatNodes } = getManualActionState(dagRun);
  return (
    <div className="space-y-4">
      {waitingChatNodes.map((node) => (
        <section
          key={`${dagRun.dagRunId}/${node.step.name}`}
          aria-label={node.step.name}
          className={
            bare
              ? 'space-y-3 border-b border-border pb-4 last:border-b-0 last:pb-0'
              : 'space-y-3 rounded-lg border border-border bg-surface p-4'
          }
        >
          <div className="text-sm font-semibold">{node.step.name}</div>
          <ChatStepConversation
            dagRun={dagRun}
            node={node}
            onChanged={onChanged}
          />
        </section>
      ))}
    </div>
  );
}
