// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { UserRole } from '@/api/v1/schema';

const ROLE_HIERARCHY: Record<UserRole, number> = {
  [UserRole.admin]: 5,
  [UserRole.manager]: 4,
  [UserRole.developer]: 3,
  [UserRole.operator]: 2,
  [UserRole.viewer]: 1,
};

export function roleAtLeast(
  role: UserRole | null | undefined,
  minimum: UserRole
): boolean {
  if (!role) return false;
  return ROLE_HIERARCHY[role] >= ROLE_HIERARCHY[minimum];
}
