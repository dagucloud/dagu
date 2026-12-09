// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { ViewWorkspaceScope } from '@/api/v1/schema';
import { findDefaultView, savedScopeOf, VIEW_SCOPE } from '../viewScope';

const opsDefault = {
  id: 'ops',
  isDefault: true,
  workspace: 'ops',
  workspaceScope: ViewWorkspaceScope.workspace,
};

describe('findDefaultView', () => {
  // Pages list views saved under an older version's workspace scopes too,
  // but the default saved with the all scope still applies first.
  it('prefers the default saved with the all scope', () => {
    const allDefault = {
      id: 'all',
      isDefault: true,
      workspaceScope: ViewWorkspaceScope.all,
    };

    expect(findDefaultView([opsDefault, allDefault])?.id).toBe('all');
  });

  it('falls back to a default saved with a workspace scope', () => {
    expect(findDefaultView([opsDefault])?.id).toBe('ops');
  });
});

describe('savedScopeOf', () => {
  // Pages list views saved under a v2 workspace scope too, and an edit must
  // not widen such a view to every user or take the all scope's default.
  it('keeps the workspace scope a view was saved with', () => {
    expect(savedScopeOf(opsDefault)).toEqual({
      workspace: 'ops',
      workspaceScope: ViewWorkspaceScope.workspace,
    });
  });

  it('reads a view without a workspace scope as saved with the all scope', () => {
    expect(savedScopeOf({})).toEqual(VIEW_SCOPE);
  });
});
