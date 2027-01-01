// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import createClient from 'openapi-fetch';
import { describe, expect, it } from 'vitest';
import type { paths } from '@/api/v1/schema';
import type { useClient } from '@/hooks/api';
import { readSkillFile } from '../api';

function read(response: Response) {
  const client = createClient<paths>({
    baseUrl: 'http://localhost/api/v1',
    fetch: async () => response,
  }) as unknown as ReturnType<typeof useClient>;
  return readSkillFile(
    client,
    { name: 'pdf', remoteNode: 'local' },
    'scripts/run.sh',
    new AbortController().signal
  );
}

describe('readSkillFile', () => {
  it('reads an empty file as empty text', async () => {
    const response = new Response('', {
      status: 200,
      statusText: 'OK',
      headers: { 'Content-Length': '0', ETag: '"hash"' },
    });

    expect(await read(response)).toEqual({ text: '', hash: '"hash"' });
  });

  it('fails on an error without a body', async () => {
    const response = new Response('', {
      status: 502,
      statusText: 'Bad Gateway',
      headers: { 'Content-Length': '0' },
    });

    await expect(read(response)).rejects.toThrow('Bad Gateway');
  });
});
