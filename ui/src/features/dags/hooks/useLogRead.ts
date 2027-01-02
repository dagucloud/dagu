// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Stream, type components } from '@/api/v1/schema';
import { LOG_TAIL_LINES } from './useDefaultStream';
import { useRunLogQuery } from './useRunLogQuery';
import { useStepLogTail } from './useStepLogTail';

/**
 * Reads what the log of a step, or of the run without one, shows first, so
 * that its viewer finds it in the cache. Returns whether it is read or failed
 * to. A step without a stream shows stderr when its stdout is empty.
 */
export function useLogRead(
  dagRun: components['schemas']['DAGRunDetails'],
  step: { name: string; stream?: Stream } | null,
  enabled: boolean
): boolean {
  const { name, dagRunId } = dagRun;
  const source = {
    dagName: name,
    dagRunId,
    stepName: step?.name ?? '',
    dagRun,
  };
  const runLog = useRunLogQuery(
    { name, dagRunId, dagRun },
    { tail: LOG_TAIL_LINES },
    { dedupingInterval: 1000, revalidateOnFocus: false },
    enabled && !step
  );
  const first = useStepLogTail(source, {
    stream: step?.stream ?? Stream.stdout,
    tail: LOG_TAIL_LINES,
    live: false,
    enabled: enabled && !!step,
  });
  const firstRead = !!first.data || !!first.error;
  const wantsStderr =
    enabled && !!step && !step.stream && firstRead && !first.data?.content;
  const stderr = useStepLogTail(source, {
    stream: Stream.stderr,
    tail: LOG_TAIL_LINES,
    live: false,
    enabled: wantsStderr,
  });
  if (!step) return !!runLog.data || !!runLog.error;
  return firstRead && (!wantsStderr || !!stderr.data || !!stderr.error);
}
