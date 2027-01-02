// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Button } from '@/components/ui/button';
import { titleBarProps } from '@/lib/desktopChrome';
import { cn } from '@/lib/utils';
import { ChevronLeft } from 'lucide-react';
import * as React from 'react';
import { Link } from 'react-router-dom';

const CONTROL_SIZES = cn(
  '[&_[data-slot=button]]:h-7 [&_[data-slot=button]]:px-2.5 [&_[data-slot=button]]:text-[13px] [&_[data-slot=button]]:shadow-none',
  '[&_[data-size^=icon]]:w-7 [&_[data-size^=icon]]:px-0',
  '[&_[data-slot=input]]:h-7 [&_[data-slot=input]]:text-[13px] [&_[data-slot=input]]:shadow-none',
  '[&_[data-slot=select-trigger]]:h-7 [&_[data-slot=select-trigger]]:px-2.5 [&_[data-slot=select-trigger]]:py-0 [&_[data-slot=select-trigger]]:text-[13px] [&_[data-slot=select-trigger]]:shadow-none'
);

/**
 * The one row at the top of every page in the Dagu Desktop window, in place
 * of the breadcrumbs and the heading of the web page. Title and PageControls
 * fill it from the page. Its buttons and fields have the sizes of a toolbar.
 */
export function WindowToolbar({
  label,
  back,
  titleRef,
  controlsRef,
}: {
  /** Names the page until it has a title of its own. */
  label: string;
  /** The page above this one, for a page that the sidebar does not list. */
  back?: { label: string; to: string };
  titleRef: React.Ref<HTMLDivElement>;
  controlsRef: React.Ref<HTMLDivElement>;
}): React.ReactElement {
  return (
    <div
      {...titleBarProps()}
      data-window-toolbar
      className={cn(
        'flex min-h-11 under-title-bar:min-h-(--title-bar-height) shrink-0 select-none items-center gap-2 border-b border-border px-3',
        CONTROL_SIZES
      )}
    >
      {back && (
        <Button asChild variant="ghost" size="icon" className="-ml-1.5">
          <Link to={back.to} title={back.label} aria-label={back.label}>
            <ChevronLeft />
          </Link>
        </Button>
      )}
      <div className="mr-2 min-w-0 max-w-1/2 shrink-0 leading-tight">
        <div ref={titleRef} className="peer empty:hidden" />
        <div className="truncate text-[13px] font-semibold leading-4 peer-[:not(:empty)]:hidden">
          {label}
        </div>
      </div>
      <div
        ref={controlsRef}
        className="flex min-w-0 flex-1 items-center justify-end gap-2"
      />
    </div>
  );
}

/** A row under the toolbar for the filters that the toolbar has no room for. */
export function WindowFilterBar({
  children,
}: {
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <div
      className={cn(
        'flex min-h-10 shrink-0 flex-wrap items-center gap-2 border-b border-border px-3 py-1.5',
        CONTROL_SIZES
      )}
    >
      {children}
    </div>
  );
}
