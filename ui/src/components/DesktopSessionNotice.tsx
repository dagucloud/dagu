// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * App-wide notice shown once the server refuses a request of the
 * generation that a desktop session pinned (Spec 110). The page keeps what
 * it shows until the user reloads it.
 *
 * @module components
 */
import { I18nText } from '@/i18n/I18nText';
import {
  addDesktopSessionChangeListener,
  isDesktopSessionChanged,
} from '@/lib/desktopSession';
import { RefreshCw } from 'lucide-react';
import { useSyncExternalStore } from 'react';

export function DesktopSessionNotice() {
  const changed = useSyncExternalStore(
    addDesktopSessionChangeListener,
    isDesktopSessionChanged
  );

  if (!changed) {
    return null;
  }

  return (
    <div
      role="alert"
      className="bg-amber-50 dark:bg-amber-950 border-b border-amber-200 dark:border-amber-800 px-4 py-1.5 flex items-center justify-between gap-3 text-sm"
    >
      <span className="flex items-center gap-2 text-amber-800 dark:text-amber-200">
        <RefreshCw className="h-4 w-4 shrink-0" />
        <I18nText text="Dagu restarted. Reload to continue." />
      </span>
      <button
        type="button"
        onClick={() => window.location.reload()}
        className="shrink-0 underline hover:no-underline text-amber-900 dark:text-amber-100"
      >
        <I18nText text="Reload" />
      </button>
    </div>
  );
}
