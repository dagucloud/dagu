// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { LogTabs } from '../LogTabs';

vi.mock('@/hooks/useLicense', () => ({ useHasFeature: () => false }));

describe('LogTabs', () => {
  // The lock that marks a license without audit logs is read out too.
  it('links both log pages and marks the open one', () => {
    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <MemoryRouter initialEntries={['/audit-logs']}>
            <LogTabs>
              <p>Audit page</p>
            </LogTabs>
          </MemoryRouter>
        </I18nProvider>
      </UserPreferencesProvider>
    );

    const tabs = within(screen.getByRole('navigation', { name: 'Logs' }));
    expect(tabs.getByRole('link', { name: 'Events' })).toHaveAttribute(
      'href',
      '/event-logs'
    );
    expect(tabs.getByRole('link', { name: 'Events' })).not.toHaveAttribute(
      'aria-current'
    );
    expect(
      tabs.getByRole('link', { name: 'Audit Logs, Not included' })
    ).toHaveAttribute('aria-current', 'page');
    expect(screen.getByText('Audit page')).toBeVisible();
  });
});
