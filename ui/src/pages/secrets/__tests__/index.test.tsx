// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { AppBarContext } from '@/contexts/AppBarContext';
import { WithNamespacesOn } from '@/test/namespaces';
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
  // While namespaces are on, the selected namespace's secrets stand in for
  // Global ones.
  it('names the selected namespace while namespaces are on', () => {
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
        <WithNamespacesOn>
          <SecretRefsSection />
        </WithNamespacesOn>
      </AppBarContext.Provider>
    );

    expect(screen.getByLabelText('Secret scope')).toHaveTextContent(
      'Payments namespace'
    );
  });

  it('names the namespace a new secret ref belongs to', () => {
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
        <WithNamespacesOn>
          <SecretRefsSection />
        </WithNamespacesOn>
      </AppBarContext.Provider>
    );

    fireEvent.click(screen.getByRole('button', { name: 'Add secret ref' }));

    expect(screen.getByRole('dialog')).toHaveAccessibleDescription(
      'The secret ref belongs to namespace Payments.'
    );
  });
});
