// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useCanManageWebhooks } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { ConnectAgentDialog } from '@/features/mcp-clients/ConnectAgentDialog';
import {
  CONNECT_AGENT_PATH,
  useCanConnectAgent,
  useConnectAgentParam,
} from '@/hooks/useConnectAgent';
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
  const { setTitle } = React.useContext(AppBarContext);
  const { connectionsEnabled } = useConfig();
  const canManageWebhooks = useCanManageWebhooks();
  const canConnectAgent = useCanConnectAgent();
  const connectAgent = useConnectAgentParam();
  const { t } = useI18n();

  React.useEffect(() => {
    setTitle(t('navigation.integrations'));
  }, [setTitle, t]);

  const integrationLinks: IntegrationLink[] = [
    ...(canConnectAgent
      ? [
          {
            to: CONNECT_AGENT_PATH,
            label: t('integrations.aiAgents'),
            description: t('integrations.aiAgentsDescription'),
          },
        ]
      : []),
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
      {canConnectAgent && connectAgent.requested && (
        <ConnectAgentDialog onClose={connectAgent.close} />
      )}
    </div>
  );
}
