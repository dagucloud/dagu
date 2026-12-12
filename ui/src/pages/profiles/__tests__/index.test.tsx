// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ProjectState,
  RuntimeProfileEntryKind,
  RuntimeProfileStatus,
  UserRole,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ProjectContext } from '@/contexts/ProjectContext';
import { useQuery } from '@/hooks/api';
import ProfilesPage from '..';

const mutateMock = vi.fn();
const patchMock = vi.fn();

vi.mock('@/contexts/AuthContext', () => ({
  useCanManageProfiles: () => true,
  useCanManageSecrets: () => true,
  useIsAdmin: () => false,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    DELETE: vi.fn(),
    PATCH: patchMock,
    POST: vi.fn(),
    PUT: vi.fn(),
  }),
  useQuery: vi.fn(),
}));

const useQueryMock = useQuery as unknown as {
  mockImplementation: (fn: (path: string) => unknown) => void;
};

function renderPage(initialEntry = '/profiles') {
  render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <AppBarContext.Provider
        value={
          {
            setTitle: vi.fn(),
            selectedRemoteNode: 'local',
          } as never
        }
      >
        <ProfilesPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

// A developer of a project that is not the default one, with no server role.
function renderInProject() {
  render(
    <MemoryRouter initialEntries={['/profiles']}>
      <ProjectContext.Provider
        value={{
          projects: [
            {
              name: 'payments',
              displayName: 'Payments',
              createdAt: '2026-01-01T00:00:00Z',
              state: ProjectState.active,
              role: UserRole.developer,
            },
          ],
          loaded: true,
          error: null,
          project: 'payments',
          selectProject: () => undefined,
          refresh: () => undefined,
        }}
      >
        <AppBarContext.Provider
          value={
            {
              setTitle: vi.fn(),
              selectedRemoteNode: 'local',
            } as never
          }
        >
          <ProfilesPage />
        </AppBarContext.Provider>
      </ProjectContext.Provider>
    </MemoryRouter>
  );
}

describe('ProfilesPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useQueryMock.mockImplementation((path: string) => {
      if (path === '/profiles') {
        return {
          data: {
            profiles: [
              {
                id: 'prod-id',
                name: 'prod',
                status: RuntimeProfileStatus.active,
                protected: true,
                description: 'Production credentials',
                entries: [
                  {
                    key: 'API_TOKEN',
                    kind: RuntimeProfileEntryKind.secret,
                    createdAt: '2026-01-01T00:00:00Z',
                    updatedAt: '2026-01-01T00:00:00Z',
                  },
                ],
                createdAt: '2026-01-01T00:00:00Z',
                updatedAt: '2026-01-01T00:00:00Z',
              },
            ],
          },
          mutate: mutateMock,
          isLoading: false,
        };
      }

      return {
        data: undefined,
        mutate: vi.fn(),
        isLoading: false,
      };
    });
  });

  it('switches between separate profile and secret ref tabs', async () => {
    const user = userEvent.setup();
    renderPage();
    const profilesTab = screen.getByRole('tab', { name: 'Profiles' });
    const secretRefsTab = screen.getByRole('tab', {
      name: 'Secret refs',
    });
    const profilesPanel = document.getElementById('profiles-panel');
    const secretRefsPanel = document.getElementById('secret-refs-panel');

    expect(
      screen.getByRole('heading', { name: 'Profiles & Secrets', level: 1 })
    ).toBeVisible();
    expect(profilesTab).toHaveAttribute('aria-selected', 'true');
    expect(profilesTab).toHaveAttribute('tabindex', '0');
    expect(secretRefsTab).toHaveAttribute('tabindex', '-1');
    expect(profilesPanel).toBeVisible();
    expect(secretRefsPanel).not.toBeVisible();
    expect(
      screen.getByRole('heading', { name: 'Profiles', level: 2 })
    ).toBeVisible();
    expect(
      screen.getByRole('heading', {
        name: 'Secret refs',
        level: 2,
        hidden: true,
      })
    ).not.toBeVisible();

    profilesTab.focus();
    await user.keyboard('{ArrowRight}');

    expect(
      screen.getByRole('heading', { name: 'Secret refs', level: 2 })
    ).toBeVisible();
    expect(secretRefsTab).toHaveAttribute('aria-selected', 'true');
    expect(secretRefsTab).toHaveAttribute('tabindex', '0');
    expect(secretRefsTab).toHaveFocus();
    expect(profilesTab).toHaveAttribute('tabindex', '-1');
    expect(profilesPanel).not.toBeVisible();
    expect(secretRefsPanel).toBeVisible();

    await user.keyboard('{ArrowLeft}');

    expect(profilesTab).toHaveAttribute('aria-selected', 'true');
    expect(profilesTab).toHaveFocus();
    expect(
      screen.getByRole('heading', { name: 'Profiles', level: 2 })
    ).toBeVisible();
  });

  it('names the selected project', () => {
    renderInProject();

    expect(
      screen.getByText(
        'Manage the environment profiles and secret references that runs in the Payments project use.'
      )
    ).toBeVisible();
  });

  // The server lets a project developer change the defaults of the project.
  it('reads the defaults of a project for its developer', () => {
    renderInProject();

    const calls = (useQuery as unknown as { mock: { calls: unknown[][] } }).mock
      .calls;
    const defaults = calls.filter(([path]) => path === '/profiles/_defaults');
    expect(defaults.length).toBeGreaterThan(0);
    expect(defaults.every(([, init]) => init != null)).toBe(true);
  });

  it('sets the default profile of a project', async () => {
    const user = userEvent.setup();
    patchMock.mockResolvedValue({ data: {} });
    renderInProject();

    await user.click(screen.getByRole('combobox', { name: 'Default profile' }));
    await user.click(screen.getByRole('option', { name: /prod/ }));

    expect(patchMock).toHaveBeenCalledWith('/profiles/_defaults', {
      params: { query: { remoteNode: 'local' } },
      body: { defaultProfile: 'prod' },
    });
  });

  it('disables protected profile mutations for non-admin managers', async () => {
    const user = userEvent.setup();
    renderPage();

    expect(screen.getByText('prod')).toBeVisible();
    expect(screen.getByText('Protected')).toBeVisible();
    expect(screen.getByText('Admin')).toBeVisible();

    expect(screen.getByRole('button', { name: 'Variable' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Secret' })).toBeDisabled();
    expect(
      screen.getByRole('button', { name: 'Edit API_TOKEN' })
    ).toBeDisabled();
    expect(
      screen.getByRole('button', { name: 'Delete API_TOKEN' })
    ).toBeDisabled();
    expect(
      screen.getByRole('button', { name: 'Actions for prod' })
    ).toBeDisabled();

    await user.click(screen.getByRole('button', { name: 'Add profile' }));

    expect(screen.getByRole('checkbox', { name: 'Protected' })).toBeDisabled();
  });
});
