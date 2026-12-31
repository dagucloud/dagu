// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef } from 'react';
import { components, Stream } from '@/api/v1/schema';
import { type StepLogSSEResponse, useStepLogSSE } from '@/hooks/useStepLogSSE';
import {
  isSubDAGRun,
  type StepLogSource,
  useStepLogQuery,
} from './useStepLogQuery';

type LogData = components['schemas']['Log'];

type Options = {
  stream: Stream;
  /** How many lines at the end of the log to read. */
  tail: number;
  /** Whether to keep reading new output. */
  live: boolean;
  /** False reads nothing. */
  enabled?: boolean;
};

export type StepLogTail = {
  data: LogData | undefined;
  isLoading: boolean;
  error: unknown;
  retry: () => void;
};

/** How often a live log is read again when no stream delivers it, in ms. */
const LIVE_POLL_MS = 2000;

/**
 * The last lines of one stream of a step. The SSE stream of a root run
 * delivers the new ones; the step of a sub run or of a foreach item, and any
 * step while SSE is unavailable, is polled.
 */
export function useStepLogTail(
  source: StepLogSource,
  { stream, tail, live, enabled = true }: Options
): StepLogTail {
  const { dagName, dagRunId, stepName, dagRun, foreach } = source;
  const sse = useStepLogSSE(
    dagName,
    dagRunId,
    stepName,
    stream,
    enabled && live && !isSubDAGRun(dagRun) && !foreach
  );
  const streaming = sse.isConnected && !sse.shouldUseFallback;
  const { data, isLoading, error, mutate } = useStepLogQuery(
    source,
    { stream, tail },
    {
      refreshInterval: live && !streaming ? LIVE_POLL_MS : 0,
      // Shorter than the interval, or SWR skips every other refresh.
      dedupingInterval: 1000,
      revalidateOnFocus: false,
    },
    enabled
  );

  // The query keeps what the stream delivered last, for when the stream ends.
  const delivered = streaming ? sse.data : null;
  useEffect(() => {
    if (delivered) {
      void mutate(streamedTail(delivered, stream, tail), { revalidate: false });
    }
  }, [delivered, stream, tail, mutate]);

  // The last output can come with the end of the step.
  const wasLive = useRef(live);
  useEffect(() => {
    if (wasLive.current && !live) void mutate();
    wasLive.current = live;
  }, [live, mutate]);

  return {
    data: delivered ? streamedTail(delivered, stream, tail) : data,
    isLoading,
    error: delivered ? undefined : error,
    retry: () => void mutate(),
  };
}

/** The last lines of a streamed log, as a query would read them. */
function streamedTail(
  log: StepLogSSEResponse,
  stream: Stream,
  tail: number
): LogData {
  const { stdoutContent, stderrContent, totalLines, hasMore, isEstimate } = log;
  const lines = (
    stream === Stream.stderr ? stderrContent : stdoutContent
  ).split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  const shown = lines.slice(-tail);
  return {
    content: shown.join('\n'),
    lineCount: shown.length,
    totalLines,
    hasMore: hasMore || shown.length < lines.length,
    isEstimate,
  };
}
