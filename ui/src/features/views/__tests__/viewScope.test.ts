// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { ViewWorkspaceScope } from '@/api/v1/schema';
import { defaultViewOfScope, savedScopeOf } from '../viewScope';

const allScope = { workspace: '', workspaceScope: ViewWorkspaceScope.all };
const opsDefault = {
  id: 'ops',
  isDefault: true,
  workspace: 'ops',
  workspaceScope: ViewWorkspaceScope.workspace,
};

describe('defaultViewOfScope', () => {
  // A default saved under a v2 workspace scope is listed in the all scope,
  // but the default saved with the all scope still applies first.
  it('prefers the default saved with the scope itself', () => {
    const allDefault = {
      id: 'all',
      isDefault: true,
      workspaceScope: ViewWorkspaceScope.all,
    };

    expect(defaultViewOfScope([opsDefault, allDefault], allScope)?.id).toBe(
      'all'
    );
  });

  it('falls back to a default saved with another scope', () => {
    expect(defaultViewOfScope([opsDefault], allScope)?.id).toBe('ops');
  });
});

describe('savedScopeOf', () => {
  // The all scope lists views saved under a v2 workspace scope, and an edit
  // there must not widen the view to every user or take the all default.
  it('keeps the workspace scope a view was saved with', () => {
    expect(savedScopeOf(opsDefault)).toEqual({
      workspace: 'ops',
      workspaceScope: ViewWorkspaceScope.workspace,
    });
  });

  it('reads a view without a workspace scope as saved with the all scope', () => {
    expect(savedScopeOf({})).toEqual(allScope);
  });
});
