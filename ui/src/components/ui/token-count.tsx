// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Coins } from 'lucide-react';
import type { ReactElement } from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import { formatExactCount } from '@/lib/formatCompactCount';
import { formatTokens } from '@/lib/modelUsage';
import { cn } from '@/lib/utils';

type Props = {
  tokens: number;
  /** The tool or provider that reported no usage, when one did not. */
  missing?: string | null;
  /**
   * What says that the number is tokens: the word, or an icon where there is
   * no room for it. Next to a duration a bare `1M` reads as a time. None
   * where a label already says it.
   */
  unit?: 'word' | 'icon';
  className?: string;
};

/**
 * A number of tokens in its compact form, with the exact number and what is
 * missing from it as its title and accessible name. Every place that shows
 * tokens uses it.
 */
export function TokenCount({
  tokens,
  missing = null,
  unit,
  className,
}: Props): ReactElement {
  const { ts, locale } = useI18n();
  const partial = missing !== null;
  const text = formatTokens(tokens, partial);
  const label = [
    (tokens > 0 || !partial) &&
      ts('{count} tokens', {
        count: `${formatExactCount(tokens, locale)}${partial ? '+' : ''}`,
      }),
    partial && ts('{tool} reported no token usage', { tool: missing }),
  ]
    .filter(Boolean)
    .join(', ');
  return (
    <span
      role="img"
      title={label}
      aria-label={label}
      data-testid="token-count"
      className={cn(
        'tabular-nums',
        unit === 'icon' && 'inline-flex items-center gap-1',
        className
      )}
    >
      {unit === 'icon' && <Coins aria-hidden="true" className="size-3" />}
      {unit === 'word' ? ts('{count} tokens', { count: text }) : text}
    </span>
  );
}
