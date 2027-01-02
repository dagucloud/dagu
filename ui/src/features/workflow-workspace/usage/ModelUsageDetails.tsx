// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import { TokenCount } from '@/components/ui/token-count';
import { useI18n } from '@/i18n/I18nProvider';
import { formatCompactCount } from '@/lib/formatCompactCount';
import { formatCost, modelTokens, type TokenUsage } from '@/lib/modelUsage';

/**
 * The tokens of a run or a step, their cost when it is known, what reported
 * no usage, and the calls, input and output of each model. `note` follows
 * the total. One model does not repeat the total as its own.
 */
export function ModelUsageDetails({
  usage,
  note,
}: {
  usage: TokenUsage;
  note?: ReactNode;
}) {
  const { ts, locale } = useI18n();
  return (
    <div data-testid="ww-model-usage" className="min-w-0 space-y-1.5 text-xs">
      {usage.tokens > 0 && (
        <p className="m-0 flex flex-wrap items-center gap-x-1.5 text-foreground">
          <TokenCount
            tokens={usage.tokens}
            missing={usage.missing}
            unit="word"
            className="font-medium"
          />
          {note}
          {usage.cost !== null && (
            <span>· {formatCost(usage.cost, locale)}</span>
          )}
        </p>
      )}
      {usage.missing !== null && (
        <p className="m-0 text-muted-foreground">
          {ts('{tool} reported no token usage', { tool: usage.missing })}
        </p>
      )}
      {usage.models.length > 0 && (
        <ul className="m-0 max-w-sm list-none space-y-1 p-0">
          {usage.models.map((model) => {
            const tokens = modelTokens(model);
            const input = model.inputTokens ?? 0;
            const cached = model.cachedInputTokens ?? 0;
            return (
              <li key={`${model.provider}/${model.model}`}>
                <div className="flex min-w-0 items-baseline gap-2">
                  <span
                    className="min-w-0 flex-1 whitespace-normal break-words font-mono text-foreground"
                    title={`${model.provider}/${model.model}`}
                  >
                    {model.model}
                  </span>
                  {usage.models.length > 1 && (
                    <TokenCount
                      tokens={tokens}
                      missing={tokens === 0 ? model.provider : null}
                      className="shrink-0"
                    />
                  )}
                </div>
                <div className="tabular-nums text-muted-foreground">
                  {[
                    model.calls === 1
                      ? ts('1 call')
                      : ts('{count} calls', {
                          count: formatCompactCount(model.calls),
                        }),
                    tokens > 0 &&
                      ts('{count} in', { count: formatCompactCount(input) }),
                    cached > 0 &&
                      ts('{percent}% cached', {
                        percent: Math.round((cached * 100) / input),
                      }),
                    tokens > 0 &&
                      ts('{count} out', {
                        count: formatCompactCount(model.outputTokens ?? 0),
                      }),
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
