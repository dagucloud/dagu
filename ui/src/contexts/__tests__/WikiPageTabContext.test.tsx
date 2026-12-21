// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, cleanup, renderHook } from '@testing-library/react';
import React from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import {
  WikiPageTabProvider,
  useWikiPageTabContext,
} from '../WikiPageTabContext';

function wrapperFor(storageKey: string) {
  return ({ children }: { children: React.ReactNode }) => (
    <WikiPageTabProvider storageKey={storageKey}>
      {children}
    </WikiPageTabProvider>
  );
}

describe('WikiPageTabProvider', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    cleanup();
    localStorage.clear();
  });

  it('ignores drafts saved after their tab closes', () => {
    const storageKey = 'dagu_wiki_tabs:test';
    const { result } = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor(storageKey),
    });

    act(() => {
      result.current.openWikiPage('runbook.md', 'Runbook');
    });

    const tabId = result.current.tabs[0]?.id;
    expect(tabId).toBeDefined();

    const draftKey = JSON.stringify({
      remoteNode: 'local',
      tabId,
    });

    act(() => {
      result.current.setDraft(draftKey, 'unsaved content');
    });
    expect(result.current.drafts.get(draftKey)).toBe('unsaved content');
    expect(JSON.parse(localStorage.getItem(storageKey) ?? '{}').drafts).toEqual(
      [[draftKey, 'unsaved content']]
    );

    act(() => {
      result.current.closeTab(tabId!);
      result.current.setDraft(draftKey, 'discarded content');
    });

    expect(result.current.tabs).toHaveLength(0);
    expect(result.current.drafts.size).toBe(0);
    expect(JSON.parse(localStorage.getItem(storageKey) ?? '{}').drafts).toEqual(
      []
    );
  });

  it('keeps scoped tab state isolated from legacy storage', () => {
    localStorage.setItem(
      'dagu_doc_tabs',
      JSON.stringify({
        tabs: [{ id: 'legacy', wikiPagePath: 'secret', title: 'Secret' }],
        activeTabId: 'legacy',
        drafts: [['legacy', 'legacy draft']],
        unsavedTabIds: ['legacy'],
      })
    );

    const { result } = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor('dagu_wiki_tabs:user-a'),
    });

    expect(result.current.tabs).toHaveLength(0);
    expect(result.current.drafts.size).toBe(0);
  });

  it('copies scoped legacy tabs into canonical storage without deleting them', () => {
    const legacyKey = 'dagu_doc_tabs:user-a';
    const storageKey = 'dagu_wiki_tabs:user-a';
    const legacyState = JSON.stringify({
      tabs: [{ id: 'legacy', docPath: 'runbooks/deploy', title: 'Deploy' }],
      activeTabId: 'legacy',
      drafts: [['legacy', 'legacy draft']],
      unsavedTabIds: ['legacy'],
    });
    localStorage.setItem(legacyKey, legacyState);

    const { result } = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor(storageKey),
    });

    expect(result.current.tabs).toEqual([
      expect.objectContaining({
        id: 'legacy',
        wikiPagePath: 'runbooks/deploy',
        title: 'Deploy',
      }),
    ]);
    expect(result.current.activeTabId).toBe('legacy');
    expect(localStorage.getItem(storageKey)).not.toBeNull();
    expect(localStorage.getItem(legacyKey)).toBe(legacyState);
  });

  // Tabs and drafts saved under v2 workspace selections survive the
  // upgrade to the namespace key. Each tab goes to the namespace made from the
  // workspace it names, whichever selection stored it.
  it('restores tabs and drafts of its workspace from the previous storage keys', () => {
    const allKey = 'dagu_wiki_tabs:v2-all';
    const opsKey = 'dagu_wiki_tabs:v2-ops';
    localStorage.setItem(
      allKey,
      JSON.stringify({
        tabs: [
          { id: 'root', wikiPagePath: 'runbooks/deploy', title: 'Deploy' },
          {
            id: 'ops-all',
            wikiPagePath: 'runbooks/deploy',
            title: 'Deploy',
            workspace: 'ops',
          },
        ],
        activeTabId: 'ops-all',
        drafts: [
          ['root', 'root draft'],
          ['ops-all', 'ops draft'],
        ],
        unsavedTabIds: ['root', 'ops-all'],
      })
    );
    localStorage.setItem(
      opsKey,
      JSON.stringify({
        tabs: [
          {
            id: 'ops-own',
            wikiPagePath: 'oncall',
            title: 'Oncall',
            workspace: 'ops',
          },
        ],
        activeTabId: 'ops-own',
      })
    );
    const restore = (storageKey: string, workspace: string | null) =>
      renderHook(() => useWikiPageTabContext(), {
        wrapper: ({ children }: { children: React.ReactNode }) => (
          <WikiPageTabProvider
            storageKey={storageKey}
            previous={{ keys: [opsKey, allKey], workspace }}
          >
            {children}
          </WikiPageTabProvider>
        ),
      }).result;

    const root = restore('dagu_wiki_tabs:v3-default', null);
    expect(root.current.tabs.map((tab) => tab.id)).toEqual(['root']);
    expect(root.current.activeTabId).toBeNull();
    expect(root.current.getDraft('root')).toBe('root draft');
    expect(root.current.isTabUnsaved('ops-all')).toBe(false);
    expect(localStorage.getItem('dagu_wiki_tabs:v3-default')).not.toBeNull();

    const ops = restore('dagu_wiki_tabs:v3-ops', 'ops');
    expect(ops.current.tabs.map((tab) => tab.id)).toEqual([
      'ops-own',
      'ops-all',
    ]);
    expect(ops.current.activeTabId).toBe('ops-own');
    expect(ops.current.getDraft('ops-all')).toBe('ops draft');
    expect(ops.current.isTabUnsaved('ops-all')).toBe(true);
  });

  // A release with namespaces as an option kept a namespace's tabs under a
  // key that names it project; its unsaved drafts open under the new key.
  it('restores tabs and drafts kept under a previous namespace key', () => {
    const previousKey = 'dagu_wiki_tabs:{"project":"ops"}';
    const storageKey = 'dagu_wiki_tabs:{"namespace":"ops"}';
    localStorage.setItem(
      previousKey,
      JSON.stringify({
        tabs: [
          { id: 'ops-tab', wikiPagePath: 'runbooks/deploy', title: 'Deploy' },
        ],
        activeTabId: 'ops-tab',
        drafts: [['ops-tab', 'unsaved draft']],
        unsavedTabIds: ['ops-tab'],
      })
    );

    const { result } = renderHook(() => useWikiPageTabContext(), {
      wrapper: ({ children }: { children: React.ReactNode }) => (
        <WikiPageTabProvider
          storageKey={storageKey}
          previous={{
            namespaceKeys: ['dagu_wiki_tabs:missing', previousKey],
            keys: [],
            workspace: 'ops',
          }}
        >
          {children}
        </WikiPageTabProvider>
      ),
    });

    expect(result.current.activeTabId).toBe('ops-tab');
    expect(result.current.drafts.get('ops-tab')).toBe('unsaved draft');
    expect(localStorage.getItem(storageKey)).not.toBeNull();
  });

  it('does not restore another user storage scope', () => {
    const userAKey = 'dagu_wiki_tabs:{"userId":"user-a"}';
    const userBKey = 'dagu_wiki_tabs:{"userId":"user-b"}';
    const userA = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor(userAKey),
    });

    act(() => {
      userA.result.current.openWikiPage('runbook', 'Runbook');
    });
    const tabId = userA.result.current.tabs[0]!.id;
    act(() => {
      userA.result.current.setDraft(tabId, 'user A draft');
      userA.result.current.markTabUnsaved(tabId);
    });
    userA.unmount();

    const userB = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor(userBKey),
    });
    expect(userB.result.current.tabs).toHaveLength(0);
    expect(userB.result.current.drafts.size).toBe(0);
    userB.unmount();

    const restoredUserA = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor(userAKey),
    });
    expect(restoredUserA.result.current.tabs).toHaveLength(1);
    expect(restoredUserA.result.current.getDraft(tabId)).toBe('user A draft');
  });

  it('reads and clears a direct-key draft through its scoped key', () => {
    const storageKey = 'dagu_wiki_tabs:user-a';
    const { result } = renderHook(() => useWikiPageTabContext(), {
      wrapper: wrapperFor(storageKey),
    });

    act(() => {
      result.current.openWikiPage('runbook', 'Runbook');
    });
    const tabId = result.current.tabs[0]!.id;
    const scopedKey = JSON.stringify({
      tabId,
      remoteNode: 'local',
    });

    act(() => {
      result.current.setDraft(tabId, 'direct draft');
    });
    expect(result.current.getDraft(scopedKey)).toBe('direct draft');

    act(() => {
      result.current.clearDraft(scopedKey);
    });
    expect(result.current.getDraft(tabId)).toBeUndefined();
    expect(result.current.getDraft(scopedKey)).toBeUndefined();
  });
});
