// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { appendIgnoreLine, ignoreLine } from '../gitignore';

describe('ignoreLine', () => {
  // Each line matches this path alone under the rules of Git, which
  // `git check-ignore --no-index` confirms for them.
  it.each([
    ['out.csv', '/out.csv'],
    ['scripts/a*b c.sh', '/scripts/a\\*b c.sh'],
    ['data/what?.csv', '/data/what\\?.csv'],
    ['data/[raw].csv', '/data/\\[raw].csv'],
    ['back\\slash', '/back\\\\slash'],
    ['#notes', '/#notes'],
    ['!keep', '/!keep'],
    ['scripts/trailing ', '/scripts/trailing\\ '],
  ])('ignores the file %j with %j', (path, line) => {
    expect(ignoreLine(path, false)).toBe(line);
  });

  it('ignores a folder and what it holds', () => {
    expect(ignoreLine('scripts/tmp *', true)).toBe('/scripts/tmp \\*/');
  });

  it('cannot ignore a name with a line break', () => {
    expect(ignoreLine('a\n*', false)).toBeNull();
  });
});

describe('appendIgnoreLine', () => {
  it('creates the first rule', () => {
    expect(appendIgnoreLine('', '/out.csv')).toBe('/out.csv\n');
  });

  it('keeps the line endings and ends the last line', () => {
    expect(appendIgnoreLine('# build\r\nnode_modules/', '/out.csv')).toBe(
      '# build\r\nnode_modules/\r\n/out.csv\r\n'
    );
  });
});
