// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { humanizeIdentifier } from '../runtimeConditions';

describe('humanizeIdentifier', () => {
  it('splits acronym boundaries before capitalized words', () => {
    expect(humanizeIdentifier('DAGSnapshotUnavailable')).toBe(
      'DAG Snapshot Unavailable'
    );
    expect(humanizeIdentifier('HTTPServerError')).toBe('HTTP Server Error');
  });
});
