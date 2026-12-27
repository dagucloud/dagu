// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React, {
  createContext,
  useContext,
  useState,
  useCallback,
  useEffect,
  useRef,
} from 'react';
import { useUnsavedChanges } from './UnsavedChangesContext';

export interface WikiPageTab {
  id: string;
  wikiPagePath: string;
  title: string;
}

interface WikiPageTabContextType {
  tabs: WikiPageTab[];
  activeTabId: string | null;
  openWikiPage: (wikiPagePath: string, title: string) => void;
  closeTab: (tabId: string) => void;
  closeAllTabs: () => void;
  closeOtherTabs: (keepTabId: string) => void;
  setActiveTab: (tabId: string) => void;
  getActiveWikiPagePath: () => string | null;
  updateTab: (
    tabId: string,
    updates: Partial<Pick<WikiPageTab, 'wikiPagePath' | 'title'>>
  ) => void;

  // Draft content persistence
  drafts: ReadonlyMap<string, string>;
  setDraft: (tabId: string, content: string) => void;
  clearDraft: (tabId: string) => void;
  getDraft: (tabId: string) => string | undefined;

  // Per-tab unsaved tracking
  unsavedTabIds: ReadonlySet<string>;
  markTabUnsaved: (tabId: string) => void;
  markTabSaved: (tabId: string) => void;
  isTabUnsaved: (tabId: string) => boolean;
}

const STORAGE_KEY = 'dagu_wiki_tabs';
const LEGACY_STORAGE_KEY = 'dagu_doc_tabs';

const WikiPageTabContext = createContext<WikiPageTabContextType | null>(null);

export function useWikiPageTabContext() {
  const context = useContext(WikiPageTabContext);
  if (!context) {
    throw new Error(
      'useWikiPageTabContext must be used within a WikiPageTabProvider'
    );
  }
  return context;
}

type StoredWikiPageTab = Omit<WikiPageTab, 'wikiPagePath'> & {
  wikiPagePath?: string;
  docPath?: string;
  // The workspace v2 opened the page in; null for a page of no workspace.
  workspace?: string | null;
};

/** Tabs that earlier releases stored for this wiki. */
interface PreviousWikiTabStorage {
  /**
   * Keys under which a release with namespaces as an option kept these
   * same tabs, read in order before the keys of v2's selections.
   */
  namespaceKeys?: string[];
  /** The keys of v2's workspace selections that showed this wiki's pages. */
  keys: string[];
  /** Workspace whose tabs belong here; null keeps the tabs of no workspace. */
  workspace: string | null;
}

interface StoredTabState {
  tabs: StoredWikiPageTab[];
  activeTabId: string | null;
  drafts?: [string, string][];
  unsavedTabIds?: string[];
}

interface WikiPageTabState {
  tabs: WikiPageTab[];
  activeTabId: string | null;
  drafts: Map<string, string>;
  unsavedTabIds: Set<string>;
}

function generateTabId(): string {
  return `wiki-${Date.now()}-${Math.random().toString(36).substring(2, 11)}`;
}

function legacyStorageKey(storageKey: string): string | null {
  if (storageKey === STORAGE_KEY) return LEGACY_STORAGE_KEY;
  if (storageKey.startsWith(`${STORAGE_KEY}:`)) {
    return `${LEGACY_STORAGE_KEY}:${storageKey.slice(STORAGE_KEY.length + 1)}`;
  }
  return null;
}

function readStoredTabState(
  storageKey: string,
  previous?: PreviousWikiTabStorage
): StoredTabState | null {
  try {
    const legacyKey = legacyStorageKey(storageKey);
    const current = localStorage.getItem(storageKey);
    const own =
      current ??
      [legacyKey, ...(previous?.namespaceKeys ?? [])]
        .map((key) => (key ? localStorage.getItem(key) : null))
        .find((stored) => stored !== null) ??
      null;
    const normalized = own
      ? normalizeTabState(JSON.parse(own) as StoredTabState)
      : previous
        ? readPreviousTabState(previous)
        : null;
    if (!normalized) return null;
    if (current === null) {
      localStorage.setItem(storageKey, JSON.stringify(normalized));
    }
    return normalized;
  } catch {
    // Ignore parse errors
  }
  return null;
}

function normalizeTabState(parsed: StoredTabState): StoredTabState {
  return {
    ...parsed,
    tabs: (parsed.tabs ?? [])
      .map(({ docPath, ...tab }) => ({
        ...tab,
        wikiPagePath: tab.wikiPagePath ?? docPath ?? '',
      }))
      .filter((tab) => tab.wikiPagePath !== ''),
  };
}

// readPreviousTabState merges the tabs that v2 opened in previous.workspace
// under each of previous.keys, or returns null when v2 stored none.
function readPreviousTabState(
  previous: PreviousWikiTabStorage
): StoredTabState | null {
  const states = previous.keys
    .map((key) => localStorage.getItem(key))
    .filter((stored): stored is string => stored !== null)
    .map((stored) =>
      keepWorkspaceTabs(
        normalizeTabState(JSON.parse(stored) as StoredTabState),
        previous.workspace
      )
    );
  if (states.length === 0) return null;
  return {
    tabs: states.flatMap((state) => state.tabs),
    activeTabId: states.find((state) => state.activeTabId)?.activeTabId ?? null,
    drafts: states.flatMap((state) => state.drafts ?? []),
    unsavedTabIds: states.flatMap((state) => state.unsavedTabIds ?? []),
  };
}

// keepWorkspaceTabs keeps the tabs of state that v2 opened in workspace,
// with their drafts and unsaved marks. A tab of another workspace names a
// page that has moved to that workspace's namespace.
function keepWorkspaceTabs(
  state: StoredTabState,
  workspace: string | null
): StoredTabState {
  const tabs = state.tabs
    .filter((tab) => (tab.workspace ?? null) === workspace)
    .map((tab) => ({ ...tab, workspace: undefined }));
  const ids = new Set(tabs.map((tab) => tab.id));
  return {
    tabs,
    activeTabId:
      state.activeTabId && ids.has(state.activeTabId)
        ? state.activeTabId
        : null,
    drafts: state.drafts?.filter(([key]) => ids.has(draftTabIdFromKey(key))),
    unsavedTabIds: state.unsavedTabIds?.filter((id) => ids.has(id)),
  };
}

function writeStoredTabState(storageKey: string, state: StoredTabState): void {
  try {
    localStorage.setItem(storageKey, JSON.stringify(state));
  } catch {
    // Ignore persistence errors (quota/private mode)
  }
}

function restoreWikiPageTabState(
  storageKey: string,
  previous?: PreviousWikiTabStorage
): WikiPageTabState {
  const stored = readStoredTabState(storageKey, previous);
  const tabs = (stored?.tabs ?? []) as WikiPageTab[];
  const activeTabId =
    stored?.activeTabId && tabs.some((tab) => tab.id === stored.activeTabId)
      ? stored.activeTabId
      : null;
  return {
    tabs,
    activeTabId,
    drafts: new Map(stored?.drafts ?? []),
    unsavedTabIds: new Set(stored?.unsavedTabIds ?? []),
  };
}

function storeWikiPageTabState(
  storageKey: string,
  state: WikiPageTabState
): void {
  writeStoredTabState(storageKey, {
    tabs: state.tabs,
    activeTabId: state.activeTabId,
    drafts: Array.from(state.drafts.entries()),
    unsavedTabIds: Array.from(state.unsavedTabIds),
  });
}

function draftTabIdFromKey(key: string): string {
  try {
    const parsed = JSON.parse(key) as { tabId?: unknown };
    return typeof parsed.tabId === 'string' ? parsed.tabId : key;
  } catch {
    return key;
  }
}

function draftKeyMatchesTabId(key: string, tabId: string): boolean {
  return draftTabIdFromKey(key) === tabId;
}

export function WikiPageTabProvider({
  children,
  storageKey = STORAGE_KEY,
  previous,
}: {
  children: React.ReactNode;
  storageKey?: string;
  /** Where earlier releases stored these tabs; read while storageKey holds none. */
  previous?: PreviousWikiTabStorage;
}) {
  const { setHasUnsavedChanges } = useUnsavedChanges();
  const [state, setState] = useState<WikiPageTabState>(() =>
    restoreWikiPageTabState(storageKey, previous)
  );
  const stateRef = useRef(state);
  stateRef.current = state;

  const commitState = useCallback(
    (nextState: WikiPageTabState) => {
      stateRef.current = nextState;
      setState(nextState);
      storeWikiPageTabState(storageKey, nextState);
    },
    [storageKey]
  );

  useEffect(() => {
    setHasUnsavedChanges(state.unsavedTabIds.size > 0);
    return () => {
      setHasUnsavedChanges(false);
    };
  }, [state.unsavedTabIds, setHasUnsavedChanges]);

  const openWikiPage = useCallback(
    (wikiPagePath: string, title: string) => {
      const current = stateRef.current;
      const existingTab = current.tabs.find(
        (t) => t.wikiPagePath === wikiPagePath
      );
      if (existingTab) {
        commitState({ ...current, activeTabId: existingTab.id });
        return;
      }

      const newTab: WikiPageTab = {
        id: generateTabId(),
        wikiPagePath,
        title,
      };
      commitState({
        ...current,
        tabs: [...current.tabs, newTab],
        activeTabId: newTab.id,
      });
    },
    [commitState]
  );

  const closeTab = useCallback(
    (tabId: string) => {
      const current = stateRef.current;
      const nextTabs = current.tabs.filter((tab) => tab.id !== tabId);
      let nextActiveTabId = current.activeTabId;
      if (current.activeTabId === tabId) {
        const closedIndex = current.tabs.findIndex((tab) => tab.id === tabId);
        const nextActiveIndex = Math.min(closedIndex, nextTabs.length - 1);
        nextActiveTabId = nextTabs[nextActiveIndex]?.id ?? null;
      } else if (nextTabs.length === 0) {
        nextActiveTabId = null;
      }

      const nextDrafts = new Map(current.drafts);
      for (const key of nextDrafts.keys()) {
        if (draftKeyMatchesTabId(key, tabId)) {
          nextDrafts.delete(key);
        }
      }
      const nextUnsavedTabIds = new Set(current.unsavedTabIds);
      nextUnsavedTabIds.delete(tabId);
      commitState({
        tabs: nextTabs,
        activeTabId: nextActiveTabId,
        drafts: nextDrafts,
        unsavedTabIds: nextUnsavedTabIds,
      });
    },
    [commitState]
  );

  const closeAllTabs = useCallback(() => {
    commitState({
      tabs: [],
      activeTabId: null,
      drafts: new Map(),
      unsavedTabIds: new Set(),
    });
  }, [commitState]);

  const closeOtherTabs = useCallback(
    (keepTabId: string) => {
      const current = stateRef.current;
      const nextTabs = current.tabs.filter((tab) => tab.id === keepTabId);
      const nextDrafts = new Map<string, string>();
      for (const [key, value] of current.drafts) {
        if (draftKeyMatchesTabId(key, keepTabId)) {
          nextDrafts.set(key, value);
        }
      }
      const nextUnsavedTabIds = new Set<string>();
      if (current.unsavedTabIds.has(keepTabId)) {
        nextUnsavedTabIds.add(keepTabId);
      }
      commitState({
        tabs: nextTabs,
        activeTabId: keepTabId,
        drafts: nextDrafts,
        unsavedTabIds: nextUnsavedTabIds,
      });
    },
    [commitState]
  );

  const setActiveTab = useCallback(
    (tabId: string) => {
      commitState({ ...stateRef.current, activeTabId: tabId });
    },
    [commitState]
  );

  const getActiveWikiPagePath = useCallback(() => {
    const current = stateRef.current;
    if (!current.activeTabId) return null;
    const activeTab = current.tabs.find(
      (tab) => tab.id === current.activeTabId
    );
    return activeTab?.wikiPagePath || null;
  }, []);

  const updateTab = useCallback(
    (
      tabId: string,
      updates: Partial<Pick<WikiPageTab, 'wikiPagePath' | 'title'>>
    ) => {
      const current = stateRef.current;
      const nextTabs = current.tabs.map((tab) =>
        tab.id === tabId ? { ...tab, ...updates } : tab
      );
      commitState({ ...current, tabs: nextTabs });
    },
    [commitState]
  );

  const setDraft = useCallback(
    (draftKey: string, content: string) => {
      const current = stateRef.current;
      const matchingTab = current.tabs.find((tab) =>
        draftKeyMatchesTabId(draftKey, tab.id)
      );
      if (!matchingTab) return;

      const nextDrafts = new Map(current.drafts);
      nextDrafts.set(draftKey, content);
      let nextUnsavedTabIds = current.unsavedTabIds;
      if (!nextUnsavedTabIds.has(matchingTab.id)) {
        nextUnsavedTabIds = new Set(nextUnsavedTabIds);
        nextUnsavedTabIds.add(matchingTab.id);
      }
      commitState({
        ...current,
        drafts: nextDrafts,
        unsavedTabIds: nextUnsavedTabIds,
      });
    },
    [commitState]
  );

  const clearDraft = useCallback(
    (draftKey: string) => {
      const current = stateRef.current;
      const tabId = draftTabIdFromKey(draftKey);
      const nextDrafts = new Map(current.drafts);
      for (const key of nextDrafts.keys()) {
        if (draftKeyMatchesTabId(key, tabId)) {
          nextDrafts.delete(key);
        }
      }
      commitState({ ...current, drafts: nextDrafts });
    },
    [commitState]
  );

  const getDraft = useCallback((draftKey: string) => {
    const drafts = stateRef.current.drafts;
    const exactDraft = drafts.get(draftKey);
    if (exactDraft !== undefined) return exactDraft;

    const tabId = draftTabIdFromKey(draftKey);
    const directDraft = drafts.get(tabId);
    if (directDraft !== undefined) return directDraft;

    for (const [key, draft] of drafts) {
      if (draftKeyMatchesTabId(key, tabId)) return draft;
    }
    return undefined;
  }, []);

  const markTabUnsaved = useCallback(
    (tabId: string) => {
      const current = stateRef.current;
      if (current.unsavedTabIds.has(tabId)) return;
      const nextUnsavedTabIds = new Set(current.unsavedTabIds);
      nextUnsavedTabIds.add(tabId);
      commitState({ ...current, unsavedTabIds: nextUnsavedTabIds });
    },
    [commitState]
  );

  const markTabSaved = useCallback(
    (tabId: string) => {
      const current = stateRef.current;
      if (!current.unsavedTabIds.has(tabId)) return;
      const nextUnsavedTabIds = new Set(current.unsavedTabIds);
      nextUnsavedTabIds.delete(tabId);
      commitState({ ...current, unsavedTabIds: nextUnsavedTabIds });
    },
    [commitState]
  );

  const isTabUnsaved = useCallback((tabId: string) => {
    return stateRef.current.unsavedTabIds.has(tabId);
  }, []);

  const value: WikiPageTabContextType = {
    tabs: state.tabs,
    activeTabId: state.activeTabId,
    openWikiPage,
    closeTab,
    closeAllTabs,
    closeOtherTabs,
    setActiveTab,
    getActiveWikiPagePath,
    updateTab,
    drafts: state.drafts,
    setDraft,
    clearDraft,
    getDraft,
    unsavedTabIds: state.unsavedTabIds,
    markTabUnsaved,
    markTabSaved,
    isTabUnsaved,
  };

  return (
    <WikiPageTabContext.Provider value={value}>
      {children}
    </WikiPageTabContext.Provider>
  );
}
