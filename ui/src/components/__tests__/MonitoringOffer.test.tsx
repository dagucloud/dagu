// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook } from '@testing-library/react';
import type { ReactNode } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { useMonitoringOfferState } from '@/components/MonitoringOffer';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useIsAdmin } from '@/contexts/AuthContext';
import type { LicenseStatus } from '@/contexts/ConfigContext';
import { LicenseContext } from '@/contexts/LicenseContext';

vi.mock('@/contexts/AuthContext', () => ({ useIsAdmin: vi.fn() }));

const useIsAdminMock = vi.mocked(useIsAdmin);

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

// The workspace notice and the Dagu Cloud alerts row show the offer through
// this hook.
// parity:overview-monitoring-offer parity:shell-monitoring-offer
describe('useMonitoringOfferState', () => {
  beforeEach(() => {
    localStorage.clear();
    useIsAdminMock.mockReturnValue(true);
  });

  function renderState(
    state: { license?: LicenseStatus; error?: unknown } = {
      license: community,
    },
    remoteNode = 'local'
  ) {
    const wrapper = ({ children }: { children: ReactNode }) => (
      <AppBarContext.Provider
        value={{ selectedRemoteNode: remoteNode } as never}
      >
        <LicenseContext.Provider value={{ ...state, mutate: vi.fn() }}>
          {children}
        </LicenseContext.Provider>
      </AppBarContext.Provider>
    );
    return renderHook(() => useMonitoringOfferState(), { wrapper });
  }

  it('is visible for a Community admin', () => {
    expect(renderState().result.current.visible).toBe(true);
  });

  it.each([
    ['a non-admin', false, { license: community }],
    [
      'a licensed server',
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
  ])('is hidden for %s', (_, admin, state) => {
    useIsAdminMock.mockReturnValue(admin);
    expect(renderState(state).result.current.visible).toBe(false);
  });

  it('dismisses under the key of the selected server', () => {
    const { result } = renderState(undefined, 'edge');
    act(() => result.current.dismiss());
    expect(result.current.visible).toBe(false);
    expect(localStorage.getItem('dagu.monitoringOffer:edge')).toBe('dismissed');
    expect(renderState().result.current.visible).toBe(true);
  });
});
