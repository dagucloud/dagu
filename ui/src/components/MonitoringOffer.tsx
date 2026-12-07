// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useContext, useMemo } from 'react';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useLicenseState } from '@/hooks/useLicense';
import { useStoredValue } from '@/hooks/useStoredValue';
import { isLicenseManagedByEnv } from '@/lib/license';

const DISMISSED = 'dismissed';

export interface MonitoringOfferState {
  visible: boolean;
  /** Hides the offer everywhere for the selected server. */
  dismiss(): void;
}

/** Where the browser keeps whether the offer was dismissed for a server. */
export function monitoringOfferKey(remoteNode: string): string {
  return `dagu.monitoringOffer:${remoteNode}`;
}

/**
 * Gates of the monitoring offer: an administrator of a Community server whose
 * license is loaded and not set by the environment, and who has not dismissed
 * the offer for the selected server.
 */
export function useMonitoringOfferState(): MonitoringOfferState {
  const isAdmin = useIsAdmin();
  const { license, loading, error } = useLicenseState();
  const { selectedRemoteNode } = useContext(AppBarContext);
  const [state, setState] = useStoredValue(
    monitoringOfferKey(selectedRemoteNode || 'local')
  );
  const visible =
    isAdmin &&
    !loading &&
    !error &&
    license.community &&
    !isLicenseManagedByEnv(license) &&
    state !== DISMISSED;
  const dismiss = useCallback(() => setState(DISMISSED), [setState]);
  return useMemo(() => ({ visible, dismiss }), [visible, dismiss]);
}
