// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  BookOpen,
  CalendarDays,
  FileCode2,
  FileCog,
  Library,
  Network,
  Paperclip,
  Share2,
  type LucideIcon,
} from 'lucide-react';
import { SyncItemKind } from '@/api/v1/schema';
import { skillPath } from '@/pages/skills/paths';
import { encodeWikiPagePathForURL } from '@/pages/wiki/lib/wiki-page-path';

export type SyncKind =
  | 'dag'
  | 'base-config'
  | 'calendar'
  | 'a2a-publishing'
  | 'doc'
  | 'doc-asset'
  | 'skill'
  | 'file';

export const syncKindFilters: SyncKind[] = [
  'dag',
  'base-config',
  'calendar',
  'a2a-publishing',
  'doc',
  'doc-asset',
  'skill',
  'file',
];

/** The name of one item of each kind, and of the kind's items. */
export const syncKindLabels: Record<
  SyncKind,
  { singular: string; plural: string }
> = {
  dag: { singular: 'DAG', plural: 'DAGs' },
  // A namespace has one base config at most.
  'base-config': { singular: 'Base config', plural: 'Base config' },
  calendar: { singular: 'Calendar', plural: 'Calendars' },
  'a2a-publishing': {
    singular: 'A2A publishing file',
    plural: 'A2A publishing files',
  },
  doc: { singular: 'Wiki page', plural: 'Wiki pages' },
  'doc-asset': { singular: 'Attachment', plural: 'Attachments' },
  skill: { singular: 'Skill file', plural: 'Skills' },
  file: { singular: 'Supporting file', plural: 'Supporting files' },
};

/** The icon of each kind, as the navigation shows its pages. */
export const syncKindIcons: Record<SyncKind, LucideIcon> = {
  dag: Network,
  'base-config': FileCog,
  calendar: CalendarDays,
  'a2a-publishing': Share2,
  doc: BookOpen,
  'doc-asset': Paperclip,
  skill: Library,
  file: FileCode2,
};

export function createSyncKindCounts(): Record<SyncKind, number> {
  return {
    dag: 0,
    'base-config': 0,
    calendar: 0,
    'a2a-publishing': 0,
    doc: 0,
    'doc-asset': 0,
    skill: 0,
    file: 0,
  };
}

/**
 * The page that edits an item of a kind that has one, and the name of the
 * link to it. A DAG is not named here, since git sync takes every YAML file
 * for one. Supporting files, attachments and A2A publishing files have none.
 * The link to a skill names its namespace, as the Skills page's links do.
 */
export function ownPage(
  kind: SyncKind,
  itemId: string,
  namespace: string
): { to: string; label: string } | null {
  const [folder = '', name = ''] = itemId.split('/');
  switch (kind) {
    case 'doc':
      return {
        to: `/wiki/${encodeWikiPagePathForURL(itemId.slice(folder.length + 1))}`,
        label: 'Open the Wiki page',
      };
    case 'skill':
      return { to: skillPath(name, namespace), label: 'Open the skill' };
    case 'calendar':
      return {
        to: `/calendars/${encodeURIComponent(name)}`,
        label: 'Open the calendar',
      };
    case 'base-config':
      return { to: '/base-config', label: 'Open the base config' };
    default:
      return null;
  }
}

/** The kind that a URL names, or null for every kind. */
export function parseSyncKind(value: string | null): SyncKind | null {
  return value && syncKindFilters.includes(value as SyncKind)
    ? (value as SyncKind)
    : null;
}

export function normalizeSyncItemKind(kind: SyncItemKind): SyncKind {
  switch (kind) {
    case SyncItemKind.base_config:
      return 'base-config';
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
