// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChatMessageRole } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { CopyButton } from '@/components/ui/copy-button';
import { Markdown } from '@/components/ui/markdown';
import { TokenCount } from '@/components/ui/token-count';
import { formatCompactCount } from '@/lib/formatCompactCount';
import { cn } from '@/lib/utils';
import { ChevronRight, Loader2, Wrench } from 'lucide-react';
import { useEffect, useState } from 'react';
import { ToolDefinitionCard } from './ToolDefinitionCard';
import { type StepMessagesSource, useStepMessages } from './useStepMessages';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';

const roleConfig: Record<string, { label: string; borderColor: string }> = {
  [ChatMessageRole.system]: { label: 'SYS', borderColor: 'border-l-amber-500' },
  [ChatMessageRole.user]: { label: 'USER', borderColor: 'border-l-violet-500' },
  [ChatMessageRole.assistant]: {
    label: 'ASST',
    borderColor: 'border-l-green-500',
  },
  [ChatMessageRole.tool]: { label: 'TOOL', borderColor: 'border-l-purple-500' },
};

const defaultRoleConfig = { label: 'MSG', borderColor: 'border-l-gray-500' };

function getMessagePreview(msg: {
  content: string;
  toolCalls?: { name: string }[];
}) {
  if (msg.content) {
    const preview = msg.content.slice(0, 80);
    const suffix = msg.content.length > 80 ? '...' : '';
    return (
      <>
        {preview}
        {suffix}
      </>
    );
  }
  if (msg.toolCalls && msg.toolCalls.length > 0) {
    return (
      <span className="text-purple-500">
        <I18nText text={'Calling:'} />{' '}
        {msg.toolCalls.map((tc) => tc.name).join(', ')}
      </span>
    );
  }
  return (
    <span className="italic">
      <I18nText text={'(empty)'} />
    </span>
  );
}

export function StepMessagesTable(source: StepMessagesSource) {
  const { ts } = useI18n();
  const { data, isLoading, error, retry } = useStepMessages(source);

  const messages = data?.messages || [];
  const toolDefinitions = data?.toolDefinitions || [];

  // State for showing/hiding the tool definitions section
  const [showTools, setShowTools] = useState(false);

  // Start with empty set; useEffect will expand the last message when data arrives
  const [expandedIndexes, setExpandedIndexes] = useState<Set<number>>(
    new Set()
  );

  // Update expanded state when messages change (expand new last message)
  useEffect(() => {
    if (messages.length > 0) {
      setExpandedIndexes((prev) => {
        const newSet = new Set(prev);
        newSet.add(messages.length - 1);
        return newSet;
      });
    }
  }, [messages.length]);

  const toggleExpand = (index: number) => {
    setExpandedIndexes((prev) => {
      const next = new Set(prev);
      if (next.has(index)) next.delete(index);
      else next.add(index);
      return next;
    });
  };

  const loadError = error ? (
    <div className="p-2">
      <InlineLoadError error={error} onRetry={retry} />
    </div>
  ) : null;
  if (loadError && messages.length === 0) return loadError;

  if (isLoading && messages.length === 0) {
    return (
      <div className="text-xs text-muted-foreground p-2 flex items-center gap-2">
        <Loader2 className="h-3 w-3 animate-spin" />
        <I18nText text={'Loading messages...'} />
      </div>
    );
  }

  if (messages.length === 0) {
    return (
      <div className="text-xs text-muted-foreground p-2">
        <I18nText text={'No messages recorded'} />
      </div>
    );
  }

  return (
    <div className="border rounded bg-card">
      {loadError}
      {/* Tool definitions section */}
      {toolDefinitions.length > 0 && (
        <div className="border-b">
          <button
            onClick={() => setShowTools(!showTools)}
            className="w-full flex items-center gap-2 px-2 py-1 hover:bg-accent/50 text-left"
            type="button"
          >
            <ChevronRight
              className={cn(
                'h-3 w-3 shrink-0 transition-transform',
                showTools && 'rotate-90'
              )}
            />
            <Wrench className="h-3 w-3 text-purple-500" />
            <span className="text-xs font-medium">
              <I18nText
                text="Available Tools ({count})"
                values={{ count: toolDefinitions.length }}
              />
            </span>
          </button>
          {showTools && (
            <div className="px-4 pb-2 space-y-2">
              {toolDefinitions.map((tool) => (
                <ToolDefinitionCard key={tool.name} tool={tool} />
              ))}
            </div>
          )}
        </div>
      )}

      {/* Messages list */}
      {messages.map((msg, i) => {
        const isExpanded = expandedIndexes.has(i);
        const config = roleConfig[msg.role] || defaultRoleConfig;

        return (
          <div
            key={i}
            className={cn(
              'border-l-2 border-b last:border-b-0 bg-card',
              config.borderColor
            )}
          >
            {/* Header row - always visible, clickable */}
            <button
              onClick={() => toggleExpand(i)}
              className="w-full flex items-center gap-2 px-2 py-1 hover:bg-accent/50 text-left"
              type="button"
            >
              <ChevronRight
                className={cn(
                  'h-3 w-3 shrink-0 transition-transform',
                  isExpanded && 'rotate-90'
                )}
              />
              <span className="text-xs font-mono w-10 shrink-0 text-muted-foreground">
                {config.label}
              </span>
              {!isExpanded && (
                <>
                  <span className="text-xs text-muted-foreground truncate flex-1 min-w-0">
                    {getMessagePreview(msg)}
                  </span>
                  {msg.metadata?.model && (
                    <span className="text-xs text-muted-foreground font-mono shrink-0">
                      {msg.metadata.model}
                      {!!msg.metadata.totalTokens && (
                        <>
                          {' '}
                          <TokenCount
                            tokens={msg.metadata.totalTokens}
                            unit="word"
                          />
                        </>
                      )}
                    </span>
                  )}
                </>
              )}
            </button>

            {/* Expanded content */}
            {isExpanded && (
              <div className="px-2 pb-2 pl-7">
                <div className="flex gap-4 items-start">
                  <div className="flex-1 min-w-0">
                    {msg.content ? (
                      <Markdown imagesAsLinks content={msg.content} />
                    ) : msg.toolCalls && msg.toolCalls.length > 0 ? (
                      <div className="space-y-1">
                        <span className="text-xs text-purple-500 font-medium">
                          <I18nText text={'Tool Calls:'} />
                        </span>
                        {msg.toolCalls.map((tc, idx) => (
                          <div
                            key={idx}
                            className="text-xs font-mono bg-muted/50 p-2 rounded"
                          >
                            <span className="text-purple-500">{tc.name}</span>
                            {tc.arguments && (
                              <span className="text-muted-foreground ml-1">
                                ({tc.arguments})
                              </span>
                            )}
                          </div>
                        ))}
                      </div>
                    ) : (
                      <span className="text-xs text-muted-foreground italic">
                        <I18nText text={'(empty message)'} />
                      </span>
                    )}
                  </div>
                  <div className="shrink-0 flex flex-col items-end gap-1">
                    {msg.metadata?.model && (
                      <div className="text-xs text-muted-foreground font-mono text-right">
                        <div>
                          {msg.metadata.provider}/{msg.metadata.model}
                        </div>
                        {!!msg.metadata.totalTokens && (
                          <div>
                            {ts('{count} in', {
                              count: formatCompactCount(
                                msg.metadata.promptTokens ?? 0
                              ),
                            })}
                            {' · '}
                            {ts('{count} out', {
                              count: formatCompactCount(
                                msg.metadata.completionTokens ?? 0
                              ),
                            })}
                          </div>
                        )}
                      </div>
                    )}
                    {msg.content && (
                      <CopyButton
                        text={msg.content}
                        label={ts('Copy message')}
                        size="sm"
                        className="text-muted-foreground"
                      />
                    )}
                  </div>
                </div>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
