// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { createContext, useContext } from 'react';
import type { UserRole } from '@/api/v1/schema';
import {
  LeaveGuardHostProvider,
  type LeaveGuard,
  type LeaveGuardHost,
} from '@/contexts/LeaveGuardHostContext';
import { findNamespace, type Namespace } from '@/lib/namespace';

export type NamespaceContextValue = {
  /** Whether the selected node serves namespaces. */
  enabled: boolean;
  /** The namespaces the user can see and select, the default namespace first. */
  namespaces: Namespace[];
  /** Whether the list answers for the selected node. */
  loaded: boolean;
  /** Why the list failed to load. */
  error: Error | null;
  /** The name of the selected namespace, or '' while namespaces are off. */
  namespace: string;
  selectNamespace(name: string): void;
  /** Reads the list again. */
  refresh(): void;
};

export const NamespaceContext = createContext<NamespaceContextValue>({
  enabled: false,
  namespaces: [],
  loaded: false,
  error: null,
  namespace: '',
  selectNamespace: () => {
    return;
  },
  refresh: () => {
    return;
  },
});

export function useNamespaces(): NamespaceContextValue {
  return useContext(NamespaceContext);
}

/** The display name of the selected namespace, or '' while namespaces are off. */
export function useNamespaceLabel(): string {
  const { enabled, namespaces, namespace } = useNamespaces();
  if (!enabled) return '';
  return findNamespace(namespaces, namespace)?.displayName || namespace;
}

const PageLeaveGuardContext = createContext<LeaveGuard>((leave) => leave());

/**
 * Provides the namespace state. A page with a draft, such as the workflow
 * editor, registers its leave guard here, so that a namespace switch, which
 * takes every page away, asks before the draft is lost.
 */
export function NamespaceProvider({
  value,
  children,
}: {
  value: NamespaceContextValue;
  children: React.ReactNode;
}): React.ReactElement {
  const guards = React.useRef(new Set<LeaveGuard>());
  const host = React.useMemo<LeaveGuardHost>(
    () => ({
      register: (guard) => {
        guards.current.add(guard);
        return () => {
          guards.current.delete(guard);
        };
      },
    }),
    []
  );
  // Each page asks in turn; one that the user keeps stops the switch.
  const guardLeave = React.useCallback<LeaveGuard>((leave) => {
    const pending = [...guards.current];
    const next = () => {
      const guard = pending.shift();
      if (guard) guard(next);
      else leave();
    };
    next();
  }, []);
  return (
    <NamespaceContext.Provider value={value}>
      <PageLeaveGuardContext.Provider value={guardLeave}>
        <LeaveGuardHostProvider value={host}>{children}</LeaveGuardHostProvider>
      </PageLeaveGuardContext.Provider>
    </NamespaceContext.Provider>
  );
}

/** Runs leave once every page shown accepts that its draft is lost. */
export function usePageLeaveGuard(): LeaveGuard {
  return useContext(PageLeaveGuardContext);
}

const NamespaceScopeContext = createContext<string | undefined>(undefined);

/**
 * Makes the requests below address namespace instead of the selected one, for
 * a part of the page that shows another namespace, such as the progress of a
 * run started there.
 */
export function NamespaceScopeProvider({
  namespace,
  children,
}: {
  namespace?: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <NamespaceScopeContext.Provider value={namespace || undefined}>
      {children}
    </NamespaceScopeContext.Provider>
  );
}

/** The namespace that requests here address, or '' while namespaces are off. */
export function useRequestNamespace(): string {
  const scoped = useContext(NamespaceScopeContext);
  const { enabled, namespace } = useContext(NamespaceContext);
  if (!enabled) return '';
  return scoped || namespace;
}

/**
 * The user's role in the namespace that requests here address: null without
 * one or until the list loads, and undefined while namespaces are off.
 */
export function useNamespaceRole(): UserRole | null | undefined {
  const scoped = useContext(NamespaceScopeContext);
  const { enabled, namespace, namespaces } = useContext(NamespaceContext);
  if (!enabled) return undefined;
  return findNamespace(namespaces, scoped || namespace)?.role ?? null;
}

/**
 * The query that names the namespace of a request built by hand, for a path
 * that takes namespace; empty while namespaces are off.
 */
export function useNamespaceQuery(): { namespace?: string } {
  const namespace = useRequestNamespace();
  return React.useMemo(() => (namespace ? { namespace } : {}), [namespace]);
}
