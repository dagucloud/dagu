// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useQuery } from '@/hooks/api';
import MigrationReportPage from '..';

vi.mock('@/hooks/api', () => ({
  useQuery: vi.fn(),
}));

type Report = components['schemas']['MigrationReport'];

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

function renderReport(answer: { data?: Report; error?: unknown }) {
  useQueryMock.mockReturnValue({ ...answer, mutate: vi.fn() });
  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
      >
        <MigrationReportPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

const many = Array.from({ length: 250 }, (_, i) => `/dags/file-${i}.yaml`);

const REPORT = {
  namespaces: [
    {
      name: 'billing-ops',
      displayName: 'Billing Ops',
      files: ['/dags/a.yaml', '/dags/b.yaml'],
      baseConfig: ['/home/base.yaml', '/dags/workspaces/Billing Ops/base.yaml'],
      baseConfigV2Order: true,
      stateDir: '/data/namespaces/billing-ops',
      runsDir: '/data/namespaces/billing-ops/runs',
      logDir: '/var/log/dagu/.namespaces/billing-ops',
      artifactDir: '/data/namespaces/billing-ops/artifacts',
      runWorkDir: '/data/namespaces/billing-ops/work',
      secrets: 2,
      profileDefaults: 0,
      notificationRoutes: 0,
      incidentPolicies: 1,
      views: 2,
    },
  ],
  moves: [
    {
      from: '/data/dag-runs',
      to: '/data/namespaces/default/runs',
      stays: ['/data/dag-runs/admin'],
    },
    {
      from: '/data/secrets',
      to: '/data/namespaces/default/settings/secrets',
      note: 'Each workspace’s own entries then move on to its namespace.',
    },
  ],
  attention: [
    {
      kind: 'renamed-workspace',
      title: 'Workspaces whose names change',
      action: 'Nothing to do.',
      items: ['Billing Ops -> billing-ops'],
    },
    {
      kind: 'file-in-place',
      title: 'Files that run in place',
      action:
        'Move each file to /namespaces/<namespace>/ to stop running it in place.',
      items: many,
    },
  ],
} as Report;

describe('MigrationReportPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
  });

  it('shows what moved', () => {
    renderReport({ data: REPORT });

    const row = screen.getByText('billing-ops').closest('tr') as HTMLElement;
    const cells = within(row);
    expect(cells.getByText('From workspace Billing Ops')).toBeVisible();
    expect(cells.getByText('2')).toBeVisible();
    expect(
      cells.getByText(
        'Read in v2’s order until the namespace has a base.yaml of its own.'
      )
    ).toBeVisible();
    // Only the directory set apart from the state directory is listed.
    expect(
      cells.getByText('/var/log/dagu/.namespaces/billing-ops')
    ).toBeVisible();
    expect(cells.queryByText('/data/namespaces/billing-ops/runs')).toBeNull();
    // Only the kinds of settings that moved are listed.
    expect(cells.getByText('Secrets: 2')).toBeVisible();
    expect(cells.getByText('Incident policies: 1')).toBeVisible();
    expect(cells.getByText('Saved views: 2')).toBeVisible();
    expect(cells.queryByText('Profile defaults: 0')).toBeNull();

    expect(screen.getByText('/data/dag-runs')).toBeVisible();
    expect(screen.getByText('/data/namespaces/default/runs')).toBeVisible();
    expect(screen.getByText('/data/dag-runs/admin')).toBeVisible();
    expect(
      screen.getByText(
        'Each workspace’s own entries then move on to its namespace.'
      )
    ).toBeVisible();
  });

  it('shows each group with its title, action, and items', () => {
    renderReport({ data: REPORT });

    const group = screen.getByRole('region', {
      name: 'Workspaces whose names change',
    });
    expect(within(group).getByText('Nothing to do.')).toBeVisible();
    expect(within(group).getByText('Billing Ops -> billing-ops')).toBeVisible();
    expect(
      screen.getByRole('link', { name: 'Files that run in place 250' })
    ).toHaveAttribute('href', '#attention-file-in-place');
  });

  // Hundreds of items stay out of the way until the admin asks for them.
  it('shows the first items of a long group until asked for all', async () => {
    renderReport({ data: REPORT });

    const group = screen.getByRole('region', {
      name: 'Files that run in place',
    });
    expect(within(group).getAllByRole('listitem')).toHaveLength(10);
    const user = userEvent.setup();
    await user.click(
      within(group).getByRole('button', { name: 'Show all 250' })
    );
    expect(within(group).getAllByRole('listitem')).toHaveLength(250);
  });

  it('says that nothing needs attention', () => {
    renderReport({ data: { ...REPORT, attention: [] } });

    expect(screen.getByText('Nothing needs your attention.')).toBeVisible();
    expect(
      screen.queryByRole('heading', { name: 'Needs attention' })
    ).toBeNull();
  });

  it('keeps its heading when the report fails to load', () => {
    renderReport({ error: { code: 'internal', message: 'read report: EIO' } });

    expect(screen.getByRole('alert')).toHaveTextContent('read report: EIO');
    expect(
      screen.getByRole('heading', { name: 'Migration report' })
    ).toBeVisible();
  });

  it('explains an install without a report', () => {
    renderReport({ error: { code: 'not_found', message: 'no report' } });

    expect(
      screen.getByRole('heading', { name: 'No migration report' })
    ).toBeVisible();
    expect(
      screen.getByRole('link', { name: 'Back to namespaces' })
    ).toHaveAttribute('href', '/namespaces');
  });
});
