// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useSearchParams } from 'react-router-dom';
import { ProjectScopeProvider } from '@/contexts/ProjectContext';
import { PROJECT_PARAM } from '@/lib/project';

/**
 * Makes the project that the address names decide every request, role
 * check and link below, from the first render on, before the selection
 * follows the address.
 */
export function LinkedProjectScope({
  children,
}: {
  children: React.ReactNode;
}): React.ReactElement {
  const [searchParams] = useSearchParams();
  const linked = searchParams.get(PROJECT_PARAM)?.trim() ?? '';
  return (
    <ProjectScopeProvider project={linked}>{children}</ProjectScopeProvider>
  );
}
