// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { InlineLoadError } from '@/components/PageStates';
import { AnsiLine } from '@/lib/ansi';
import { readFailure } from '@/lib/queryErrors';
import { components, Stream } from '../../../../api/v1/schema';
import { I18nText } from '@/i18n/I18nText';
import { type StepLogSSEResponse, useStepLogSSE } from '@/hooks/useStepLogSSE';
import {
  type ForeachLogTarget,
  isSubDAGRun,
  useStepLogQuery,
} from '../../hooks/useStepLogQuery';

type InlineLogViewerProps = {
  dagName: string;
  dagRunId: string;
  stepName: string;
  stream: components['schemas']['Stream'];
  dagRun?: components['schemas']['DAGRunDetails'];
  /** Reads a body step log of a foreach item instead of a run step log. */
  foreach?: ForeachLogTarget;
  /** Whether to keep reading new output. */
  live?: boolean;
  /**
   * Follows a live stdout log of a root run over the run's SSE stream, and
   * polls only while the stream is unavailable.
   */
  sse?: boolean;
};

type LogData = { content?: string; totalLines?: number; lineCount?: number };

type LogRead = {
  data: LogData | undefined;
  isLoading: boolean;
  /** Why the read failed. A log that does not exist yet is no failure. */
  error: unknown;
  retry: () => void;
};

/** How often a live log is read again when no stream delivers it, in ms. */
const LIVE_POLL_MS = 2000;
const TAIL_LINES = 100;

/**
 * Simple inline log viewer - no controls, just logs
 */
export function InlineLogViewer(props: InlineLogViewerProps) {
  const streamed =
    props.sse &&
    props.live &&
    !props.foreach &&
    props.stream === Stream.stdout &&
    !isSubDAGRun(props.dagRun);
  return streamed ? (
    <StreamedLogViewer {...props} />
  ) : (
    <PolledLogViewer {...props} />
  );
}

function PolledLogViewer({
  dagName,
  dagRunId,
  stepName,
  stream,
  dagRun,
  foreach,
  live = false,
}: InlineLogViewerProps) {
  const { data, isLoading, error, mutate } = useStepLogQuery(
    { dagName, dagRunId, stepName, dagRun, foreach },
    { stream, tail: TAIL_LINES },
    {
      refreshInterval: live ? LIVE_POLL_MS : 0,
      // Shorter than the interval, or SWR skips every other refresh.
      dedupingInterval: 1000,
      revalidateOnFocus: false,
    }
  );
  return (
    <LogLines
      data={data}
      isLoading={isLoading}
      error={readFailure(error)}
      retry={() => void mutate()}
    />
  );
}

function StreamedLogViewer(props: InlineLogViewerProps) {
  return <LogLines {...useLiveStdout(props)} />;
}

/**
 * The last lines of the stdout of a running step. A root run delivers them
 * over its SSE stream; a sub run, and a root run whose stream is
 * unavailable, are polled.
 */
export function useLiveStdout({
  dagName,
  dagRunId,
  stepName,
  dagRun,
}: Pick<
  InlineLogViewerProps,
  'dagName' | 'dagRunId' | 'stepName' | 'dagRun'
>): LogRead {
  const sse = useStepLogSSE(dagName, dagRunId, stepName, !isSubDAGRun(dagRun));
  const streaming = sse.isConnected && !sse.shouldUseFallback;
  const { data, isLoading, error, mutate } = useStepLogQuery(
    { dagName, dagRunId, stepName, dagRun },
    { stream: Stream.stdout, tail: TAIL_LINES },
    {
      refreshInterval: streaming ? 0 : LIVE_POLL_MS,
      dedupingInterval: 1000,
      revalidateOnFocus: false,
    }
  );
  const streamed = streaming && sse.data ? streamedTail(sse.data) : undefined;
  return {
    data: streamed ?? data,
    isLoading,
    error: streamed ? undefined : readFailure(error),
    retry: () => void mutate(),
  };
}

/** The last TAIL_LINES lines of a streamed log, as a poll would read them. */
function streamedTail(log: StepLogSSEResponse): LogData {
  const lines = log.stdoutContent.split('\n');
  if (lines[lines.length - 1] === '') {
    lines.pop();
  }
  const tail = lines.slice(-TAIL_LINES);
  return {
    content: tail.join('\n'),
    totalLines: log.totalLines,
    lineCount: tail.length,
  };
}

function LogLines({ data, isLoading, error, retry }: LogRead) {
  // Process log content
  const content = data?.content || '';
  const lines = content ? content.split('\n') : [];
  const totalLines = data?.totalLines || 0;
  const lineCount = data?.lineCount || 0;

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
        <div className="overflow-x-auto max-h-[400px] overflow-y-auto">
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
