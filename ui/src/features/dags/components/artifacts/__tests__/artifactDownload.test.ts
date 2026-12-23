// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import createClient from 'openapi-fetch';
import { describe, expect, it } from 'vitest';
import type { paths } from '@/api/v1/schema';
import { fetchArtifactDownload } from '../artifactDownload';

const run = { dagRunName: 'example', dagRunId: 'run-1', remoteNode: 'local' };

/** Downloads an artifact from a server that answers with an empty body. */
function downloadEmptyBody(status: number, statusText = '') {
  const client = createClient<paths>({
    baseUrl: 'http://localhost/api/v1',
    fetch: async () =>
      new Response(null, {
        status,
        statusText,
        headers: { 'Content-Length': '0' },
      }),
  });
  return fetchArtifactDownload(client, run, 'out/empty.txt');
}

describe('fetchArtifactDownload', () => {
  it('returns an empty blob for an empty artifact', async () => {
    const { data } = await downloadEmptyBody(200);

    expect(data).toBeInstanceOf(Blob);
    expect(data.size).toBe(0);
  });

  // HTTP/2 has no status text.
  it.each([
    ['Bad Gateway', 'Bad Gateway'],
    ['', 'Download failed'],
  ])(
    'rejects a failure with an empty body and status text "%s"',
    async (statusText, message) => {
      await expect(downloadEmptyBody(502, statusText)).rejects.toThrow(message);
    }
  );
});
