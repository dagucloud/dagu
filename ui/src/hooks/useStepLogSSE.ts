// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Stream } from '@/api/v1/schema';
import { buildSSEEndpoint, SSEState, useSSE } from './useSSE';

/** The tail of the subscribed stream. The content of the other one is empty. */
export interface StepLogSSEResponse {
  stdoutContent: string;
  stderrContent: string;
  lineCount: number;
  totalLines: number;
  hasMore: boolean;
  /** Absent when a remote node of an older version answers. */
  isEstimate?: boolean;
}

export function useStepLogSSE(
  name: string,
  dagRunId: string,
  stepName: string,
  stream: Stream,
  enabled: boolean = true,
  remoteNode?: string
): SSEState<StepLogSSEResponse> {
  const endpoint = buildSSEEndpoint(
    `/events/dag-runs/${encodeURIComponent(name)}/${encodeURIComponent(dagRunId)}/logs/steps/${encodeURIComponent(stepName)}`,
    { stream: stream === Stream.stderr ? stream : undefined }
  );
  return useSSE<StepLogSSEResponse>(endpoint, enabled, remoteNode);
}
