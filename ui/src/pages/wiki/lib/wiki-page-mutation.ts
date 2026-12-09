// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

type OpenWikiPageTab = {
  id: string;
  wikiPagePath: string;
};

type ResolveMoveInput = {
  dragId: string;
  parentId: string | null;
};

export function wikiPageMutationHasUnsavedTabs(
  tabs: readonly OpenWikiPageTab[],
  unsavedTabIds: ReadonlySet<string>,
  targetPath: string
): boolean {
  return tabs.some(
    (tab) =>
      (tab.wikiPagePath === targetPath ||
        tab.wikiPagePath.startsWith(`${targetPath}/`)) &&
      unsavedTabIds.has(tab.id)
  );
}

export function resolveWikiTreeMove({ dragId, parentId }: ResolveMoveInput): {
  oldPath: string;
  newPath: string;
} | null {
  if (parentId && (parentId === dragId || parentId.startsWith(`${dragId}/`))) {
    return null;
  }

  const nodeName = dragId.split('/').pop() || dragId;
  const newPath = parentId ? `${parentId}/${nodeName}` : nodeName;
  if (newPath === dragId) {
    return null;
  }

  return {
    oldPath: dragId,
    newPath,
  };
}
