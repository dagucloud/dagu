// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { formatCompactCount } from './formatCompactCount';

type ModelUsage = components['schemas']['ModelUsage'];
/** What a run or a step used on models, as the API gives it. */
type ReportedUsage =
  | components['schemas']['RunModelUsage']
  | components['schemas']['StepModelUsage'];

/** What a run or a step used on models, ready to show. */
export interface TokenUsage {
  /** The tokens that were reported: input and output, cached ones included. */
  tokens: number;
  /**
   * A tool or provider that reported no usage, or null when every one did.
   * When set, the run or step used more than `tokens`.
   */
  missing: string | null;
  /** The usage of each model, the one with the most tokens first. */
  models: readonly ModelUsage[];
  /** The cost in US dollars, or null unless it is known for every call. */
  cost: number | null;
}

/** The input and output tokens of one model. */
export function modelTokens(model: ModelUsage): number {
  return (model.inputTokens ?? 0) + (model.outputTokens ?? 0);
}

/** What was used, or null for a run or a step that used no model. */
export function tokenUsageOf(
  usage: ReportedUsage | undefined
): TokenUsage | null {
  const models = [...(usage?.models ?? [])].sort(
    (a, b) => modelTokens(b) - modelTokens(a)
  );
  // A provider that leaves the usage out of its answers counts calls only.
  const silent = models.find((m) => m.calls > 0 && modelTokens(m) === 0);
  const missing = usage?.notReported || silent?.provider || null;
  if (models.length === 0 && missing === null) return null;
  const costKnown =
    missing === null && models.every((m) => m.costReportedCalls === m.calls);
  return {
    tokens: models.reduce((sum, m) => sum + modelTokens(m), 0),
    missing,
    models,
    cost: costKnown ? models.reduce((sum, m) => sum + (m.cost ?? 0), 0) : null,
  };
}

/**
 * The tokens of a chat message, or null for one that names no model. Some
 * tools report the input and output without their total.
 */
export function messageUsageOf(
  metadata: components['schemas']['ChatMessageMetadata'] | undefined
): Pick<TokenUsage, 'tokens' | 'missing'> | null {
  if (!metadata?.model) return null;
  const tokens =
    metadata.totalTokens ||
    (metadata.promptTokens ?? 0) + (metadata.completionTokens ?? 0);
  return {
    tokens,
    missing: tokens > 0 ? null : (metadata.provider ?? metadata.model),
  };
}

/**
 * The compact text of a number of tokens: `1.2M`, `1.2M+` when some usage is
 * missing, and a dash when all of it is. Never a zero for an unknown number.
 */
export function formatTokens(tokens: number, missing = false): string {
  if (!missing) return formatCompactCount(tokens);
  return tokens > 0 ? `${formatCompactCount(tokens)}+` : '—';
}

/** A cost in US dollars, with four decimals under one dollar. */
export function formatCost(cost: number, locale: string): string {
  return new Intl.NumberFormat(locale, {
    style: 'currency',
    currency: 'USD',
    maximumFractionDigits: cost < 1 ? 4 : 2,
  }).format(cost);
}
