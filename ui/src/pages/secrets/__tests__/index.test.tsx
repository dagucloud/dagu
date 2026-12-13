// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { AppBarContext } from '@/contexts/AppBarContext';
import { WithProjectsOn } from '@/test/projects';
import { SecretRefsSection } from '..';

vi.mock('@/hooks/api', () => ({
  useClient: () => ({}),
  useQuery: () => ({
    data: { secrets: [] },
    isLoading: false,
    mutate: vi.fn(),
  }),
}));

vi.mock('@/contexts/AuthContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/contexts/AuthContext')>()),
  useCanManageSecrets: () => true,
}));

describe('SecretRefsSection', () => {
  // While projects are on, the selected project's secrets stand in for
  // Global ones.
  it('names the selected project while projects are on', () => {
    render(
      <AppBarContext.Provider
        value={
          {
            selectedRemoteNode: 'local',
            workspaceSelection: { kind: 'all' },
            workspaces: [],
          } as never
        }
      >
        <WithProjectsOn>
          <SecretRefsSection />
        </WithProjectsOn>
      </AppBarContext.Provider>
    );

    expect(screen.getByLabelText('Secret scope')).toHaveTextContent(
      'Payments project'
    );
  });

  it('names the project a new secret ref belongs to', () => {
    render(
      <AppBarContext.Provider
        value={
          {
            selectedRemoteNode: 'local',
            workspaceSelection: { kind: 'all' },
            workspaces: [],
          } as never
        }
      >
        <WithProjectsOn>
          <SecretRefsSection />
        </WithProjectsOn>
      </AppBarContext.Provider>
    );

    fireEvent.click(screen.getByRole('button', { name: 'Add secret ref' }));

    expect(screen.getByRole('dialog')).toHaveAccessibleDescription(
      'The secret ref belongs to project Payments.'
    );
  });
});
