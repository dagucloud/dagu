// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useClient, useQuery } from '@/hooks/api';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useContext, useMemo } from 'react';
import {
  BUILT_IN_WIKI_PAGE_TEMPLATES,
  WIKI_TEMPLATES_PREFIX,
  type WikiPageTemplate,
} from '../lib/wiki-page-templates';

/**
 * Templates offered in the create dialog: built-ins plus user Wiki pages under
 * `_templates/`. User template content is fetched on demand via
 * resolveTemplateContent.
 */
export function useWikiPageTemplates(enabled: boolean) {
  const appBarContext = useContext(AppBarContext);
  const remoteNode = appBarContext.selectedRemoteNode || 'local';

  const { data } = useQuery(
    '/wiki',
    enabled
      ? {
          params: {
            query: {
              remoteNode,
              prefix: WIKI_TEMPLATES_PREFIX,
              flat: true,
              perPage: 100,
            },
          },
        }
      : null
  );

  const templates = useMemo<WikiPageTemplate[]>(() => {
    const userTemplates = (data?.items ?? []).map((item) => ({
      id: `user:${item.id}`,
      name: item.title,
      description: item.description,
      content: '',
      path: item.id,
      builtIn: false,
    }));
    return [...BUILT_IN_WIKI_PAGE_TEMPLATES, ...userTemplates];
  }, [data]);

  return templates;
}

/** Fetch the content backing a template; built-ins resolve locally. */
export function useResolveTemplateContent() {
  const client = useClient();
  const appBarContext = useContext(AppBarContext);
  const remoteNode = appBarContext.selectedRemoteNode || 'local';

  return async (template: WikiPageTemplate): Promise<string> => {
    if (template.builtIn || !template.path) return template.content;
    const { data, error } = await client.GET('/wiki/page', {
      params: {
        query: {
          remoteNode,
          path: template.path,
        },
      },
    });
    if (error || !data) {
      throw new Error(error?.message || 'Failed to load template');
    }
    return data.content;
  };
}
