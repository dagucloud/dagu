// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { expect, it, vi } from 'vitest';
import { WorkerAccessReason } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useQuery } from '@/hooks/api';
import WorkerScreensPage from '..';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn(), useClient: vi.fn() }));

function renderPage(errorReason: WorkerAccessReason): void {
  vi.mocked(useQuery).mockReturnValue({
    data: { workers: [], errors: ['the read failed'], errorReason },
  } as never);
  render(
    <MemoryRouter>
      <AppBarContext.Provider value={{ setTitle: vi.fn() } as never}>
        <WorkerScreensPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

// A server needs no coordinator, so having none is no failure.
it('shows an empty page while no coordinator is running', () => {
  renderPage(WorkerAccessReason.no_coordinator);

  expect(screen.getByText('No screens to show')).toBeVisible();
  expect(document.querySelector('.text-error')).toBeNull();
});

it('shows why a running coordinator did not answer', () => {
  renderPage(WorkerAccessReason.peer_token_mismatch);

  expect(document.querySelector('.text-error')).not.toBeNull();
  expect(screen.queryByText('No screens to show')).not.toBeInTheDocument();
});
