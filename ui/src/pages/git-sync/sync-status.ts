// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SyncStatus, type components } from '@/api/v1/schema';

type SyncItem = components['schemas']['SyncItem'];

/** How often the page reads the sync status, and the file it shows. */
export const STATUS_POLL_MS = 30_000;

/** The order of the status sections: what needs a decision comes first. */
export const STATUS_ORDER: SyncStatus[] = [
  SyncStatus.conflict,
  SyncStatus.modified,
  SyncStatus.untracked,
  SyncStatus.missing,
  SyncStatus.synced,
];

/** How the page names and colours each status. */
export const statusMeta: Record<
  SyncStatus,
  {
    /** The name of one item's status. */
    label: string;
    /** The name of the section of the items in it. */
    section: string;
    /** What the status means, in a few words. */
    hint: string;
    /** The colour of its dot. */
    dot: string;
    /** The colours of its tag. */
    tag: string;
  }
> = {
  [SyncStatus.conflict]: {
    label: 'Conflict',
    section: 'Conflicts',
    hint: 'Changed here and in the repository',
    dot: 'bg-[var(--status-error)]',
    tag: 'bg-[var(--status-error)]/10 text-[var(--status-error)]',
  },
  [SyncStatus.modified]: {
    label: 'Modified',
    section: 'Modified',
    hint: 'Changed here since the last sync',
    dot: 'bg-warning',
    tag: 'bg-warning/10 text-warning',
  },
  [SyncStatus.untracked]: {
    label: 'Untracked',
    section: 'Untracked',
    hint: 'Not in the repository yet',
    dot: 'bg-[var(--status-running)]',
    tag: 'bg-[var(--status-running)]/10 text-[var(--status-running)]',
  },
  [SyncStatus.missing]: {
    label: 'Missing',
    section: 'Missing',
    hint: 'Deleted here, still in the repository',
    dot: 'bg-muted-foreground',
    tag: 'bg-muted text-muted-foreground',
  },
  [SyncStatus.synced]: {
    label: 'Synced',
    section: 'Synced',
    hint: 'Same as the repository',
    dot: 'bg-success',
    tag: 'bg-success/10 text-success',
  },
};

/**
 * Reports whether the item's file was deleted here while the repository
 * changed it. The server keeps such an item missing, as its file is.
 */
export function isDeletionConflict(item: SyncItem): boolean {
  return (
    item.status === SyncStatus.missing &&
    item.previousStatus === SyncStatus.conflict
  );
}

/**
 * The status the page files and handles an item under. A deletion in
 * conflict needs the decision a conflict does, as the status counts say.
 */
export function rowStatus(item: SyncItem): SyncStatus {
  return isDeletionConflict(item) ? SyncStatus.conflict : item.status;
}

/**
 * Reports whether an item of the status can be published. Publishing a
 * missing item deletes its file from the repository.
 */
export function isPublishable(status: SyncStatus): boolean {
  return isTickedByDefault(status) || status === SyncStatus.missing;
}

/**
 * Reports whether the page ticks an item of the status by itself. A
 * deletion waits for a tick, since a disk that is not mounted looks the
 * same.
 */
export function isTickedByDefault(status: SyncStatus): boolean {
  return status === SyncStatus.modified || status === SyncStatus.untracked;
}

/**
 * The time of the last event of an item's status: its last local change,
 * the conflict, the deletion, or the last sync.
 */
export function statusTime(item: SyncItem): string | undefined {
  switch (rowStatus(item)) {
    case SyncStatus.conflict:
      return item.conflictDetectedAt ?? item.modifiedAt;
    case SyncStatus.missing:
      return item.missingAt;
    case SyncStatus.synced:
      return item.lastSyncedAt;
    default:
      return item.modifiedAt;
  }
}
