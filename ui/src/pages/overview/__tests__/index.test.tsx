// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import OverviewPage from '..';
import { PageControls } from '@/components/PageControls';
import { PageToolbarContext } from '@/contexts/PageToolbarContext';
import { useViews } from '@/hooks/useViews';

vi.mock('../..', () => ({
  default: () => (
    <>
      <PageControls>
        <button type="button">Filter</button>
      </PageControls>
      <div>Activity panel</div>
    </>
  ),
}));

vi.mock('../../cockpit', () => ({
  default: () => <div>Cockpit panel</div>,
}));

// Stub the views feature modules so importing the page does not pull in the
// real API client (which expects a build-time getConfig global).
vi.mock('@/hooks/useViews', () => ({
  useViews: vi.fn(),
}));

vi.mock('@/features/views/ViewEditorDialog', () => ({
  ViewEditorDialog: () => null,
}));

vi.mock('@/features/views/ViewPanel', () => ({
  ViewPanel: ({ view }: { view: { name: string } }) => (
    <div>View panel: {view.name}</div>
  ),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => true,
  useCanManageViews: () => true,
}));

const useViewsMock = vi.mocked(useViews);

// The page hosts a peek, which reads the URL.
function renderPage(ui: React.ReactElement, entry = '/') {
  return render(ui, {
    wrapper: ({ children }) => (
      <MemoryRouter initialEntries={[entry]}>{children}</MemoryRouter>
    ),
  });
}

function mockViews(views: Array<{ id: string; name: string }>) {
  useViewsMock.mockReturnValue({
    views,
    isLoading: false,
    error: null,
    createView: vi.fn(),
    updateView: vi.fn(),
    deleteView: vi.fn(),
    refresh: vi.fn(),
  } as unknown as ReturnType<typeof useViews>);
}

describe('OverviewPage', () => {
  beforeEach(() => {
    localStorage.clear();
    mockViews([]);
  });

  // The preview of an older version had a ?peek link.
  it('opens the workflow page of a ?peek link', () => {
    renderPage(
      <Routes>
        <Route path="/" element={<OverviewPage />} />
        <Route path="/dags/:fileName" element={<p>Workflow page</p>} />
      </Routes>,
      '/?peek=etl&peekRun=run-1'
    );

    expect(screen.getByText('Workflow page')).toBeInTheDocument();
  });

  it('defaults to the Activity tab', () => {
    renderPage(<OverviewPage />);

    expect(screen.getByRole('tab', { name: /activity/i })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(screen.getByText('Activity panel')).toBeInTheDocument();
    expect(screen.queryByText('Cockpit panel')).not.toBeInTheDocument();
  });

  it('persists the last selected tab', async () => {
    const user = userEvent.setup();
    const { unmount } = renderPage(<OverviewPage />);

    await user.click(screen.getByRole('tab', { name: /cockpit/i }));

    expect(screen.getByRole('tab', { name: /cockpit/i })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(localStorage.getItem('dagu_overview_active_tab')).toBe('cockpit');

    unmount();
    renderPage(<OverviewPage />);

    expect(screen.getByRole('tab', { name: /cockpit/i })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(screen.getByText('Cockpit panel')).toBeInTheDocument();
  });

  it('honors an explicit route tab over stored state', () => {
    localStorage.setItem('dagu_overview_active_tab', 'cockpit');

    renderPage(<OverviewPage initialTab="timeline" />);

    expect(screen.getByRole('tab', { name: /activity/i })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(screen.getByText('Activity panel')).toBeInTheDocument();
  });

  it('renders a tab per saved view and shows its panel when selected', async () => {
    const user = userEvent.setup();
    mockViews([{ id: 'v1', name: 'Prod board' }]);

    renderPage(<OverviewPage />);

    const viewTab = screen.getByRole('tab', { name: /prod board/i });
    expect(viewTab).toBeInTheDocument();

    await user.click(viewTab);

    expect(viewTab).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByText('View panel: Prod board')).toBeInTheDocument();
    expect(localStorage.getItem('dagu_overview_active_tab')).toBe('view:v1');
  });

  it('puts the views and the filters of the open one in the toolbar of the window', () => {
    const toolbar = document.createElement('div');
    document.body.append(toolbar);
    renderPage(
      <PageToolbarContext.Provider value={{ title: null, controls: toolbar }}>
        <OverviewPage />
      </PageToolbarContext.Provider>
    );

    const inToolbar = within(toolbar);
    expect(inToolbar.getByRole('tab', { name: /activity/i })).toBeVisible();
    expect(inToolbar.getByRole('button', { name: 'Filter' })).toBeVisible();
    expect(screen.getByRole('tabpanel')).toHaveTextContent(/^Activity panel$/);
    toolbar.remove();
  });
});
