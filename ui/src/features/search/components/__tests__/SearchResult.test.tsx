// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import SearchResult from '../SearchResult';

const { getMock } = vi.hoisted(() => ({
  getMock: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    GET: getMock,
  }),
}));

describe('SearchResult', () => {
  beforeEach(() => {
    getMock.mockReset();
    getMock.mockResolvedValue({
      data: {
        matches: [],
        hasMore: false,
      },
    });
  });

  it('loads more DAG matches', async () => {
    render(
      <MemoryRouter>
        <SearchResult
          type="dag"
          query="needle"
          results={[
            {
              fileName: 'build',
              name: 'build',
              matches: [
                {
                  line: 'needle',
                  lineNumber: 3,
                  startLine: 3,
                },
              ],
              hasMoreMatches: true,
              nextMatchesCursor: 'cursor-1',
            },
          ]}
        />
      </MemoryRouter>
    );

    await userEvent.click(
      screen.getByRole('button', { name: 'Show more matches' })
    );

    await waitFor(() => {
      expect(getMock).toHaveBeenCalledTimes(1);
    });

    expect(getMock).toHaveBeenCalledWith('/search/dags/{fileName}/matches', {
      params: {
        path: { fileName: 'build' },
        query: {
          remoteNode: 'local',
          q: 'needle',
          cursor: 'cursor-1',
        },
      },
    });
  });

  it('links DAG results to the result project', () => {
    render(
      <MemoryRouter>
        <SearchResult
          type="dag"
          query="needle"
          results={[
            {
              fileName: 'build',
              name: 'build',
              project: 'team-a',
              matches: [
                {
                  line: 'needle',
                  lineNumber: 3,
                  startLine: 3,
                },
              ],
              hasMoreMatches: false,
            },
          ]}
        />
      </MemoryRouter>
    );

    const link = screen.getByRole('link', { name: /build/i });
    expect(link.getAttribute('href')).toBe('/dags/build/spec?project=team-a');
  });

  // The informational workspace of a result never shortens the page path.
  it('loads more Wiki page matches by the full page path', async () => {
    render(
      <MemoryRouter>
        <SearchResult
          type="wiki"
          query="needle"
          results={[
            {
              id: 'team-a/runbooks/deploy',
              title: 'deploy',
              description: '',
              workspace: 'team-a',
              matches: [
                {
                  line: 'needle',
                  lineNumber: 3,
                  startLine: 3,
                },
              ],
              hasMoreMatches: true,
              nextMatchesCursor: 'cursor-1',
            },
          ]}
        />
      </MemoryRouter>
    );

    await userEvent.click(
      screen.getByRole('button', { name: 'Show more matches' })
    );

    await waitFor(() => {
      expect(getMock).toHaveBeenCalledTimes(1);
    });

    expect(getMock).toHaveBeenCalledWith('/search/wiki/matches', {
      params: {
        query: {
          remoteNode: 'local',
          path: 'team-a/runbooks/deploy',
          q: 'needle',
          cursor: 'cursor-1',
        },
      },
    });
  });
});
