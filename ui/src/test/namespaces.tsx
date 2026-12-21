// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import type { Namespace } from '@/lib/namespace';

/** Namespace state with namespaces on and payments, shown as Payments, selected. */
export const namespacesOn: NamespaceContextValue = {
  enabled: true,
  namespaces: [{ name: 'payments', displayName: 'Payments' } as Namespace],
  loaded: true,
  error: null,
  namespace: 'payments',
  selectNamespace: () => undefined,
  refresh: () => undefined,
};

/** Renders children with the namespace state of namespacesOn. */
export function WithNamespacesOn({
  children,
}: {
  children: ReactNode;
}): React.ReactElement {
  return (
    <NamespaceContext.Provider value={namespacesOn}>
      {children}
    </NamespaceContext.Provider>
  );
}
