// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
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
});
