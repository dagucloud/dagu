// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLayoutEffect, useRef } from 'react';
import { InlineLoadError } from '@/components/PageStates';
import { AnsiLine } from '@/lib/ansi';
import { readFailure } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import { Stream } from '../../../../api/v1/schema';
import { I18nText } from '@/i18n/I18nText';
import type { StepLogSource } from '../../hooks/useStepLogQuery';
import { useStepLogTail } from '../../hooks/useStepLogTail';

type InlineLogViewerProps = StepLogSource & {
  stream: Stream;
  /** Whether to keep reading new output. */
  live?: boolean;
  /** A few lines high, for a log beside other content. */
  compact?: boolean;
  /** Told whether the reader is at the end of the log, or reads older lines. */
  onFollowChange?: (following: boolean) => void;
};

/** How many lines the viewer shows. */
export const INLINE_TAIL_LINES = 100;
const END_THRESHOLD_PX = 4;

/**
 * Simple inline log viewer - no controls, just logs
 */
export function InlineLogViewer({
  stream,
  live = false,
  compact = false,
  onFollowChange,
  ...source
}: InlineLogViewerProps) {
  const {
    data,
    isLoading,
    error: readError,
    retry,
  } = useStepLogTail(source, { stream, tail: INLINE_TAIL_LINES, live });
  const error = readFailure(readError);

  // Process log content
  const content = data?.content || '';
  const lines = content ? content.split('\n') : [];
  const totalLines = data?.totalLines || 0;
  const lineCount = data?.lineCount || 0;

  // A live log shows its end, until the reader scrolls up.
  const box = useRef<HTMLDivElement>(null);
  const atEnd = useRef(true);
  useLayoutEffect(() => {
    if (live && atEnd.current && box.current) {
      box.current.scrollTop = box.current.scrollHeight;
    }
  }, [live, content]);

  return (
    <div className="bg-muted rounded overflow-hidden border border-border">
      {!!error && (
        <div className="px-3 py-2">
          <InlineLoadError error={error} onRetry={retry} />
        </div>
      )}
      {error && lines.length === 0 ? null : isLoading && !data ? (
        <div className="text-muted-foreground text-xs py-4 px-3">
          <I18nText text={'Loading logs...'} />
        </div>
      ) : lines.length === 0 ? (
        <div className="text-muted-foreground text-xs py-4 px-3">
          <I18nText text={'<No log output>'} />
        </div>
      ) : (
        <div
          ref={box}
          className={cn(
            'overflow-x-auto',
            compact ? 'max-h-40' : 'max-h-[400px]',
            'overflow-y-auto'
          )}
          onScroll={({ currentTarget }) => {
            const { scrollTop, scrollHeight, clientHeight } = currentTarget;
            atEnd.current =
              scrollHeight - scrollTop - clientHeight <= END_THRESHOLD_PX;
            onFollowChange?.(atEnd.current);
          }}
        >
          <pre className="font-mono text-xs text-foreground p-2">
            {lines.map((line, index) => {
              const lineNumber = totalLines - lineCount + index + 1;
              return (
                <div key={index} className="flex px-1 py-0.5">
                  <span className="text-muted-foreground mr-3 select-none w-12 text-right flex-shrink-0">
                    {lineNumber}
                  </span>
                  <span className="whitespace-pre-wrap break-all flex-grow">
                    {line ? <AnsiLine text={line} /> : ' '}
                  </span>
                </div>
              );
            })}
          </pre>
        </div>
      )}
    </div>
  );
}

export { Stream };
