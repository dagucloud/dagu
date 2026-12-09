// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { stepOutputHref } from './stepOutputHref';

describe('stepOutputHref', () => {
  const value = 'https://jobs.example.com/123';
  const output = { name: 'job', value, size: value.length, truncated: false, link: true };

  it('links only explicitly marked complete values', () => {
    expect(stepOutputHref(output)).toBe(value);
    expect(stepOutputHref({ ...output, link: undefined })).toBeUndefined();
    expect(stepOutputHref({ ...output, truncated: true })).toBeUndefined();
    expect(stepOutputHref({ ...output, value: 'http://example.com/a' })).toBe('http://example.com/a');
  });

  it.each([
    '',
    '/relative',
    '//example.com',
    'https:example.com',
    'https:///example.com',
    'javascript:alert(1)',
    'data:text/html,test',
    'file:///tmp/test',
    'https://user:pass@example.com',
    'https://@example.com',
    'https://example.com/*******',
    'https://example.com/%ZZ',
    'https://example.com/has space',
    'https://example.com/\npath',
    'https://example.com\\path',
    'https://',
  ])('leaves unsafe or incomplete URL %s as text', (value) => {
    expect(stepOutputHref({ ...output, value })).toBeUndefined();
  });
});
