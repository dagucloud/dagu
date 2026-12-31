// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle, ArrowLeft, ArrowRight, ArrowUp } from 'lucide-react';
import {
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';

import {
  components,
  NodeStatus,
  Status,
  ChatMessageRole,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { useCanExecute } from '@/contexts/AuthContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import {
  getManualActionState,
  talksWithPerson,
} from '@/features/dag-runs/lib/manualActionState';
import { isSubDAGRun } from '@/features/dags/hooks/useStepLogQuery';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { isActiveNodeStatus, isLiveRunStatus } from '@/lib/status-utils';
import { cn } from '@/lib/utils';
import { ChatThread } from './ChatThread';
import { ChatTurnProgress } from './ChatTurnProgress';
import { useStepMessages } from './useStepMessages';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type NodeData = components['schemas']['Node'];

/**
 * Whether the step is a chat step or an ask_user step whose conversation has
 * not ended.
 */
function isOpenChat(node: NodeData): boolean {
  return talksWithPerson(node.step) && !node.chat?.endedAt;
}

/** How far from its end a scrolled view still counts as at the end, in px. */
const AT_END_PX = 48;

interface ChatStepConversationProps {
  dagRun: DAGRunDetails;
  node: NodeData;
  /** Called after a message or the end of the chat reached the server. */
  onChanged?: () => void;
  /** Fills the height of the host: only the messages scroll. */
  fill?: boolean;
  /** False while the host hides the chat, which then reads no log. */
  shown?: boolean;
  /** What the step needs after its chat, such as its approval. */
  afterChat?: ReactNode;
}

/** The steps that wait for `stepName`. */
function stepsAfter(dagRun: DAGRunDetails, stepName: string): string[] {
  return dagRun.nodes
    .filter(({ step }) =>
      [...(step.depends ?? []), ...(step.inferredDepends ?? [])].includes(
        stepName
      )
    )
    .map(({ step }) => step.name);
}

/**
 * The conversation of a chat step and, until the chat ends, one box with its
 * two ways on: accept the last reply, which ends the chat and lets the run
 * continue, or send a message. The messages are read when it opens and again
 * when the step's state in `dagRun` changes, as the run's stream reports;
 * the conversation is not polled. While a turn runs, its progress shows, and
 * the next message can be written but not sent.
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
  fill = false,
  shown = true,
  afterChat,
}: ChatStepConversationProps) {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const canExecute = useCanExecute();
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The message that the kept conversation does not hold yet, with the state
  // of the step that it was sent in.
  const [sent, setSent] = useState<{
    text: string;
    after: number;
    refreshKey: string;
  } | null>(null);
  // The end of the chat that the person came back from, to send a message.
  const [backFrom, setBackFrom] = useState<string | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const thread = useRef<HTMLDivElement>(null);
  // The view is at the end, where it stays while a reply grows.
  const atEnd = useRef(true);

  const stepName = node.step.name;
  const subRun = isSubDAGRun(dagRun);
  const open = isOpenChat(node);
  const stepWaits =
    getManualActionState(dagRun).takesDecisions &&
    node.status === NodeStatus.Waiting;
  const waiting = open && stepWaits;
  // An ended chat takes a message until its approval is decided.
  const atGate = !open && stepWaits && node.step.approval !== undefined;
  const reopened = atGate && backFrom === node.chat?.endedAt;
  const turnRuns = isActiveNodeStatus(node.status);
  // A sent message waits for its turn until the run ends.
  const pending =
    !!node.chat?.messagePending &&
    (dagRun.status === Status.Queued || isLiveRunStatus(dagRun.status));
  // A chat that its run stopped, by a failure or a cancel, keeps only its
  // conversation.
  const showField = reopened || (open && (waiting || pending || turnRuns));
  // A turn starts and ends with a change of the step's state, which is when
  // its messages change.
  const refreshKey = [node.status, node.startedAt, node.finishedAt].join('|');
  const {
    data,
    error: readError,
    isLoading,
    isValidating,
    retry,
  } = useStepMessages({
    dagName: dagRun.name,
    dagRunId: dagRun.dagRunId,
    stepName,
    isActive: false,
    refreshKey,
    subDAGRunId: subRun ? dagRun.dagRunId : undefined,
    rootDagName: subRun ? dagRun.rootDAGRunName : undefined,
    rootDagRunId: subRun ? dagRun.rootDAGRunId : undefined,
  });
  const messages = data?.messages ?? [];
  // The run details still show the step waiting just after a message is sent.
  const starting = sent?.refreshKey === refreshKey;
  // A failed turn can leave the step waiting, with no reply to its message.
  const turnError = waiting && !starting ? node.error : undefined;
  const answering = turnRuns || pending || starting;
  // The sent message shows until the conversation holds it.
  const unkept =
    sent &&
    answering &&
    !messages
      .slice(sent.after)
      .some((m) => m.role === ChatMessageRole.user && m.content === sent.text)
      ? sent.text
      : undefined;
  // Accepting or answering a reply needs the current one on screen.
  const disabled =
    !(waiting || reopened) ||
    starting ||
    busy ||
    isValidating ||
    !!readError ||
    !canExecute;

  // A new reply shows from its start; a turn in progress shows at the end.
  useLayoutEffect(() => {
    const box = scroller.current;
    if (!fill || !shown || !box) return;
    const last = box.querySelector<HTMLElement>('[data-last-message]');
    box.scrollTop = answering || !last ? box.scrollHeight : last.offsetTop - 16;
  }, [fill, shown, answering, messages.length]);
  useEffect(() => {
    const box = scroller.current;
    if (!fill || !answering || !box || !thread.current) return;
    const observer = new ResizeObserver(() => {
      if (atEnd.current) box.scrollTop = box.scrollHeight;
    });
    observer.observe(thread.current);
    return () => observer.disconnect();
  }, [fill, answering]);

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
    const delivered = await act(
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
    if (!delivered) return;
    setSent({ text: body.message, after: messages.length, refreshKey });
    // The field may already hold the next message.
    setMessage((current) => (current === body.message ? '' : current));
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

  const typed = message.trim() !== '';
  const asks = node.step.askUser === true;
  const next = useMemo(() => stepsAfter(dagRun, stepName), [dagRun, stepName]);
  let endLabel = ts('Finish chat');
  if (asks) endLabel = ts('Finish without answering');
  else if (!node.step.approval && next.length === 1)
    endLabel = ts('Continue to {step}', { step: next[0]! });
  else if (!node.step.approval && next.length > 1) endLabel = ts('Continue');

  let hint = ts('The last reply is the result of this step.');
  if (answering) hint = ts('You can send the next message after the reply.');
  else if (asks) hint = ts('The agent continues after your answer.');
  else if (node.step.output)
    hint = ts('The last reply becomes {output}.', { output: node.step.output });
  if (!answering && !asks && !node.step.approval)
    hint += ` ${ts('You cannot come back to the chat after this.')}`;
  if (reopened && !answering) hint = ts('The chat goes on with your message.');

  let placeholder = ts('Or ask for a change');
  if (reopened) placeholder = ts('Ask for a change');
  else if (asks) placeholder = ts('Answer the question');

  return (
    <div
      className={cn('flex flex-col', fill ? 'h-full min-h-0' : 'gap-3')}
      data-testid="chat-step-conversation"
    >
      <div
        ref={scroller}
        onScroll={({ currentTarget: box }) => {
          atEnd.current =
            box.scrollHeight - box.scrollTop - box.clientHeight < AT_END_PX;
        }}
        className={cn(
          'relative',
          fill && 'min-h-0 flex-1 overflow-y-auto px-5 py-4'
        )}
      >
        <div ref={thread} className="mx-auto max-w-[680px] space-y-5">
          <ChatThread
            messages={messages}
            isLoading={isLoading}
            stepName={stepName}
            question={asks && waiting}
            unsaved={unkept}
          />
          {answering && shown && (
            <ChatTurnProgress dagRun={dagRun} node={node} running={turnRuns} />
          )}
          {!open && !atGate && (
            <p className="text-sm text-muted-foreground">
              {ts('The chat has ended.')}
            </p>
          )}
        </div>
      </div>
      {/* Outside the messages: a long reply hides neither the error nor the
          way back. */}
      {!!readError && (
        <div
          className={cn('shrink-0', fill && 'border-t border-border px-4 py-2')}
        >
          <InlineLoadError error={readError} onRetry={retry} />
        </div>
      )}
      {atGate && !reopened && (
        <div
          className={cn(
            'flex shrink-0 flex-wrap items-center justify-between gap-2',
            fill && 'border-t border-border px-4 py-2'
          )}
        >
          <p className="text-sm text-muted-foreground">
            {ts('The chat has ended.')}
          </p>
          {canExecute && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => setBackFrom(node.chat?.endedAt ?? null)}
            >
              <ArrowLeft className="h-4 w-4" aria-hidden="true" />
              {ts('Back to chat')}
            </Button>
          )}
        </div>
      )}
      {!open && !reopened && afterChat && (
        <div className="max-h-[50%] shrink-0 overflow-y-auto border-t border-border p-4">
          {afterChat}
        </div>
      )}
      {showField && (
        <form
          className={cn(
            'mx-auto w-full max-w-[712px] shrink-0 space-y-2',
            fill && 'px-4 pb-4'
          )}
          onSubmit={(event) => {
            event.preventDefault();
            if (!disabled && typed) void send();
          }}
        >
          {(error || turnError) && (
            <Alert variant="destructive">
              <AlertTriangle className="h-4 w-4" />
              <AlertDescription>{error || turnError}</AlertDescription>
            </Alert>
          )}
          {!canExecute && (
            <p className="text-xs text-muted-foreground">
              {ts('Execute permission is required to chat with this step.')}
            </p>
          )}
          <div className="overflow-hidden rounded-lg border border-border-strong bg-card shadow-md focus-within:border-ring">
            <div className="flex items-center justify-between gap-3 border-b border-border bg-surface-variant py-2 pl-3 pr-2">
              <span className="min-w-0 text-xs text-muted-foreground">
                {hint}
              </span>
              {/* One main action at a time: a written message makes it Send. */}
              {reopened ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={busy || starting}
                  onClick={() => setBackFrom(null)}
                >
                  {ts('Back to approval')}
                </Button>
              ) : (
                <Button
                  type="button"
                  size="sm"
                  variant={typed || disabled || asks ? 'outline' : 'primary'}
                  disabled={disabled}
                  onClick={() => void end()}
                >
                  {endLabel}
                  {!asks && (
                    <ArrowRight className="h-4 w-4" aria-hidden="true" />
                  )}
                </Button>
              )}
            </div>
            <div className="flex items-end gap-2 py-2 pl-3 pr-2">
              <textarea
                aria-label={ts('Message to {step}', { step: stepName })}
                placeholder={placeholder}
                autoFocus={reopened}
                rows={2}
                value={message}
                disabled={!canExecute}
                onChange={(event) => setMessage(event.target.value)}
                onKeyDown={(event) => {
                  // Enter also confirms the text of an input method.
                  if (
                    event.key !== 'Enter' ||
                    event.shiftKey ||
                    event.nativeEvent.isComposing ||
                    event.keyCode === 229
                  )
                    return;
                  event.preventDefault();
                  event.currentTarget.form?.requestSubmit();
                }}
                className="field-sizing-content max-h-48 min-h-12 min-w-0 flex-1 resize-none bg-transparent py-1 text-base outline-none placeholder:text-muted-foreground disabled:opacity-60"
              />
              <Button
                type="submit"
                size="icon-sm"
                variant={typed && !disabled ? 'primary' : 'secondary'}
                disabled={disabled || !typed}
                aria-label={ts('Send')}
              >
                <ArrowUp className="h-4 w-4" aria-hidden="true" />
              </Button>
            </div>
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
