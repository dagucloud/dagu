// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import { useRunHistory } from '../data/useRunHistory';
import { median } from '../dock/runExtents';
import { stepHistory, tokenSamples } from '../history/stepHistoryModel';

/** With fewer runs than this to compare with, no number of tokens is usual. */
const MIN_USUAL_RUNS = 3;

/**
 * The tokens that the step usually uses: the median of its other successful
 * runs in the newest page of the history, or null when it has too few. It
 * shares the list, and the feed, of the run timeline. Disabled, it reads
 * nothing.
 */
export function useUsualTokens(
  step: string,
  runId: string,
  enabled: boolean
): number | null {
  const { runs } = useRunHistory({
    enabled,
    includeEphemeral: true,
    newestOnly: true,
  });
  return useMemo(() => {
    const others = runs.filter((run) => run.dagRunId !== runId);
    const samples = tokenSamples(stepHistory(others, step, 0));
    return samples.length < MIN_USUAL_RUNS ? null : median(samples);
  }, [runs, runId, step]);
}
