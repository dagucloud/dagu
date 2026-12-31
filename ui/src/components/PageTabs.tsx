// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement, ReactNode } from 'react';
import { Link, matchPath, useLocation } from 'react-router-dom';
import { cn } from '@/lib/utils';

export type PageTab = {
  to: string;
  text: string;
  icon: ReactNode;
  /** Shown after the text. */
  suffix?: ReactNode;
};

/** Links between pages that read as the tabs of one page. */
export function PageTabs({
  label,
  tabs,
}: {
  label: string;
  tabs: PageTab[];
}): ReactElement {
  const { pathname } = useLocation();
  return (
    <nav
      aria-label={label}
      className="no-scrollbar flex shrink-0 items-center overflow-x-auto border-b border-border"
    >
      {tabs.map(({ to, text, icon, suffix }) => {
        const active = matchPath({ path: to, end: false }, pathname) !== null;
        return (
          <Link
            key={to}
            to={to}
            aria-current={active ? 'page' : undefined}
            className={cn(
              'inline-flex h-12 shrink-0 items-center gap-2 whitespace-nowrap border-b-2 px-4 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring',
              active
                ? 'border-primary text-foreground [&_svg]:text-primary'
                : 'border-transparent text-text-secondary hover:bg-muted hover:text-foreground'
            )}
          >
            {icon}
            {text}
            {suffix}
          </Link>
        );
      })}
    </nav>
  );
}
