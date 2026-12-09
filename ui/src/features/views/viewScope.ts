// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ViewWorkspaceScope } from '@/api/v1/schema';

export type ViewScope = {
  workspace: string;
  workspaceScope: ViewWorkspaceScope;
};

/** The scope of the views that pages list and save. */
export const VIEW_SCOPE: ViewScope = {
  workspace: '',
  workspaceScope: ViewWorkspaceScope.all,
};

/**
 * Returns the default view. A default saved with VIEW_SCOPE comes before
 * one saved with a workspace scope of an older version.
 */
export function findDefaultView<
  T extends {
    isDefault?: boolean;
    workspace?: string;
    workspaceScope?: ViewWorkspaceScope;
  },
>(views: T[]): T | undefined {
  const defaults = views.filter((view) => view.isDefault);
  return (
    defaults.find(
      (view) =>
        (view.workspaceScope ||
          (view.workspace
            ? ViewWorkspaceScope.workspace
            : ViewWorkspaceScope.all)) === VIEW_SCOPE.workspaceScope
    ) ?? defaults[0]
  );
}
