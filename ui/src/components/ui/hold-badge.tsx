// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Hand } from 'lucide-react';
import type { components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { useI18n } from '@/i18n/I18nProvider';
import { holdText, nodeStateText } from '@/lib/status-utils';

/** Marks a held step. The tooltip tells who holds it. */
export function HoldBadge({
  node,
}: {
  node: Pick<components['schemas']['Node'], 'status' | 'hold'>;
}) {
  const { ts } = useI18n();
  if (!node.hold) return null;
  return (
    <Badge variant="info" size="sm" title={ts(...nodeStateText(node))}>
      <Hand aria-hidden="true" />
      {ts(holdText(node.status))}
    </Badge>
  );
}
