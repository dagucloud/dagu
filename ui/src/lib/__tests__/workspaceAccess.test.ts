// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { UserRole } from '@/api/v1/schema';
import { describe, expect, it } from 'vitest';
import { effectiveWorkspaceRole, roleAtLeast } from '../workspaceAccess';

describe('workspace access', () => {
  it('uses workspace grants for concrete resources', () => {
    const user = {
      role: UserRole.viewer,
      workspaceAccess: {
        all: false,
        grants: [{ workspace: 'ops', role: UserRole.developer }],
      },
    };

    expect(
      roleAtLeast(effectiveWorkspaceRole(user, 'ops'), UserRole.developer)
    ).toBe(true);
    expect(effectiveWorkspaceRole(user, 'sales')).toBeNull();
  });

  it('treats missing grant arrays as no scoped grants', () => {
    const user = {
      role: UserRole.viewer,
      workspaceAccess: { all: false },
    } as Parameters<typeof effectiveWorkspaceRole>[0];

    expect(effectiveWorkspaceRole(user, 'ops')).toBeNull();
  });
});
