// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SyncItemKind } from '@/api/v1/schema';
import { describe, expect, it } from 'vitest';
import {
  createSyncKindCounts,
  normalizeSyncItemKind,
  parseSyncKind,
  syncKindFilters,
  syncKindLabels,
} from '../sync-kind';

describe('sync-kind', () => {
  it('exposes every kind as a filter with labels and counts', () => {
    expect(syncKindFilters).toEqual([
      'dag',
      'base-config',
      'calendar',
      'a2a-publishing',
      'doc',
      'doc-asset',
      'skill',
      'file',
    ]);
    for (const kind of syncKindFilters) {
      expect(syncKindLabels[kind].plural).toBeTruthy();
      expect(createSyncKindCounts()[kind]).toBe(0);
    }
  });

  it('parses only known kinds from the URL', () => {
    expect(parseSyncKind('doc-asset')).toBe('doc-asset');
    expect(parseSyncKind('doc')).toBe('doc');
    expect(parseSyncKind('bogus')).toBeNull();
    expect(parseSyncKind(null)).toBeNull();
  });

  it('normalizes API kinds including attachments', () => {
    expect(normalizeSyncItemKind(SyncItemKind.dag)).toBe('dag');
    expect(normalizeSyncItemKind(SyncItemKind.base_config)).toBe('base-config');
    expect(normalizeSyncItemKind(SyncItemKind.doc)).toBe('doc');
    expect(normalizeSyncItemKind(SyncItemKind.doc_asset)).toBe('doc-asset');
    expect(normalizeSyncItemKind(SyncItemKind.file)).toBe('file');
    expect(normalizeSyncItemKind(SyncItemKind.skill)).toBe('skill');
    expect(normalizeSyncItemKind(SyncItemKind.calendar)).toBe('calendar');
    expect(normalizeSyncItemKind(SyncItemKind.a2a_publishing)).toBe(
      'a2a-publishing'
    );
  });
});
