// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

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
