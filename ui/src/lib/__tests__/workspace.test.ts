// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { withoutWorkspaceLabels } from '../workspace';

describe('workspace labels', () => {
  it('treats malformed workspace labels as workspace labels', () => {
    const labels = ['workspace=bad value', 'team=ops'];
    expect(withoutWorkspaceLabels(labels)).toEqual(['team=ops']);
  });
});
