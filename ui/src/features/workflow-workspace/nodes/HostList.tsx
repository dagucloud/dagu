// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Plus } from 'lucide-react';
import { IconButton } from '@/components/ui/icon-button';
import { StatusDot } from '@/components/ui/status-dot';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { NODE_RUN_LABEL, NODE_RUN_STATUS, type HostRun } from './nodeRuns';
import { MAX_OPEN_HOSTS } from './openHosts';

/** Chooses the hosts whose output shows: one, or more to compare. */
export function HostList({
  hosts,
  open,
  onShow,
  onCompare,
}: {
  hosts: HostRun[];
  /** The hosts whose output shows. */
  open: string[];
  onShow(host: string): void;
  onCompare(host: string): void;
}) {
  const { ts } = useI18n();
  return (
    <ul aria-label={ts('Nodes')}>
      {hosts.map(({ host, run }) => {
        const isOpen = open.includes(host);
        const label = NODE_RUN_LABEL[run.status];
        return (
          <li
            key={host}
            className={cn(
              'flex items-center rounded',
              isOpen ? 'bg-primary/10' : 'hover:bg-muted/60'
            )}
          >
            <button
              type="button"
              aria-pressed={isOpen}
              title={
                run.failedStep
                  ? ts('Failed at {step}', { step: run.failedStep })
                  : undefined
              }
              onClick={() => onShow(host)}
              className="flex min-w-0 flex-1 items-center gap-2 rounded px-2 py-1 text-left pointer-coarse:py-2"
            >
              <StatusDot
                kind="step"
                status={NODE_RUN_STATUS[run.status]}
                label={label && ts(label)}
              />
              <span className="truncate font-mono">{host}</span>
            </button>
            {!isOpen && open.length < MAX_OPEN_HOSTS && (
              <IconButton
                icon={Plus}
                size="sm"
                label={ts('Compare {name}', { name: host })}
                onClick={() => onCompare(host)}
              />
            )}
          </li>
        );
      })}
    </ul>
  );
}
