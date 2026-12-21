// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CalendarX2 } from 'lucide-react';
import { Link } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useI18n } from '@/i18n/I18nProvider';
import { workflowPath } from '../lib/backfillLinks';
import { missedSlotsCount, missedSlotsMessage } from '../lib/missedSlots';

type Props = {
  fileName: string;
  missed: components['schemas']['MissedSlots'];
};

/**
 * The slots that the workflow of a DAG list row missed. It opens the
 * workflow's page, whose notice offers to backfill or dismiss them.
 */
export function DAGMissedSlotsChip({ fileName, missed }: Props) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const color = 'var(--status-warning)';
  return (
    <Link
      to={workflowPath(fileName, remoteNode)}
      title={missedSlotsMessage(missed, ts)}
      className="inline-flex h-[18px] max-w-full items-center gap-1 rounded px-1.5 text-[11px] hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      style={{
        color,
        backgroundColor: `color-mix(in srgb, ${color} 12%, transparent)`,
      }}
      onClick={(event) => event.stopPropagation()}
    >
      <CalendarX2 className="h-3 w-3 shrink-0" aria-hidden="true" />
      <span className="truncate">
        {missed.slots === 1
          ? ts('1 missed slot')
          : ts('{count} missed slots', { count: missedSlotsCount(missed) })}
      </span>
    </Link>
  );
}
