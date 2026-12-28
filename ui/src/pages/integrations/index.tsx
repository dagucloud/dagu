// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useCanManageWebhooks, useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { ConnectAgentDialog } from '@/features/mcp-clients/ConnectAgentDialog';
import { useI18n } from '@/i18n/I18nProvider';
import React from 'react';
import { Link } from 'react-router-dom';

type IntegrationLink = {
  to: string;
  label: string;
  description: string;
};

const CARD_CLASS =
  'rounded-md border border-border bg-card px-4 py-3 text-left transition-colors hover:border-border-strong hover:bg-muted focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-ring';

export default function IntegrationsPage(): React.ReactElement {
  const { setTitle, selectedRemoteNode } = React.useContext(AppBarContext);
  const { connectionsEnabled, authMode } = useConfig();
  const canManageWebhooks = useCanManageWebhooks();
  const isAdmin = useIsAdmin();
  const { t } = useI18n();
  const [connectingAgent, setConnectingAgent] = React.useState(false);
  // The dialog creates API keys for every workspace on this server, which
  // only an admin under built-in authentication may do.
  const canConnectAgent =
    isAdmin &&
    authMode === 'builtin' &&
    (selectedRemoteNode || 'local') === 'local';

  React.useEffect(() => {
    setTitle(t('navigation.integrations'));
  }, [setTitle, t]);

  const integrationLinks: IntegrationLink[] = [
    ...(connectionsEnabled
      ? [
          {
            to: '/connections',
            label: t('navigation.connections'),
            description: t('integrations.connectionsDescription'),
          },
        ]
      : []),
    ...(canManageWebhooks
      ? [
          {
            to: '/webhooks',
            label: t('navigation.webhooks'),
            description: t('integrations.webhooksDescription'),
          },
        ]
      : []),
    {
      to: '/api-docs',
      label: t('navigation.apiReference'),
      description: t('integrations.apiReferenceDescription'),
    },
  ];

  return (
    <div className="flex h-full min-h-0 flex-col gap-4 overflow-auto">
      <Title>{t('navigation.integrations')}</Title>

      <div className="grid gap-2 md:grid-cols-2 xl:grid-cols-3">
        {canConnectAgent && (
          <button
            type="button"
            onClick={() => setConnectingAgent(true)}
            className={CARD_CLASS}
          >
            <span className="block text-sm font-medium text-foreground">
              {t('integrations.aiAgents')}
            </span>
            <span className="mt-1 block text-xs text-muted-foreground">
              {t('integrations.aiAgentsDescription')}
            </span>
          </button>
        )}
        {integrationLinks.map((link) => (
          <Link key={link.to} to={link.to} className={CARD_CLASS}>
            <span className="block text-sm font-medium text-foreground">
              {link.label}
            </span>
            <span className="mt-1 block text-xs text-muted-foreground">
              {link.description}
            </span>
          </Link>
        ))}
      </div>
      {connectingAgent && (
        <ConnectAgentDialog onClose={() => setConnectingAgent(false)} />
      )}
    </div>
  );
}
