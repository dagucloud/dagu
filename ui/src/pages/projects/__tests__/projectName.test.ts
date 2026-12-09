// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  displayNameTooLong,
  nameProblem,
  suggestProjectName,
} from '../projectName';

describe('suggestProjectName', () => {
  it.each([
    ['Payments Team', 'payments-team'],
    ['  Café / Ops  ', 'cafe-ops'],
    ['Ｆｏｒｅｃａｓｔ 2026', 'forecast-2026'],
    ['天気 Forecast', 'forecast'],
    ['__init__', 'init'],
  ])('makes a name from %j', (displayName, name) => {
    expect(suggestProjectName(displayName, [])).toBe(name);
  });

  // The admin types the name when nothing in the display name can make one.
  it.each(['天気予報', '   ', '—', ''])(
    'suggests nothing from %j',
    (displayName) => {
      expect(suggestProjectName(displayName, [])).toBe('');
    }
  );

  it('suggests a name the rules accept', () => {
    expect(suggestProjectName('Default', [])).toBe('default-project');
    expect(suggestProjectName('NUL', [])).toBe('nul-project');
    const long = suggestProjectName('a'.repeat(80), []);
    expect(long).toHaveLength(64);
    expect(nameProblem(long, [])).toBeNull();
  });

  it('suggests a name no project has, in any case', () => {
    expect(suggestProjectName('Ops', ['OPS'])).toBe('ops-2');
    expect(suggestProjectName('Ops', ['ops', 'ops-2'])).toBe('ops-3');
    expect(suggestProjectName('a'.repeat(70), ['a'.repeat(64)])).toBe(
      `${'a'.repeat(62)}-2`
    );
  });
});

describe('nameProblem', () => {
  it('accepts a name the server accepts', () => {
    expect(nameProblem('Ops_2-a', [])).toBeNull();
  });

  it.each([
    ['', 'empty'],
    ['-ops', 'pattern'],
    ['_ops', 'pattern'],
    ['ops team', 'pattern'],
    ['a'.repeat(65), 'pattern'],
    ['Com1', 'device'],
    ['DEFAULT', 'reserved'],
  ])('refuses %j', (name, message) => {
    expect(nameProblem(name, [])?.message).toBe(message);
  });

  it('names the project that has the name in another case', () => {
    expect(nameProblem('OPS', ['ops'])).toEqual({
      message: 'taken',
      name: 'ops',
    });
  });
});

describe('displayNameTooLong', () => {
  it('counts characters as the server does', () => {
    expect(displayNameTooLong('天'.repeat(200))).toBe(false);
    expect(displayNameTooLong('😀'.repeat(200))).toBe(false);
    expect(displayNameTooLong('😀'.repeat(201))).toBe(true);
  });
});
