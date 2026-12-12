// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useSearchParams } from 'react-router-dom';
import { useProjects } from '@/contexts/ProjectContext';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useI18n } from '@/i18n/I18nProvider';
import { findProject, PROJECT_PARAM } from '@/lib/project';

/**
 * Selects the project that the URL names with ?project=, so that a link to a
 * page of a project opens it there. A project the user cannot see leaves the
 * selection and says so.
 */
export function ProjectLinkSync(): null {
  const [searchParams] = useSearchParams();
  const linked = searchParams.get(PROJECT_PARAM)?.trim() ?? '';
  const { project, loaded, projects, selectProject } = useProjects();
  const { showToast } = useSimpleToast();
  const { t } = useI18n();
  // The link handled last, so that each link selects or reports once.
  const handled = React.useRef('');

  React.useEffect(() => {
    if (!linked) {
      handled.current = '';
      return;
    }
    // A node that lists no projects for the user has none to select.
    if (!project || !loaded || handled.current === linked) return;
    handled.current = linked;
    const match = findProject(projects, linked);
    if (match) {
      // Selecting keeps the project for the next visit too.
      selectProject(match.name);
      return;
    }
    showToast(t('common.projectNotFound', { project: linked }), {
      variant: 'error',
    });
  }, [linked, loaded, project, projects, selectProject, showToast, t]);

  return null;
}
