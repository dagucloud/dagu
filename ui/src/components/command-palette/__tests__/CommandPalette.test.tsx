// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { buildDAGPageURL } from '@/features/dag-runs/lib/dagRunUrls';
import { useQuery } from '@/hooks/api';
import { I18nProvider } from '@/i18n/I18nProvider';
import { CommandPaletteProvider } from '../CommandPaletteProvider';
import { loadLazy } from '@/test/loadLazy';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn() }));

vi.mock('@/hooks/useNavigationSections', () => ({
  useNavigationSections: () => ({
    mainItems: [{ to: '/dag-runs', text: 'Executions', icon: null }],
    sections: [
      {
        key: 'resources',
        scope: 'namespace',
        label: 'Resources',
        items: [{ to: '/artifacts', text: 'Artifacts', icon: null }],
      },
      {
        key: 'monitor',
        scope: 'server',
        label: 'Monitor',
        items: [
          {
            to: '/system-status',
            text: 'System Status',
            icon: null,
            subpages: [{ to: '/terminal', text: 'Terminal', icon: null }],
          },
          {
            to: '/license',
            text: 'Dagu Cloud',
            icon: null,
            keywords: ['license'],
          },
        ],
      },
    ],
  }),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

function CurrentLocation() {
  const location = useLocation();
  return (
    <output aria-label="location">{location.pathname + location.search}</output>
  );
}

function renderPalette() {
  render(
    <UserPreferencesProvider>
      <I18nProvider>
        <MemoryRouter initialEntries={['/dags']}>
          <AppBarContext.Provider
            value={
              {
                selectedRemoteNode: 'local',
              } as never
            }
          >
            <CommandPaletteProvider>
              <Routes>
                <Route path="*" element={<CurrentLocation />} />
              </Routes>
            </CommandPaletteProvider>
          </AppBarContext.Provider>
        </MemoryRouter>
      </I18nProvider>
    </UserPreferencesProvider>
  );
}

async function openPalette() {
  fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
  await loadLazy(() => import('../CommandPaletteDialog'));
  return screen.getByRole('combobox', { name: 'Command palette' });
}

beforeEach(() => {
  useQueryMock.mockReset();
  useQueryMock.mockReturnValue({
    data: {
      dags: [
        {
          fileName: 'etl-daily.yaml',
          dag: { name: 'etl-daily', description: 'Load the warehouse' },
        },
      ],
    },
    isLoading: false,
  });
});

describe('CommandPalette', () => {
  it('uses the desktop binding instead of Cmd+K after a remap', async () => {
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
      paletteShortcut: {
        keys: 'Meta+P',
        label: '⌘P',
        matches: (event: KeyboardEvent) => event.metaKey && event.key === 'p',
      },
    });
    try {
      renderPalette();
      fireEvent.keyDown(window, { key: 'k', metaKey: true });
      await loadLazy(() => import('../CommandPaletteDialog'));
      expect(screen.queryByRole('combobox')).toBeNull();
      fireEvent.keyDown(window, { key: 'p', metaKey: true });
      expect(
        await screen.findByRole('combobox', { name: 'Command palette' })
      ).toBeVisible();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('opens with Ctrl+K and jumps to a workflow', async () => {
    renderPalette();

    const input = await openPalette();
    expect(screen.getByRole('option', { name: /etl-daily/ })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    fireEvent.keyDown(input, { key: 'Enter' });

    expect(screen.getByRole('status', { name: 'location' })).toHaveTextContent(
      '/dags/etl-daily.yaml'
    );
    expect(screen.getByRole('status', { name: 'location' }).textContent).toBe(
      buildDAGPageURL({ fileName: 'etl-daily.yaml', remoteNode: 'local' })
    );
  });

  // A page that the sidebar leaves to its hub page is still listed.
  it('filters pages and offers a content search for the query', async () => {
    renderPalette();

    const input = await openPalette();
    fireEvent.change(input, { target: { value: 'terminal' } });

    expect(screen.getByRole('option', { name: /Terminal/ })).toBeVisible();
    expect(
      screen.queryByRole('option', { name: /Executions/ })
    ).not.toBeInTheDocument();
    fireEvent.click(
      screen.getByRole('option', {
        name: 'Search workflow contents for "terminal"',
      })
    );

    expect(screen.getByRole('status', { name: 'location' })).toHaveTextContent(
      '/search?q=terminal'
    );
  });

  it('lists the pages of the server apart from those of the namespace', async () => {
    renderPalette();
    await openPalette();

    const text = screen.getByRole('listbox').textContent ?? '';
    const order = ['Pages', 'Artifacts', 'Server', 'System Status'].map(
      (name) => text.indexOf(name)
    );
    expect(order).not.toContain(-1);
    expect(order).toEqual([...order].sort((a, b) => a - b));
  });

  it('finds a page by its keywords', async () => {
    renderPalette();

    const input = await openPalette();
    fireEvent.change(input, { target: { value: 'license' } });

    expect(screen.getByRole('option', { name: /Dagu Cloud/ })).toBeVisible();
  });

  // The workflows found for the text before stay listed while the server
  // searches the new text, narrowed to it at once, so the list does not
  // empty and refill as the text changes.
  it('narrows the workflows it has to the text typed', async () => {
    useQueryMock.mockReturnValue({
      data: {
        dags: [
          { fileName: 'etl-daily.yaml', dag: { name: 'etl-daily' } },
          { fileName: 'weekly-report.yaml', dag: { name: 'Weekly Report' } },
        ],
      },
      isLoading: false,
    });
    renderPalette();

    const input = await openPalette();
    fireEvent.change(input, { target: { value: 'REP' } });

    expect(screen.getByRole('option', { name: /Weekly Report/ })).toBeVisible();
    expect(
      screen.queryByRole('option', { name: /etl-daily/ })
    ).not.toBeInTheDocument();
  });

  it('leaves Ctrl+K to the code editor when it has focus', () => {
    renderPalette();
    const editor = document.createElement('div');
    editor.className = 'monaco-editor';
    const textarea = document.createElement('textarea');
    editor.appendChild(textarea);
    document.body.appendChild(editor);

    fireEvent.keyDown(textarea, { key: 'k', ctrlKey: true });

    expect(
      screen.queryByRole('combobox', { name: 'Command palette' })
    ).not.toBeInTheDocument();
    editor.remove();
  });
});
