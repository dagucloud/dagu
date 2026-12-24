// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type * as React from 'react';
import { CopyButton } from '@/components/ui/copy-button';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';

/** One numbered step: a heading row with its state, then its body. */
export function Step({
  number,
  title,
  state,
  live,
  children,
}: {
  number: number;
  title: string;
  state?: string;
  /** Announces each change of the state, as step 1's readiness. */
  live?: boolean;
  children?: React.ReactNode;
}) {
  const { ts } = useI18n();
  return (
    <section
      aria-label={ts(title)}
      className="grid grid-cols-[1.5rem_1fr] gap-x-2"
    >
      <span className="text-sm font-medium tabular-nums text-muted-foreground">
        {number}
      </span>
      <div className="flex min-w-0 items-baseline justify-between gap-3">
        <h3 className="text-sm font-medium">
          <I18nText text={title} />
        </h3>
        {/* A live region stays mounted so each change is announced. */}
        {(state || live) && (
          <span
            role={live ? 'status' : undefined}
            className="shrink-0 text-xs text-muted-foreground"
          >
            {state && <I18nText text={state} />}
          </span>
        )}
      </div>
      {children && (
        <div className="col-start-2 mt-2 min-w-0 space-y-3">{children}</div>
      )}
    </section>
  );
}

/**
 * A block of shell or config text with a button that copies exactly it. Long
 * lines wrap on screen only, or scroll sideways with keepLines.
 */
export function CommandBlock({
  text,
  label,
  copiedLabel,
  autoFocus,
  keepLines,
  className,
}: {
  text: string;
  label: string;
  /** The button's name for a moment after it copied; else "Copied". */
  copiedLabel?: string;
  /** Focuses the copy button when it mounts. */
  autoFocus?: boolean;
  keepLines?: boolean;
  className?: string;
}) {
  const { ts } = useI18n();
  return (
    <div className={cn('relative', className)}>
      <pre
        className={cn(
          'max-h-72 overflow-auto rounded-md border bg-muted px-3 py-2 pr-10 font-mono text-xs leading-relaxed',
          keepLines ? 'whitespace-pre' : 'whitespace-pre-wrap break-all'
        )}
      >
        {text}
      </pre>
      {/* A new text gets a new button, so "Copied" never names text it
          did not copy. */}
      <CopyButton
        key={text}
        text={text}
        label={ts(label)}
        copiedLabel={copiedLabel && ts(copiedLabel)}
        autoFocus={autoFocus}
        size="sm"
        className={cn('absolute right-1.5 top-1.5', keepLines && 'bg-muted')}
      />
    </div>
  );
}
