// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import { Button } from '@/components/ui/button';
import { useI18n } from '@/i18n/I18nProvider';

/** Tells that a read failed, and reads again on request. */
export function LoadFailure({
  children,
  onRetry,
}: {
  children: ReactNode;
  onRetry(): void;
}) {
  const { ts } = useI18n();
  return (
    <div className="flex items-center gap-2 text-xs">
      <span className="text-destructive">{children}</span>
      <Button type="button" variant="ghost" size="xs" onClick={onRetry}>
        {ts('Retry')}
      </Button>
    </div>
  );
}
