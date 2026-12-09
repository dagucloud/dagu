// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ViewWorkspaceScope } from '@/api/v1/schema';
import {
  sanitizeWorkspaceSelection,
  WorkspaceKind,
  type WorkspaceSelection,
} from '@/lib/workspace';

export type ViewScope = {
  workspace: string;
  workspaceScope: ViewWorkspaceScope;
};

export function viewScopeForSelection(
  selection?: Partial<WorkspaceSelection> | null
): ViewScope {
  const sanitized = sanitizeWorkspaceSelection(selection);
  if (sanitized.kind === WorkspaceKind.workspace) {
    return {
      workspace: sanitized.workspace ?? '',
      workspaceScope: ViewWorkspaceScope.workspace,
    };
  }
  return {
    workspace: '',
    workspaceScope:
      sanitized.kind === WorkspaceKind.default
        ? ViewWorkspaceScope.default
        : ViewWorkspaceScope.all,
  };
}

type ScopedView = { workspace?: string; workspaceScope?: ViewWorkspaceScope };

/**
 * Reports whether the view belongs to the scope. The all scope holds every
 * view, whatever workspace scope it was saved with: projects replace
 * workspace scopes, so each view of a project stays listed.
 */
export function viewMatchesScope(view: ScopedView, scope: ViewScope): boolean {
  return (
    scope.workspaceScope === ViewWorkspaceScope.all ||
    viewSavedInScope(view, scope)
  );
}

/**
 * Returns the default view among views of the scope. A default saved with
 * the scope itself comes before one saved with another workspace scope.
 */
export function defaultViewOfScope<
  T extends ScopedView & { isDefault?: boolean },
>(views: T[], scope: ViewScope): T | undefined {
  const defaults = views.filter((view) => view.isDefault);
  return defaults.find((view) => viewSavedInScope(view, scope)) ?? defaults[0];
}

function viewSavedInScope(view: ScopedView, scope: ViewScope): boolean {
  const workspaceScope =
    view.workspaceScope ||
    (view.workspace ? ViewWorkspaceScope.workspace : ViewWorkspaceScope.all);
  return (
    workspaceScope === scope.workspaceScope &&
    (scope.workspaceScope !== ViewWorkspaceScope.workspace ||
      view.workspace === scope.workspace)
  );
}
