// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import { Stream } from '@/api/v1/schema';
import type { StepLogSource } from './useStepLogQuery';
import { useStepLogTail } from './useStepLogTail';

/** The lines at the end of a log that a log viewer first shows. */
export const LOG_TAIL_LINES = 1000;

type Options = {
  /** False once the reader chose a stream: the default is not used. */
  enabled: boolean;
  /** Whether the step still writes output. */
  live: boolean;
  /** The reader left the live end: the stream stays as it is. */
  held?: boolean;
  /** How many lines the viewer shows, so that both read the log once. */
  tail?: number;
};

/**
 * The stream that a log shows until the reader chooses one: stdout, or stderr
 * as long as only stderr has content. An agent writes its reply to stdout when
 * it ends, and tells before that on stderr what it does.
 */
export function useDefaultStream(
  source: StepLogSource,
  { enabled, live, held = false, tail = LOG_TAIL_LINES }: Options
): Stream {
  const stdout = useStepLogTail(source, {
    stream: Stream.stdout,
    tail,
    live,
    enabled,
  });
  const onlyStderr = enabled && !stdout.isLoading && !stdout.data?.content;
  const stderr = useStepLogTail(source, {
    stream: Stream.stderr,
    tail,
    live,
    enabled: onlyStderr,
  });
  const current =
    onlyStderr && stderr.data?.content ? Stream.stderr : Stream.stdout;
  const [shown, setShown] = useState(current);
  const next = held ? shown : current;
  if (next !== shown) setShown(next);
  return next;
}
