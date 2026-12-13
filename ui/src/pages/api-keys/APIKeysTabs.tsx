// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import * as React from 'react';
import { useNavigate } from 'react-router-dom';
import { Tab, Tabs } from '@/components/ui/tabs';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { SERVICE_ACCOUNTS_PATH } from '../service-accounts/shared';

type APIKeysTab = 'api-keys' | 'service-accounts';

const TAB_PATHS: Record<APIKeysTab, string> = {
  'api-keys': '/api-keys',
  'service-accounts': SERVICE_ACCOUNTS_PATH,
};

/**
 * The tabs of the API keys page: users' keys, and service accounts with
 * their keys. Each tab has its own path, so a link or reload lands on it.
 */
export function APIKeysTabs({
  active,
}: {
  active: APIKeysTab;
}): React.ReactElement {
  const navigate = useNavigate();

  function select(tab: APIKeysTab): void {
    if (tab !== active) navigate(TAB_PATHS[tab]);
  }

  function handleKeyDown(event: React.KeyboardEvent<HTMLElement>): void {
    let next: APIKeysTab;
    switch (event.key) {
      case 'ArrowLeft':
      case 'ArrowRight':
        next = active === 'api-keys' ? 'service-accounts' : 'api-keys';
        break;
      case 'Home':
        next = 'api-keys';
        break;
      case 'End':
        next = 'service-accounts';
        break;
      default:
        return;
    }
    event.preventDefault();
    select(next);
  }

  return (
    <I18nProps>
      <Tabs role="tablist" aria-label="API keys" className="shrink-0">
        <Tab
          role="tab"
          aria-selected={active === 'api-keys'}
          isActive={active === 'api-keys'}
          tabIndex={active === 'api-keys' ? 0 : -1}
          onClick={() => select('api-keys')}
          onKeyDown={handleKeyDown}
          className="cursor-pointer"
        >
          <I18nText text={'API Keys'} />
        </Tab>
        <Tab
          role="tab"
          aria-selected={active === 'service-accounts'}
          isActive={active === 'service-accounts'}
          tabIndex={active === 'service-accounts' ? 0 : -1}
          onClick={() => select('service-accounts')}
          onKeyDown={handleKeyDown}
          className="cursor-pointer"
        >
          <I18nText text={'Service Accounts'} />
        </Tab>
      </Tabs>
    </I18nProps>
  );
}
