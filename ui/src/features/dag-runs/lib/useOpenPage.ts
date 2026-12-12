// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback } from 'react';
import { useNavigate } from 'react-router-dom';
import { useConfig } from '@/contexts/ConfigContext';
import { useRequestProject } from '@/contexts/ProjectContext';
import { PROJECT_PARAM, projectLink } from '@/lib/project';

type ClickModifiers = { ctrlKey?: boolean; metaKey?: boolean };

/**
 * Opens an app URL from a row of a list: a plain click navigates, a Ctrl or
 * Cmd click opens a new tab, as the name link of the row does.
 */
export function useOpenPage(): (to: string, event?: ClickModifiers) => void {
  const navigate = useNavigate();
  const config = useConfig();
  const project = useRequestProject();
  return useCallback(
    (to, event) => {
      if (event?.ctrlKey || event?.metaKey) {
        // A new tab selects the project of the link, not the one kept last:
        // the project the link names, else the page's.
        const named = new URLSearchParams(to.split('?')[1]).has(PROJECT_PARAM);
        window.open(
          `${config.basePath || ''}${named ? to : projectLink(to, project)}`,
          '_blank',
          'noopener'
        );
        return;
      }
      navigate(to);
    },
    [config, navigate, project]
  );
}
