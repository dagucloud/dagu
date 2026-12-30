// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SlidersHorizontal } from 'lucide-react';
import React from 'react';
import { Button } from '@/components/ui/button';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { CacheDialog } from './CacheDialog';
import { WORKER_HOST_READ } from './hosts';
import { sandboxesQuery } from './paths';
import { type HostLimit, type HostSettings, inDays, inGiB } from './settings';
import { SettingsDialog } from './SettingsDialog';

type Translate = ReturnType<typeof useI18n>['ts'];

/**
 * Reads the settings of the sandboxes of host on remoteNode, the ID of the
 * host of a worker or empty for the server's, while read is true. They have
 * no reads of their own: they are read again each time sandboxes, the list
 * of the sandboxes of the host, changes, as after a stop or while a sandbox
 * stops, and the caller reads them again when a person refreshes the page.
 */
export function useHostSettings(
  remoteNode: string,
  host: string,
  read: boolean,
  sandboxes: unknown
) {
  const settings = useQuery(
    '/sandboxes/settings',
    read ? { params: { query: sandboxesQuery(remoteNode, host) } } : null,
    host ? WORKER_HOST_READ : undefined
  );
  const { mutate } = settings;
  const seen = React.useRef(sandboxes);
  React.useEffect(() => {
    if (sandboxes === seen.current) return;
    // The first list comes with the first read of the settings.
    const first = seen.current === undefined;
    seen.current = sandboxes;
    if (!first) void mutate();
  }, [sandboxes, mutate]);
  return settings;
}

/**
 * One quiet line with what the sandboxes of a host use of each limit, and
 * what becomes of unused ones. For an admin, the disk opens the dialog of
 * what takes it, and a button the dialog of the settings. host is the ID
 * of the host of a worker, or empty for the server's, and hostName names it
 * where the page shows more than one host. onSaved gets the settings that a
 * save gave, and onStale asks for a read of the settings, which can have
 * changed on the host: when the disk opens, after a deletion there, and
 * after a save whose answer the worker lost.
 */
export function HostSettingsLine({
  remoteNode,
  host,
  hostName,
  settings,
  error,
  onSaved,
  onStale,
}: {
  remoteNode: string;
  host: string;
  hostName?: string;
  settings: HostSettings | undefined;
  error: unknown;
  onSaved: (settings: HostSettings) => void;
  onStale: () => void;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const [editing, setEditing] = React.useState(false);
  const [viewingDisk, setViewingDisk] = React.useState(false);
  if (!settings) {
    return error ? (
      <span className="text-xs font-normal text-destructive">
        {ts("Couldn't read the settings of the host: {reason}", {
          reason: getQueryErrorMessage(
            error,
            ts('The server did not respond.')
          ),
        })}
      </span>
    ) : null;
  }
  const keep = settings.keepUnused.value;
  // Keyed apart from their texts, so that the button of the disk stays the
  // same element, which gets the focus back, while its figure changes.
  const items = [
    {
      key: 'memory',
      text: usage(ts, ts('Memory'), settings.maxMemory, 'GiB'),
    },
    { key: 'cpus', text: usage(ts, ts('CPUs'), settings.maxCpus, '') },
    {
      key: 'disk',
      text: usage(ts, ts('Disk'), settings.maxDisk, 'GiB'),
      isDisk: true,
    },
    { key: 'keep', text: keepText(ts, keep) },
  ];
  return (
    <span className="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs font-normal text-muted-foreground">
      {items.map(({ key, text, isDisk }, i) => (
        <React.Fragment key={key}>
          {i > 0 && <span aria-hidden="true">·</span>}
          {isAdmin && isDisk ? (
            <button
              type="button"
              className="whitespace-nowrap rounded-sm tabular-nums underline decoration-dashed underline-offset-[3px] hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              aria-label={
                hostName
                  ? ts('{usage} on the host {host}: show what uses it', {
                      usage: text,
                      host: hostName,
                    })
                  : ts('{usage}: show what uses it', { usage: text })
              }
              onClick={() => {
                setViewingDisk(true);
                onStale();
              }}
            >
              {text}
            </button>
          ) : (
            <span className="whitespace-nowrap tabular-nums">{text}</span>
          )}
        </React.Fragment>
      ))}
      {isAdmin && (
        <Button
          size="xs"
          variant="ghost"
          className="h-6"
          aria-label={
            hostName
              ? ts('Sandbox settings of {host}', { host: hostName })
              : undefined
          }
          onClick={() => setEditing(true)}
        >
          <SlidersHorizontal className="size-3.5" aria-hidden="true" />
          {ts('Settings')}
        </Button>
      )}
      {editing && (
        <SettingsDialog
          remoteNode={remoteNode}
          host={host}
          hostName={hostName}
          settings={settings}
          onClose={() => setEditing(false)}
          onSaved={(saved) => {
            setEditing(false);
            onSaved(saved);
          }}
          onUnknown={onStale}
        />
      )}
      {viewingDisk && (
        <CacheDialog
          remoteNode={remoteNode}
          host={host}
          hostName={hostName}
          used={settings.maxDisk.used}
          onClose={() => setViewingDisk(false)}
          onStale={onStale}
        />
      )}
    </span>
  );
}

/** What becomes of an unused sandbox, kept for keep seconds or for ever. */
function keepText(ts: Translate, keep: number | undefined): string {
  if (keep === undefined) return ts('Unused sandboxes kept until deleted');
  const days = inDays(keep);
  return days === '1'
    ? ts('Unused sandboxes deleted after 1 day')
    : ts('Unused sandboxes deleted after {count} days', { count: days });
}

/**
 * What the sandboxes use of limit, such as Memory 8 of 16 GiB, or CPUs 4,
 * no limit. unit, set for a limit in bytes, follows the numbers in GiB.
 */
function usage(
  ts: Translate,
  name: string,
  limit: HostLimit,
  unit: string
): string {
  const amount = (value: number) =>
    unit ? `${inGiB(value)} ${unit}` : String(value);
  if (limit.value === undefined) {
    return ts('{name} {used}, no limit', { name, used: amount(limit.used) });
  }
  return ts('{name} {used} of {limit}', {
    name,
    used: unit ? inGiB(limit.used) : String(limit.used),
    limit: amount(limit.value),
  });
}
