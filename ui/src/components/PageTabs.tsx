// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type ReactElement, type ReactNode, useEffect, useRef } from 'react';
import { Link, matchPath, useLocation } from 'react-router-dom';
import { useScrollFade } from '@/hooks/useScrollFade';
import { cn } from '@/lib/utils';

export type PageTab = {
  to: string;
  text: string;
  icon: ReactNode;
  /** Shown after the text. */
  suffix?: ReactNode;
};

/**
 * Links between pages that read as the tabs of one page. The first tab starts
 * at the left edge of the content below. The line under the tabs belongs to
 * the frame around them, which decides how far it reaches.
 */
export function PageTabs({
  label,
  tabs,
}: {
  label: string;
  tabs: PageTab[];
}): ReactElement {
  const { pathname } = useLocation();
  const [navRef, navFade] = useScrollFade<HTMLElement>('x');

  const activeRef = useRef<HTMLAnchorElement>(null);

  // A narrow window shows only some of the tabs.
  useEffect(() => {
    activeRef.current?.scrollIntoView?.({ block: 'nearest', inline: 'center' });
  }, [pathname]);

  return (
    <nav
      ref={navRef}
      style={navFade}
      aria-label={label}
      className="no-scrollbar -mx-1 -mb-px flex gap-5 overflow-x-auto"
    >
      {tabs.map(({ to, text, icon, suffix }) => {
        const active = matchPath({ path: to, end: false }, pathname) !== null;
        return (
          <Link
            key={to}
            ref={active ? activeRef : undefined}
            to={to}
            aria-current={active ? 'page' : undefined}
            className={cn(
              'inline-flex h-11 shrink-0 items-center gap-2 whitespace-nowrap border-b-2 px-1 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring',
              active
                ? 'border-primary text-foreground [&_svg]:text-primary'
                : 'border-transparent text-text-secondary hover:text-foreground'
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
