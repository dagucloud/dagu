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
