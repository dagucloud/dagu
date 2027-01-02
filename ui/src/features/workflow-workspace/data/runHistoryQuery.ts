// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** Whether the history holds the backfill runs: "1" or "0" (the default). */
export const SHOW_BACKFILL_KEY = 'dagu.workspace.runTimelineBackfill';

/** The choice of the user that SHOW_BACKFILL_KEY keeps. */
export function storedShowBackfill(): boolean {
  try {
    return window.localStorage.getItem(SHOW_BACKFILL_KEY) === '1';
  } catch {
    // Storage can be unavailable in privacy-restricted browser contexts.
    return false;
  }
}

/**
 * The parameters of '/dags/{fileName}/dag-runs' for the run history of a
 * workflow. Each reader takes them from here, so that all share one answer.
 */
export function runHistoryInit(
  fileName: string,
  remoteNode: string,
  {
    includeEphemeral = false,
    includeBackfill = false,
  }: { includeEphemeral?: boolean; includeBackfill?: boolean } = {}
) {
  return {
    params: {
      query: {
        remoteNode,
        ...(includeEphemeral ? { includeEphemeral: true } : {}),
        ...(includeBackfill ? { includeBackfill: true } : {}),
      },
      path: { fileName },
    },
  };
}
