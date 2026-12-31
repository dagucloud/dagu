// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Folders,
  KeyRound,
  Settings,
  SquareTerminal,
  UserCog,
  Users,
} from 'lucide-react';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useI18n } from '@/i18n/I18nProvider';
import type { NavigationLink } from './useNavigationSections';

export type Administration = NavigationLink & {
  activePaths: string[];
  subpages: NavigationLink[];
};

/**
 * The Administration entry of the navigation, whose subpages are the tabs of
 * the page. Undefined for a user who is no admin.
 */
export function useAdministration(): Administration | undefined {
  const { authMode, terminalEnabled } = useConfig();
  const isAdmin = useIsAdmin();
  const { t } = useI18n();
  if (!isAdmin) return undefined;

  const builtinAuth = authMode === 'builtin';
  const pages: (NavigationLink | false)[] = [
    {
      to: '/namespaces',
      text: t('navigation.namespaces'),
      icon: <Folders size={16} />,
    },
    builtinAuth && {
      to: '/users',
      text: t('navigation.users'),
      icon: <Users size={16} />,
    },
    builtinAuth && {
      to: '/api-keys',
      text: t('navigation.apiKeys'),
      icon: <KeyRound size={16} />,
    },
    builtinAuth && {
      to: '/service-accounts',
      text: t('navigation.serviceAccounts'),
      icon: <UserCog size={16} />,
    },
    {
      to: '/settings',
      text: t('navigation.settings'),
      icon: <Settings size={16} />,
    },
    terminalEnabled === true && {
      to: '/terminal',
      text: t('navigation.terminal'),
      icon: <SquareTerminal size={16} />,
    },
  ];
  const subpages = pages.filter(
    (page): page is NavigationLink => page !== false
  );
  return {
    to: '/administration',
    text: t('navigation.administration'),
    icon: <Settings size={16} />,
    activePaths: ['/administration', ...subpages.map((page) => page.to)],
    subpages,
  };
}
