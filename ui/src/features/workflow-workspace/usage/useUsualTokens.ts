// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useWorkspaceData } from '../data/context';
import { median } from '../dock/runExtents';
import { stepHistory, tokenSamples } from '../history/stepHistoryModel';

/** With fewer runs than this to compare with, no number of tokens is usual. */
const MIN_USUAL_RUNS = 3;

/**
 * The tokens that the step usually uses: the median of its other successful
 * runs in the latest page of the history, or null when it has too few. The
 * history is read once, not followed: the past does not change while a run
 * shows. Disabled, it reads nothing.
 */
export function useUsualTokens(
  step: string,
  runId: string,
  enabled: boolean
): number | null {
  const { fileName, remoteNode, standaloneRun } =
    useWorkspaceData('useUsualTokens');
  const { data } = useQuery(
    '/dags/{fileName}/dag-runs',
    whenEnabled(enabled && fileName !== '' && !standaloneRun, {
      params: { query: { remoteNode }, path: { fileName } },
    }),
    { refreshInterval: 0, revalidateIfStale: false, revalidateOnFocus: false }
  );
  return useMemo(() => {
    const others = (data?.dagRuns ?? []).filter((r) => r.dagRunId !== runId);
    const samples = tokenSamples(stepHistory(others, step, 0));
    return samples.length < MIN_USUAL_RUNS ? null : median(samples);
  }, [data, runId, step]);
}
