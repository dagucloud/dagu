// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import * as React from 'react';
import { titleBarProps } from '@/lib/desktopChrome';
import { cn } from '@/lib/utils';

/**
 * The one row at the top of a page in the Dagu Desktop window, in place of
 * the breadcrumbs, the heading, and the filters of the web page. Its buttons
 * and fields have the sizes of a toolbar.
 */
export function WindowToolbar({
  title,
  detail,
  controlsRef,
  actions,
}: {
  title: React.ReactNode;
  /** A short line under the title, such as the number of items. */
  detail?: React.ReactNode;
  /** Receives the element in which the content of the page puts its controls. */
  controlsRef?: React.Ref<HTMLDivElement>;
  actions?: React.ReactNode;
}): React.ReactElement {
  return (
    <div
      {...titleBarProps()}
      className={cn(
        'flex min-h-11 shrink-0 select-none items-center gap-2 border-b border-border px-3',
        '[&_[data-slot=button]]:h-7 [&_[data-slot=button]]:px-2.5 [&_[data-slot=button]]:text-[13px] [&_[data-slot=button]]:shadow-none',
        '[&_[data-slot=input]]:h-7 [&_[data-slot=input]]:text-[13px] [&_[data-slot=input]]:shadow-none'
      )}
    >
      <div className="mr-2 min-w-0 shrink-0 leading-tight">
        <h1 className="text-[13px] font-semibold leading-4 tracking-normal">
          {title}
        </h1>
        {detail && (
          <div className="text-[11px] leading-3.5 text-muted-foreground">
            {detail}
          </div>
        )}
      </div>
      <div
        ref={controlsRef}
        className="flex min-w-0 flex-1 items-center gap-2"
      />
      {actions}
    </div>
  );
}
