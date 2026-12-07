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
  const { enabled, loaded, projects, project, selectProject } = useProjects();
  const { showToast } = useSimpleToast();
  const { t } = useI18n();
  const reported = React.useRef('');

  React.useEffect(() => {
    if (!enabled || !linked) return;
    const match = findProject(projects, linked);
    if (match) {
      if (match.name !== project) selectProject(match.name);
      return;
    }
    if (loaded && reported.current !== linked) {
      reported.current = linked;
      showToast(t('common.projectNotFound', { project: linked }), {
        variant: 'error',
      });
    }
  }, [enabled, linked, loaded, project, projects, selectProject, showToast, t]);

  return null;
}
