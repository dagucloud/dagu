// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { diffFormData, sameValue, toFieldOps } from '../formDiff';
import type { FieldChange } from '../types';

describe('sameValue', () => {
  it.each<[unknown, unknown, boolean]>([
    [1, 1, true],
    ['a', 'b', false],
    [{ a: 1, b: undefined }, { a: 1 }, true],
    [[1, { x: 2 }], [1, { x: 2 }], true],
    [[1], [1, 2], false],
    [{ a: [] }, { a: {} }, false],
    [null, undefined, false],
  ])('%j and %j give %s', (a, b, expected) => {
    expect(sameValue(a, b)).toBe(expected);
  });
});

describe('diffFormData', () => {
  const http = {
    method: 'GET',
    url: 'https://a',
    headers: { X: '1', Y: '2' },
  };

  it.each<[string, unknown, unknown, FieldChange[]]>([
    ['equal values', http, structuredClone(http), []],
    [
      'one changed field',
      http,
      { ...http, url: 'https://b' },
      [{ path: ['with', 'url'], value: 'https://b' }],
    ],
    [
      'a removed header',
      http,
      { ...http, headers: { Y: '2' } },
      [{ path: ['with', 'headers', 'X'], value: undefined }],
    ],
    [
      'an added header',
      http,
      { ...http, headers: { X: '1', Y: '2', Z: '3' } },
      [{ path: ['with', 'headers', 'Z'], value: '3' }],
    ],
    [
      'a field set to undefined',
      http,
      { ...http, method: undefined },
      [{ path: ['with', 'method'], value: undefined }],
    ],
    [
      'two changed fields in key order',
      http,
      { ...http, url: 'u', method: 'POST' },
      [
        { path: ['with', 'method'], value: 'POST' },
        { path: ['with', 'url'], value: 'u' },
      ],
    ],
    [
      'a new object',
      undefined,
      { url: 'u' },
      [{ path: ['with'], value: { url: 'u' } }],
    ],
    [
      'an array item',
      { list: ['a', 'b'] },
      { list: ['a', 'c'] },
      [{ path: ['with', 'list', 1], value: 'c' }],
    ],
    [
      'a longer array',
      { list: ['a'] },
      { list: ['a', 'b'] },
      [{ path: ['with', 'list'], value: ['a', 'b'] }],
    ],
    [
      'a kind change',
      { body: { a: 1 } },
      { body: 'text' },
      [{ path: ['with', 'body'], value: 'text' }],
    ],
    [
      'a nested object field',
      { pod: { spec: { image: 'a' } } },
      { pod: { spec: { image: 'b' } } },
      [{ path: ['with', 'pod', 'spec', 'image'], value: 'b' }],
    ],
    ['an undefined key that was absent', { a: 1 }, { a: 1, b: undefined }, []],
    // Names of the prototype of an object are keys like any other.
    [
      'a new key named constructor',
      { a: '1' },
      { a: '1', constructor: '2' },
      [{ path: ['with', 'constructor'], value: '2' }],
    ],
    [
      'a removed key named toString',
      { toString: '1' },
      {},
      [{ path: ['with', 'toString'], value: undefined }],
    ],
    // A form leaves a cleared field as a key without a value, so an object
    // whose keys hold no value counts as absent. An object with no keys is
    // an empty map; the outermost one is removed key by key, with its field.
    [
      'an object that its fields empty, removed',
      { headers: { X: '1' }, url: 'u' },
      { headers: { X: undefined }, url: 'u' },
      [{ path: ['with', 'headers'], value: undefined }],
    ],
    [
      'an object that its fields empty, after a new key',
      { headers: { X: '1' } },
      { headers: { X: undefined }, url: 'u' },
      [
        { path: ['with', 'url'], value: 'u' },
        { path: ['with', 'headers'], value: undefined },
      ],
    ],
    [
      'an absent object that takes keys without a value',
      { message: 'hi' },
      { message: 'hi', owner: { name: undefined, team: { id: undefined } } },
      [],
    ],
    // A value written whole leaves out its keys without a value.
    [
      'a new object without its keys that hold no value',
      {},
      { owner: { team: { id: undefined }, name: 'a' } },
      [{ path: ['with', 'owner'], value: { name: 'a' } }],
    ],
    [
      'an object with no keys, whole',
      { headers: { X: '1' }, url: 'u' },
      { headers: {}, url: 'u' },
      [{ path: ['with', 'headers'], value: {} }],
    ],
    // Removing an item would move the items after it.
    [
      'a list item that its fields empty, kept',
      { rows: [{ label: 'a' }, { label: 'b' }] },
      { rows: [{ label: undefined }, { label: 'b' }] },
      [{ path: ['with', 'rows', 0], value: {} }],
    ],
    // Removals come after every other change, at any depth.
    [
      'removals after the changes of other objects',
      { a: { x: 1, y: 1 }, b: 1 },
      { a: { x: 1 }, c: 2 },
      [
        { path: ['with', 'c'], value: 2 },
        { path: ['with', 'a', 'y'], value: undefined },
        { path: ['with', 'b'], value: undefined },
      ],
    ],
    [
      'an emptied outermost object, key by key',
      { a: 1, b: 2 },
      {},
      [
        { path: ['with', 'a'], value: undefined },
        { path: ['with', 'b'], value: undefined },
      ],
    ],
    // An object that keeps a key is never empty between two edits.
    [
      'a replaced key, before the removal',
      { headers: { X: '1' } },
      { headers: { Y: '1' } },
      [
        { path: ['with', 'headers', 'Y'], value: '1' },
        { path: ['with', 'headers', 'X'], value: undefined },
      ],
    ],
  ])('%s', (_, prev, next, expected) => {
    expect(diffFormData(prev, next, ['with'])).toEqual(expected);
  });

  it('uses an empty base path by default', () => {
    expect(diffFormData({ a: 1 }, { a: 2 })).toEqual([
      { path: ['a'], value: 2 },
    ]);
  });
});

describe('toFieldOps', () => {
  it('gives one setStepField per change', () => {
    expect(
      toFieldOps('steps[0]', [
        { path: ['with', 'url'], value: 'u' },
        { path: ['with', 'headers', 'X'], value: undefined },
      ])
    ).toEqual([
      {
        kind: 'setStepField',
        step: 'steps[0]',
        path: ['with', 'url'],
        value: 'u',
      },
      {
        kind: 'setStepField',
        step: 'steps[0]',
        path: ['with', 'headers', 'X'],
        value: undefined,
      },
    ]);
  });
});
