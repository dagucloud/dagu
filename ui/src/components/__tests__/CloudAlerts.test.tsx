// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  LicenseMonitoringLevel,
  LicenseStatusResponseConnectedVia,
} from '@/api/v1/schema';
import { CloudAlerts } from '@/components/CloudAlerts';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useIsAdmin } from '@/contexts/AuthContext';
import type { LicenseStatus } from '@/contexts/ConfigContext';
import { LicenseContext } from '@/contexts/LicenseContext';
import { useLicenseMonitoring } from '@/hooks/useLicenseMonitoring';

vi.mock('@/contexts/AuthContext', () => ({ useIsAdmin: vi.fn() }));
vi.mock('@/hooks/useLicenseMonitoring', () => ({
  useLicenseMonitoring: vi.fn(),
}));

const useIsAdminMock = vi.mocked(useIsAdmin);
const useLicenseMonitoringMock = vi.mocked(useLicenseMonitoring);

const community: LicenseStatus = {
  valid: false,
  plan: '',
  expiry: '',
  features: [],
  gracePeriod: false,
  graceEndsAt: '',
  community: true,
  source: '',
  warningCode: '',
  error: '',
};

const connected: LicenseStatus = {
  ...community,
  community: false,
  valid: true,
  plan: 'free',
  serverId: 'srv-1',
  connectedVia: LicenseStatusResponseConnectedVia.console,
  consoleUrl: 'https://console.example.com/servers',
};

const heading = /Dagu Cloud alerts/;

function renderAlerts(
  state: { license?: LicenseStatus; error?: unknown } = { license: community },
  level?: LicenseMonitoringLevel,
  remoteNode = 'local'
) {
  useLicenseMonitoringMock.mockReturnValue({
    monitoring: level ? { level, chosen: true, configured: false } : undefined,
  } as never);
  return render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={{ selectedRemoteNode: remoteNode } as never}
      >
        <LicenseContext.Provider value={{ ...state, mutate: vi.fn() }}>
          <CloudAlerts />
        </LicenseContext.Provider>
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

describe('CloudAlerts', () => {
  beforeEach(() => {
    localStorage.clear();
    useIsAdminMock.mockReturnValue(true);
  });

  it('offers a Community admin to connect', () => {
    renderAlerts();

    const row = screen.getByRole('region', { name: heading });
    expect(row).toHaveTextContent('Off');
    // It says what only Dagu Cloud does, free and with a paid plan.
    expect(row).toHaveTextContent('Watches this server from outside');
    expect(row).toHaveTextContent("a scheduled run doesn't start");
    expect(
      screen.getByRole('link', { name: 'Connect to Dagu Cloud' })
    ).toHaveAttribute('href', '/settings#monitoring');
  });

  it.each([
    ['a non-admin', false, { license: community }],
    [
      'a license not connected to Dagu Cloud',
      true,
      {
        license: { ...community, community: false, valid: true, plan: 'team' },
      },
    ],
    ['a license still loading', true, {}],
    ['an unreadable license', true, { error: new Error('unavailable') }],
    [
      'an environment license',
      true,
      { license: { ...community, source: 'env' } },
    ],
  ])('stays hidden for %s', (_, admin, state) => {
    useIsAdminMock.mockReturnValue(admin);

    renderAlerts(state);

    expect(
      screen.queryByRole('region', { name: heading })
    ).not.toBeInTheDocument();
  });

  it('stays dismissed for that server only', () => {
    renderAlerts();
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(
      screen.queryByRole('region', { name: heading })
    ).not.toBeInTheDocument();
    cleanup();

    renderAlerts();
    expect(
      screen.queryByRole('region', { name: heading })
    ).not.toBeInTheDocument();
    cleanup();

    renderAlerts(undefined, undefined, 'edge');
    expect(screen.getByRole('region', { name: heading })).toBeVisible();
  });

  // Workflow failures reach Dagu Cloud only with run status; a server that
  // reports nothing gets no alert at all. The free plan alerts by email.
  it.each([
    [
      LicenseMonitoringLevel.errors,
      'On',
      "Emails the workspace's owners and admins",
      'Manage alerts',
      'https://console.example.com/notifications',
    ],
    [
      LicenseMonitoringLevel.health,
      'On',
      'Report run status to also get failed workflows',
      'Change',
      '/settings#monitoring',
    ],
    [
      LicenseMonitoringLevel.off,
      'Off',
      'Dagu Cloud sends no alerts',
      'Turn on',
      '/settings#monitoring',
    ],
  ])(
    'says what a server reporting %s gets',
    (level, state, detail, action, href) => {
      renderAlerts({ license: connected }, level);

      const row = screen.getByRole('region', { name: heading });
      expect(row).toHaveTextContent(state);
      expect(row).toHaveTextContent(detail);
      expect(screen.getByRole('link', { name: action })).toHaveAttribute(
        'href',
        href
      );
      expect(
        screen.queryByRole('button', { name: 'Dismiss' })
      ).not.toBeInTheDocument();
    }
  );

  it('sends a paid or trial workspace to its channels in Dagu Console', () => {
    renderAlerts(
      { license: { ...connected, plan: 'team' } },
      LicenseMonitoringLevel.runs
    );

    expect(screen.getByRole('region', { name: heading })).toHaveTextContent(
      'the emails and channels set in Dagu Console, such as Slack'
    );
    expect(screen.getByRole('link', { name: 'Manage alerts' })).toHaveAttribute(
      'href',
      'https://console.example.com/notifications'
    );
  });
});
