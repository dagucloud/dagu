// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** Around a table in the Dagu Desktop window: no frame, and a header that stays in place while the page scrolls. */
export const FILLS_PAGE =
  '[&_div:has(>table)]:overflow-visible [&_div:has(>table)]:rounded-none [&_div:has(>table)]:border-0 [&_div:has(>table)]:bg-transparent [&_thead]:sticky [&_thead]:top-0 [&_thead]:z-10 [&_thead]:bg-background [&_th]:h-7 [&_th]:py-0 [&_th_[data-slot=button]]:h-7 [&_col:first-child]:w-9! [&_tr>:first-child:not([colspan])]:pl-3';

/** A label filter at the height of a toolbar. */
export const COMPACT_LABELS =
  'min-w-20 [&>div:first-child]:min-h-7 [&>div:first-child]:py-0 [&>div:first-child]:shadow-none [&_input]:min-w-10 [&_input]:text-[13px]';
