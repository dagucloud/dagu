// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';

import {
  wikiPageMutationHasUnsavedTabs,
  resolveWikiTreeMove,
} from '../wiki-page-mutation';

describe('page mutation path helpers', () => {
  it('resolves drag-and-drop moves by full page path', () => {
    expect(
      resolveWikiTreeMove({
        dragId: 'ops/docs/deploy',
        parentId: 'ops/archive',
      })
    ).toEqual({
      oldPath: 'ops/docs/deploy',
      newPath: 'ops/archive/deploy',
    });

    expect(
      resolveWikiTreeMove({
        dragId: 'ops/docs/deploy',
        parentId: 'prod/archive',
      })
    ).toEqual({
      oldPath: 'ops/docs/deploy',
      newPath: 'prod/archive/deploy',
    });
  });

  it('rejects directory moves into their own subtree', () => {
    expect(
      resolveWikiTreeMove({
        dragId: 'guides',
        parentId: 'guides/intro',
      })
    ).toBeNull();
    expect(
      resolveWikiTreeMove({
        dragId: 'guides',
        parentId: 'guides',
      })
    ).toBeNull();
  });

  it('resolves root drops', () => {
    expect(
      resolveWikiTreeMove({
        dragId: 'docs/deploy',
        parentId: null,
      })
    ).toEqual({
      oldPath: 'docs/deploy',
      newPath: 'deploy',
    });
  });

  it('detects unsaved tabs affected by file and directory mutations', () => {
    const tabs = [
      { id: 'runbook', wikiPagePath: 'runbook' },
      { id: 'guide-child', wikiPagePath: 'guides/deploy' },
      { id: 'notes', wikiPagePath: 'notes' },
    ];
    const unsaved = new Set(['runbook', 'guide-child']);

    expect(wikiPageMutationHasUnsavedTabs(tabs, unsaved, 'runbook')).toBe(true);
    expect(wikiPageMutationHasUnsavedTabs(tabs, unsaved, 'guides')).toBe(true);
    expect(wikiPageMutationHasUnsavedTabs(tabs, unsaved, 'notes')).toBe(false);
  });
});
