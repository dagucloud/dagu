// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useState } from 'react';
import { NodeRunStatus } from '@/api/v1/schema';
import type { HostRun } from './nodeRuns';

// Each open host reads its child run and its logs.
export const MAX_OPEN_HOSTS = 4;

/** Statuses of a host with nothing left to look at, or nothing yet. */
const NOTHING_TO_SEE: ReadonlySet<NodeRunStatus> = new Set([
  NodeRunStatus.not_started,
  NodeRunStatus.succeeded,
  NodeRunStatus.disabled,
  NodeRunStatus.removed,
]);

/**
 * The host to show next: the shown one until it succeeded, then the first of
 * the list, which has the failed hosts and then the running ones at its top.
 */
function followedHost(
  hosts: HostRun[],
  shown: string | undefined
): string | undefined {
  const isWorthALook = ({ run }: HostRun) => !NOTHING_TO_SEE.has(run.status);
  if (hosts.some((h) => h.host === shown && isWorthALook(h))) return shown;
  const first = hosts[0];
  return first && (!shown || isWorthALook(first)) ? first.host : shown;
}

/**
 * The hosts whose output shows. It is one host that follows a live run, until
 * the reader picks a host or uses the view (`hold`): from then on nothing but
 * a pick replaces what they read, also when the host leaves the list.
 */
export function useOpenHosts(hosts: HostRun[]) {
  const [open, setOpen] = useState<string[]>([]);
  const [held, setHeld] = useState(false);
  const followed =
    held && open.length > 0 ? open[0] : followedHost(hosts, open[0]);
  if (followed !== open[0]) setOpen(followed ? [followed] : []);

  const hold = useCallback(() => setHeld(true), []);
  const show = useCallback((host: string) => {
    setOpen([host]);
    setHeld(true);
  }, []);
  const compare = useCallback((host: string) => {
    setOpen((current) =>
      current.includes(host) || current.length >= MAX_OPEN_HOSTS
        ? current
        : [...current, host]
    );
    setHeld(true);
  }, []);
  const close = useCallback((host: string) => {
    setOpen((current) => current.filter((h) => h !== host));
    setHeld(true);
  }, []);
  return { open, hold, show, compare, close };
}
