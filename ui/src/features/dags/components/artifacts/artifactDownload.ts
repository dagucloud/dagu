// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { useClient } from '@/hooks/api';

type Client = ReturnType<typeof useClient>;

/** Identifies the DAG run whose artifacts are read. */
export type ArtifactRunRef = {
  dagRunName: string;
  dagRunId: string;
  subDAGRunId?: string | null;
  remoteNode: string;
};

/** Builds the download route of one run artifact, to save it as a file. */
export function artifactDownloadPath(
  apiURL: string,
  run: ArtifactRunRef
): string {
  const segments = ['dag-runs', run.dagRunName, run.dagRunId];
  if (run.subDAGRunId) {
    segments.push('sub-dag-runs', run.subDAGRunId);
  }
  segments.push('artifacts', 'download');
  return `${apiURL}/${segments.map(encodeURIComponent).join('/')}`;
}

/** Reads one run artifact into memory as a blob, throwing when the request fails. */
export async function fetchArtifactDownload(
  client: Client,
  run: ArtifactRunRef,
  path: string,
  signal?: AbortSignal
) {
  const request = run.subDAGRunId
    ? await client.GET(
        '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/artifacts/download',
        {
          params: {
            path: {
              name: run.dagRunName,
              dagRunId: run.dagRunId,
              subDAGRunId: run.subDAGRunId,
            },
            query: { remoteNode: run.remoteNode, path },
          },
          parseAs: 'blob',
          signal,
        }
      )
    : await client.GET('/dag-runs/{name}/{dagRunId}/artifacts/download', {
        params: {
          path: { name: run.dagRunName, dagRunId: run.dagRunId },
          query: { remoteNode: run.remoteNode, path },
        },
        parseAs: 'blob',
        signal,
      });

  // An answer with an empty body has neither data nor an error.
  if (request.error || !request.response.ok) {
    throw new Error(
      request.error?.message || request.response.statusText || 'Download failed'
    );
  }

  return { data: request.data ?? new Blob(), response: request.response };
}
