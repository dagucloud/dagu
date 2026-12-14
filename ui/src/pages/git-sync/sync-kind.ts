// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SyncItemKind } from '@/api/v1/schema';

export type SyncKind =
  | 'dag'
  | 'calendar'
  | 'a2a-publishing'
  | 'doc'
  | 'doc-asset'
  | 'skill'
  | 'file';

export const syncKindFilters: SyncKind[] = [
  'dag',
  'calendar',
  'a2a-publishing',
  'doc',
  'doc-asset',
  'skill',
  'file',
];

export const syncKindLabels: Record<
  SyncKind,
  {
    singular: string;
    plural: string;
    selectionSingular: string;
    selectionPlural: string;
    badge: string;
  }
> = {
  dag: {
    singular: 'DAG',
    plural: 'DAGs',
    selectionSingular: 'DAG',
    selectionPlural: 'DAGs',
    badge: 'dag',
  },
  calendar: {
    singular: 'calendar',
    plural: 'Calendars',
    selectionSingular: 'calendar',
    selectionPlural: 'calendars',
    badge: 'calendar',
  },
  'a2a-publishing': {
    singular: 'A2A publishing file',
    plural: 'A2A publishing files',
    selectionSingular: 'A2A publishing file',
    selectionPlural: 'A2A publishing files',
    badge: 'a2a',
  },
  doc: {
    singular: 'Wiki page',
    plural: 'Wiki pages',
    selectionSingular: 'Wiki page',
    selectionPlural: 'Wiki pages',
    badge: 'wiki',
  },
  'doc-asset': {
    singular: 'attachment',
    plural: 'Attachments',
    selectionSingular: 'attachment',
    selectionPlural: 'attachments',
    badge: 'file',
  },
  skill: {
    singular: 'skill file',
    plural: 'Skills',
    selectionSingular: 'skill file',
    selectionPlural: 'skill files',
    badge: 'skill',
  },
  file: {
    singular: 'supporting file',
    plural: 'Supporting files',
    selectionSingular: 'supporting file',
    selectionPlural: 'supporting files',
    badge: 'file',
  },
};

export const syncKindBadgeClass: Partial<Record<SyncKind, string>> = {
  calendar: 'bg-muted text-foreground',
  'a2a-publishing': 'bg-muted text-foreground',
  doc: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400',
  'doc-asset': 'bg-sky-500/10 text-sky-600 dark:text-sky-400',
  skill: 'bg-amber-500/10 text-amber-600 dark:text-amber-400',
  file: 'bg-violet-500/10 text-violet-600 dark:text-violet-400',
};

export function createSyncKindCounts(): Record<SyncKind, number> {
  return {
    dag: 0,
    calendar: 0,
    'a2a-publishing': 0,
    doc: 0,
    'doc-asset': 0,
    skill: 0,
    file: 0,
  };
}

export function parseSyncKind(value: string | null): SyncKind {
  if (value && syncKindFilters.includes(value as SyncKind)) {
    return value as SyncKind;
  }
  return 'dag';
}

export function normalizeSyncItemKind(kind: SyncItemKind): SyncKind {
  switch (kind) {
    case SyncItemKind.calendar:
      return 'calendar';
    case SyncItemKind.a2a_publishing:
      return 'a2a-publishing';
    case SyncItemKind.doc:
      return 'doc';
    case SyncItemKind.doc_asset:
      return 'doc-asset';
    case SyncItemKind.skill:
      return 'skill';
    case SyncItemKind.file:
      return 'file';
    default:
      return 'dag';
  }
}
