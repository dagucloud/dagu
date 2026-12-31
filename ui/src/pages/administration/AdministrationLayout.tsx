// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type ReactElement, type ReactNode, Suspense } from 'react';
import { Navigate, Outlet } from 'react-router-dom';
import { PageTabs } from '@/components/PageTabs';
import { useFullBleed } from '@/contexts/LayoutChromeContext';
import { useAdministration } from '@/hooks/useAdministration';

/**
 * Shows the administration pages as tabs of one page. The tabs are part of the
 * page's frame: their line reaches both edges, and they stay in place while
 * the code of a page loads or the page scrolls below them. The tabs and the
 * page share one centered column, so a wide window neither stretches a short
 * table nor leaves it on one side. A user who is no admin, but may open one of
 * the pages, gets the page alone.
 */
export function AdministrationLayout({
  fallback,
}: {
  /** Shown while the code of a page loads. */
  fallback: ReactNode;
}): ReactElement {
  const administration = useAdministration();
  useFullBleed(administration !== undefined);
  if (!administration) return <Outlet />;

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="shrink-0 border-b border-border px-4 md:px-6">
        <div className="mx-auto max-w-6xl">
          <PageTabs
            label={administration.text}
            tabs={administration.subpages}
          />
        </div>
      </div>
      {/* Space for the 8px scrollbar on both sides keeps the page under the
          tabs. Relative, so that hidden inputs of a page do not make the frame
          around it scroll. */}
      <div className="relative min-h-0 flex-1 overflow-auto px-2 py-4 [&>*]:mx-auto [&>*]:max-w-6xl [scrollbar-gutter:stable_both-edges] md:px-4 md:py-6">
        <Suspense fallback={fallback}>
          <Outlet />
        </Suspense>
      </div>
    </div>
  );
}

/** Opens the first tab at the address of Administration itself. */
export function AdministrationRedirect(): ReactElement | null {
  const first = useAdministration()?.subpages[0];
  return first ? <Navigate to={first.to} replace /> : null;
}
