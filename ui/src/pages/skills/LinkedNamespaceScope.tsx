// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useSearchParams } from 'react-router-dom';
import { NamespaceScopeProvider } from '@/contexts/NamespaceContext';
import { linkedNamespace } from '@/lib/namespace';

/**
 * Makes the namespace that the address names decide every request, role
 * check and link below, from the first render on, before the selection
 * follows the address.
 */
export function LinkedNamespaceScope({
  children,
}: {
  children: React.ReactNode;
}): React.ReactElement {
  const [searchParams] = useSearchParams();
  const linked = linkedNamespace(searchParams)?.trim() ?? '';
  return (
    <NamespaceScopeProvider namespace={linked}>
      {children}
    </NamespaceScopeProvider>
  );
}
