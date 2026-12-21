// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback } from 'react';
import { useNavigate } from 'react-router-dom';
import { useConfig } from '@/contexts/ConfigContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { linkedNamespace, namespaceLink } from '@/lib/namespace';

type ClickModifiers = { ctrlKey?: boolean; metaKey?: boolean };

/**
 * Opens an app URL from a row of a list: a plain click navigates, a Ctrl or
 * Cmd click opens a new tab, as the name link of the row does.
 */
export function useOpenPage(): (to: string, event?: ClickModifiers) => void {
  const navigate = useNavigate();
  const config = useConfig();
  const namespace = useRequestNamespace();
  return useCallback(
    (to, event) => {
      if (event?.ctrlKey || event?.metaKey) {
        // A new tab selects the namespace of the link, not the one kept last:
        // the namespace the link names, else the page's.
        const named =
          linkedNamespace(new URLSearchParams(to.split('?')[1])) !== null;
        window.open(
          `${config.basePath || ''}${named ? to : namespaceLink(to, namespace)}`,
          '_blank',
          'noopener'
        );
        return;
      }
      navigate(to);
    },
    [config, navigate, namespace]
  );
}
