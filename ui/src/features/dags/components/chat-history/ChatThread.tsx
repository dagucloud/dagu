// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Check, Copy, Loader2 } from 'lucide-react';
import { useState } from 'react';

import { ChatMessageRole, components } from '@/api/v1/schema';
import { Markdown } from '@/components/ui/markdown';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';

type ChatMessage = components['schemas']['ChatMessage'];

const COPIED_MS = 2000;

interface ChatThreadProps {
  messages: readonly ChatMessage[];
  isLoading: boolean;
  /** The step that a message without a step of its own belongs to. */
  stepName: string;
  /** The last reply is a question that waits for an answer. */
  question?: boolean;
  /** A sent message that `messages` does not hold yet. */
  unsaved?: string;
}

/**
 * A conversation to read: every message in full, the replies as plain text
 * and the messages of a person as bubbles. A conversation that steps share
 * marks where another step continues it.
 */
export function ChatThread({
  messages,
  isLoading,
  stepName,
  question = false,
  unsaved,
}: ChatThreadProps) {
  const { ts } = useI18n();
  if (isLoading && messages.length === 0) {
    return (
      <div className="flex items-center gap-2 text-sm text-muted-foreground">
        <Loader2 className="h-3 w-3 animate-spin" aria-hidden="true" />
        {ts('Loading messages...')}
      </div>
    );
  }

  let step: string | undefined;
  let replied = false;
  return (
    <>
      {messages.map((message, i) => {
        const turnStep = message.metadata?.step ?? stepName;
        const joins = step !== undefined && turnStep !== step;
        if (step !== turnStep) replied = false;
        step = turnStep;
        // What a step says before its first reply comes from its definition.
        const prompt = message.role === ChatMessageRole.user && !replied;
        if (message.role === ChatMessageRole.assistant) replied = true;
        const last = i === messages.length - 1;
        return (
          <div
            key={i}
            className="space-y-5"
            data-last-message={last || undefined}
          >
            {joins && (
              <div className="flex items-center gap-3 text-xs text-muted-foreground before:h-px before:flex-1 before:bg-border-strong after:h-px after:flex-1 after:bg-border-strong">
                {ts('{step} continues the conversation', { step: turnStep })}
              </div>
            )}
            <Message
              message={message}
              prompt={prompt}
              question={question && last}
            />
          </div>
        );
      })}
      {unsaved !== undefined && <Bubble text={unsaved} />}
    </>
  );
}

function Message({
  message,
  prompt,
  question,
}: {
  message: ChatMessage;
  prompt: boolean;
  question: boolean;
}) {
  const { ts } = useI18n();
  const { role, content, metadata, toolCalls } = message;
  if (role === ChatMessageRole.user && !prompt) {
    return <Bubble text={content} sentBy={metadata?.sentBy} />;
  }
  if (role !== ChatMessageRole.assistant) {
    const label =
      role === ChatMessageRole.system
        ? ts('System prompt')
        : role === ChatMessageRole.tool
          ? ts('Tool result')
          : ts('Step prompt');
    return (
      <details
        className="text-xs text-muted-foreground"
        open={role === ChatMessageRole.user}
      >
        <summary className="cursor-pointer font-medium text-foreground">
          {label}
        </summary>
        <div className="mt-1 max-h-60 overflow-y-auto whitespace-pre-wrap break-words">
          {content}
        </div>
      </details>
    );
  }
  return (
    <article>
      <div className="mb-1 flex h-6 items-center gap-2">
        <span className="text-sm font-semibold">
          {metadata?.model || ts('Agent')}
        </span>
        {metadata?.model && (
          <span className="text-xs text-muted-foreground">
            {ts('{count} tokens', { count: metadata.totalTokens ?? 0 })}
          </span>
        )}
        {content && <CopyButton text={content} />}
      </div>
      {content && (
        <Markdown
          content={content}
          imagesAsLinks
          className={cn(
            'text-base',
            question && 'rounded-lg bg-warning-muted px-4 py-3 font-medium'
          )}
        />
      )}
      {!!toolCalls?.length && (
        <p className="break-words text-xs text-muted-foreground">
          {ts('Calling:')} {toolCalls.map((call) => call.name).join(', ')}
        </p>
      )}
    </article>
  );
}

function Bubble({ text, sentBy }: { text: string; sentBy?: string }) {
  return (
    <div className="ml-auto w-fit max-w-[82%]">
      <div className="whitespace-pre-wrap break-words rounded-xl rounded-br-sm bg-info-muted px-3.5 py-2 text-base">
        {text}
      </div>
      {sentBy && (
        <div className="mt-1 text-right text-xs text-muted-foreground">
          {sentBy}
        </div>
      )}
    </div>
  );
}

function CopyButton({ text }: { text: string }) {
  const { ts } = useI18n();
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), COPIED_MS);
    } catch (err) {
      console.warn('Clipboard access denied:', err);
    }
  };
  return (
    <button
      type="button"
      onClick={() => void copy()}
      aria-label={ts('Copy message')}
      title={ts('Copy message')}
      className="ml-auto rounded p-1 text-muted-foreground hover:bg-accent"
    >
      {copied ? (
        <Check className="h-3.5 w-3.5 text-success" />
      ) : (
        <Copy className="h-3.5 w-3.5" />
      )}
    </button>
  );
}
