// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { KeyRound, UserCog, Users } from 'lucide-react';
import { useCanManageAPIKeys, useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useI18n } from '@/i18n/I18nProvider';
import type { NavigationLink } from './useNavigationSections';

/**
 * The pages of Access that the user may open, which are its tabs. Only
 * built-in authentication keeps accounts and keys.
 */
export function useAccessPages(): NavigationLink[] {
  const { authMode } = useConfig();
  const isAdmin = useIsAdmin();
  const canManageAPIKeys = useCanManageAPIKeys();
  const { t } = useI18n();
  if (authMode !== 'builtin') return [];

  const users: NavigationLink = {
    to: '/users',
    text: t('navigation.users'),
    icon: <Users size={16} />,
  };
  const keys: NavigationLink[] = [
    {
      to: '/api-keys',
      text: t('navigation.apiKeys'),
      icon: <KeyRound size={16} />,
    },
    {
      to: '/service-accounts',
      text: t('navigation.serviceAccounts'),
      icon: <UserCog size={16} />,
    },
  ];
  return [...(isAdmin ? [users] : []), ...(canManageAPIKeys ? keys : [])];
}
