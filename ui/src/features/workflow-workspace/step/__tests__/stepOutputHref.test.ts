// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { stepOutputHref } from '../stepOutputHref';

describe('stepOutputHref', () => {
  const output = (value: string, link?: boolean) => ({
    name: 'job',
    value,
    size: value.length,
    truncated: false,
    link,
  });

  it('links an output the server marked', () => {
    expect(stepOutputHref(output('https://jobs.example.com/123', true))).toBe(
      'https://jobs.example.com/123'
    );
    expect(stepOutputHref(output('http://example.com/a', true))).toBe(
      'http://example.com/a'
    );
  });

  it('leaves an unmarked URL as text', () => {
    expect(
      stepOutputHref(output('https://jobs.example.com/123'))
    ).toBeUndefined();
  });

  // The protocol check holds even if the server marks a value by mistake.
  it.each([
    'javascript:alert(1)',
    'data:text/html,test',
    'file:///tmp/test',
    'not a url',
  ])('never links %s', (value) => {
    expect(stepOutputHref(output(value, true))).toBeUndefined();
  });
});
