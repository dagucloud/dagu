// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { cleanup, render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { useInfinite } from '@/hooks/api';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { SearchStateProvider } from '@/contexts/SearchStateContext';
import SearchPage from '../index';

vi.mock('@/hooks/api', () => ({
  useInfinite: vi.fn(),
}));

vi.mock('@/features/search/components/SearchResult', () => ({
  __esModule: true,
  default: ({ results }: { results: unknown[] }) => (
    <div data-testid="dag-results">{results.length}</div>
  ),
}));

class IntersectionObserverMock {
  observe() {
    return;
  }

  disconnect() {
    return;
  }

  unobserve() {
    return;
  }
}

beforeEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.stubGlobal('IntersectionObserver', IntersectionObserverMock);
  window.sessionStorage.clear();
});

const mockUseInfinite = useInfinite as unknown as {
  mockReturnValue(value: unknown): void;
};

function renderSearchPage(initialEntry: string) {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <SearchStateProvider>
        <SearchPage />
      </SearchStateProvider>
    </MemoryRouter>
  );
}

describe('SearchPage', () => {
  it('keeps existing results visible when loading more fails and allows retry', async () => {
    const mutate = vi.fn();

    mockUseInfinite.mockReturnValue({
      data: [
        {
          results: [
            {
              fileName: 'build',
              name: 'build',
              hasMoreMatches: false,
              matches: [],
            },
          ],
          hasMore: true,
          nextCursor: 'cursor-1',
        },
      ],
      error: { message: 'load failed' },
      isLoading: false,
      isValidating: false,
      setSize: vi.fn(),
      mutate,
    } as never);

    renderSearchPage('/search?q=needle');

    expect(screen.getByTestId('dag-results')).toHaveTextContent('1');
    expect(screen.getByText('load failed')).toBeInTheDocument();

    await userEvent.click(
      screen.getByRole('button', { name: 'Retry load more' })
    );

    expect(mutate).toHaveBeenCalled();
  });

  it('allows clearing a previously submitted search', async () => {
    mockUseInfinite.mockReturnValue({
      data: [],
      error: undefined,
      isLoading: false,
      isValidating: false,
      setSize: vi.fn(),
      mutate: vi.fn(),
    } as never);

    renderSearchPage('/search?q=needle');

    const input = screen.getByRole('searchbox');
    await userEvent.clear(input);
    await userEvent.click(screen.getByRole('button', { name: 'Search' }));

    expect(
      screen.getByText('Enter a search term and press Enter or click Search')
    ).toBeInTheDocument();
  });

  it('searches the selected namespace', () => {
    mockUseInfinite.mockReturnValue({
      data: [],
      error: undefined,
      isLoading: false,
      isValidating: false,
      setSize: vi.fn(),
      mutate: vi.fn(),
    } as never);

    render(
      <NamespaceContext.Provider
        value={{
          enabled: true,
          namespaces: [],
          loaded: true,
          error: null,
          namespace: 'infra',
          selectNamespace: () => undefined,
          refresh: () => undefined,
        }}
      >
        <MemoryRouter initialEntries={['/search?q=needle']}>
          <SearchStateProvider>
            <SearchPage />
          </SearchStateProvider>
        </MemoryRouter>
      </NamespaceContext.Provider>
    );

    const calls = (useInfinite as unknown as { mock: { calls: unknown[][] } })
      .mock.calls;
    const getKey = calls[calls.length - 1]![1] as (
      index: number,
      previous: null
    ) => { params: { query: { namespace?: string } } };
    expect(getKey(0, null).params.query.namespace).toBe('infra');
  });

  it('treats the legacy docs scope as Wiki search', () => {
    mockUseInfinite.mockReturnValue({
      data: [],
      error: undefined,
      isLoading: false,
      isValidating: false,
      setSize: vi.fn(),
      mutate: vi.fn(),
    } as never);

    renderSearchPage('/search?q=needle&scope=docs');

    expect(mockUseInfinite).toHaveBeenCalledWith(
      '/search/wiki',
      expect.any(Function),
      expect.any(Object)
    );
    expect(screen.getByRole('button', { name: 'Wiki' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );
  });
});
