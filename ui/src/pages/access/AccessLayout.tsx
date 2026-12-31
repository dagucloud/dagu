// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type ReactElement, type ReactNode, Suspense } from 'react';
import { Navigate, Outlet } from 'react-router-dom';
import { LoadErrorState } from '@/components/PageStates';
import { PageTabs } from '@/components/PageTabs';
import Title from '@/components/ui/title';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useAccessPages } from '@/hooks/useAccessPages';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * Shows users, API keys and service accounts as the tabs of one page. The
 * title and the tabs stay in place while the code of a tab loads, and the tab
 * scrolls below them at one width, with or without a scrollbar.
 */
export function AccessLayout({
  fallback,
}: {
  /** Shown while the code of a tab loads. */
  fallback: ReactNode;
}): ReactElement {
  const pages = useAccessPages();
  const { t } = useI18n();

  return (
    <div className="flex h-full min-h-0 flex-col gap-4">
      <div className="shrink-0">
        <Title>{t('navigation.access')}</Title>
        <p className="text-sm text-muted-foreground">
          {t('access.description')}
        </p>
      </div>
      <PageTabs label={t('navigation.access')} tabs={pages} />
      {/* The margins reach the edges of the page's padding, which holds the
          focus rings and, on the right, the 8px scrollbar. */}
      <div className="-mx-4 -mb-4 min-h-0 flex-1 overflow-auto pb-4 pl-4 pr-2 [scrollbar-gutter:stable] md:-mx-6 md:-mb-6 md:pb-6 md:pl-6 md:pr-4">
        <Suspense fallback={fallback}>
          <Outlet />
        </Suspense>
      </div>
    </div>
  );
}

/**
 * Opens the first tab at the address of Access itself. A server that keeps no
 * accounts has no tab, and the next page of the server opens.
 */
export function AccessRedirect(): ReactElement | null {
  const [first] = useAccessPages();
  const { authMode } = useConfig();
  const { loaded, error, refresh } = useNamespaces();
  const { ts } = useI18n();
  // The roles in namespaces decide once the list answers.
  if (!first && authMode === 'builtin' && !loaded) {
    return error ? (
      <LoadErrorState
        title={ts("Couldn't load the namespaces")}
        error={error}
        onRetry={refresh}
      />
    ) : null;
  }
  return <Navigate to={first?.to ?? '/namespaces'} replace />;
}

/**
 * The head of one tab: what the tab is for, and its actions. The tab names
 * the page, so the heading is only read out.
 */
export function AccessTabHeader({
  title,
  description,
  actions,
}: {
  title: ReactNode;
  description: ReactNode;
  actions: ReactNode;
}): ReactElement {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
      <h2 className="sr-only">{title}</h2>
      <p className="flex-1 basis-64 text-sm text-muted-foreground">
        {description}
      </p>
      <div className="flex items-center gap-2">{actions}</div>
    </div>
  );
}
