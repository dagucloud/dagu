// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { Library } from 'lucide-react';
import React from 'react';
import { EmptyState } from '@/components/PageStates';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * Says that the library is read on this server alone, for a page opened
 * while another node is selected. The server refuses library requests that
 * name a remote node.
 */
export function LocalOnlyState(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <EmptyState
      icon={<Library />}
      title={ts('The library is not served through remote nodes')}
      description={ts('Select the local node to see the library DAGs.')}
    />
  );
}
