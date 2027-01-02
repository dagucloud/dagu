// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { formatTokens, tokenUsageOf } from '../modelUsage';

const large = {
  provider: 'anthropic',
  model: 'large',
  calls: 2,
  inputTokens: 900,
  outputTokens: 100,
  cost: 0.5,
  costReportedCalls: 2,
};
const small = {
  provider: 'openai',
  model: 'small',
  calls: 1,
  inputTokens: 10,
  outputTokens: 5,
};

describe('tokenUsageOf', () => {
  it('is null without a model and without a tool that reported nothing', () => {
    expect(tokenUsageOf(undefined)).toBeNull();
    expect(tokenUsageOf({})).toBeNull();
  });

  it('adds up the models, the one with the most tokens first', () => {
    const usage = tokenUsageOf({ models: [small, large] });
    expect(usage).toMatchObject({ tokens: 1015, missing: null });
    expect(usage?.models.map((m) => m.model)).toEqual(['large', 'small']);
  });

  // Providers may answer without usage: the call counts, its tokens do not.
  it('names a tool or a provider that reported no usage', () => {
    expect(tokenUsageOf({ notReported: 'gemini' })?.missing).toBe('gemini');
    const silent = { provider: 'local', model: 'm', calls: 1 };
    expect(tokenUsageOf({ models: [large, silent] })?.missing).toBe('local');
  });

  it('gives a cost only when it is known for every call', () => {
    expect(tokenUsageOf({ models: [large] })?.cost).toBe(0.5);
    expect(tokenUsageOf({ models: [large, small] })?.cost).toBeNull();
    expect(
      tokenUsageOf({ models: [large], notReported: 'gemini' })?.cost
    ).toBeNull();
  });
});

describe('formatTokens', () => {
  it('never shows a partial number as whole, or an unknown one as zero', () => {
    expect(formatTokens(1_234_567)).toBe('1.2M');
    expect(formatTokens(1_234_567, true)).toBe('1.2M+');
    expect(formatTokens(0, true)).toBe('—');
  });
});
