// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useContext, useId } from 'react';
import { Link } from 'react-router-dom';
import { Cloud, ExternalLink, X } from 'lucide-react';
import { LicenseMonitoringLevel } from '@/api/v1/schema';
import { useMonitoringOfferState } from '@/components/MonitoringOffer';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useLicenseState } from '@/hooks/useLicense';
import { useLicenseMonitoring } from '@/hooks/useLicenseMonitoring';
import { useI18n } from '@/i18n/I18nProvider';
import { consoleAlertsURL, hasActiveLicense } from '@/lib/license';
import { cn } from '@/lib/utils';

const MONITORING_PATH = '/license#monitoring';

/** What Dagu Cloud does for free that the server can't do itself. */
const FREE_VALUE =
  'Watches this server from outside and alerts you when it goes down or a workflow fails. Free for up to 3 servers.';
/** What a paid plan or a trial adds to it. */
const PAID_VALUE =
  "A paid plan or a trial adds alerts when a scheduled run doesn't start or runs too long, and shows all your servers in one place.";
/** Where a connected server's alerts go on the free plan, and on a paid one. */
const FREE_ALERTS =
  "Emails the workspace's owners and admins when a workflow fails or this server goes down.";
const PAID_ALERTS =
  "Alerts the emails and channels set in Dagu Console, such as Slack, Teams, PagerDuty, and webhooks, when this server goes down, a workflow fails, or a scheduled run doesn't start.";

/** What the row says, one sentence each, and where its action leads. */
type View = {
  on: boolean;
  detail: string[];
  action: { label: string; to: string } | { label: string; href: string };
};

/**
 * Shows administrators whether Dagu Cloud alerts about the selected server.
 * Unlike the server's own notifications, these still arrive when the server
 * is down. A Community server gets an offer to connect, which dismisses as
 * the monitoring offer does everywhere. A connected server shows what its
 * reporting level lets Dagu Cloud alert about, and where: email on the free
 * plan, and also chat, incident tools, and webhooks on a paid plan or trial.
 */
export function CloudAlerts({ className }: { className?: string }) {
  const { ts } = useI18n();
  const headingId = useId();
  const isAdmin = useIsAdmin();
  const { selectedRemoteNode } = useContext(AppBarContext);
  const { license, loading, error } = useLicenseState();
  const offer = useMonitoringOfferState();
  const connected = isAdmin && !loading && !error && Boolean(license.serverId);
  const { monitoring } = useLicenseMonitoring(selectedRemoteNode || 'local', {
    enabled: connected,
  });

  let view: View | undefined;
  if (offer.visible) {
    view = {
      on: false,
      detail: [FREE_VALUE, PAID_VALUE],
      action: { label: 'Connect to Dagu Cloud', to: MONITORING_PATH },
    };
  } else if (connected && monitoring) {
    switch (monitoring.level) {
      case LicenseMonitoringLevel.off:
        view = {
          on: false,
          detail: [
            'This server reports nothing to Dagu Cloud, so Dagu Cloud sends no alerts.',
          ],
          action: { label: 'Turn on', to: MONITORING_PATH },
        };
        break;
      case LicenseMonitoringLevel.health:
        view = {
          on: true,
          detail: [
            'Alerts when this server goes down. Report run status to also get failed workflows.',
          ],
          action: { label: 'Change', to: MONITORING_PATH },
        };
        break;
      default:
        view = {
          on: true,
          detail: hasActiveLicense(license)
            ? [PAID_ALERTS]
            : [FREE_ALERTS, PAID_VALUE],
          action: { label: 'Manage alerts', href: consoleAlertsURL(license) },
        };
    }
  }
  if (!view) return null;

  return (
    <section
      aria-labelledby={headingId}
      className={cn(
        'flex flex-wrap items-center gap-x-3 gap-y-2 rounded-lg border border-border bg-card px-3 py-2.5',
        className
      )}
    >
      <Cloud
        className="h-4 w-4 shrink-0 text-muted-foreground"
        aria-hidden="true"
      />
      <div className="min-w-0 flex-1 basis-72">
        <h2
          id={headingId}
          className="flex items-center gap-2 text-sm font-medium"
        >
          {ts('Dagu Cloud alerts')}
          <Badge variant={view.on ? 'success' : 'default'}>
            {ts(view.on ? 'On' : 'Off')}
          </Badge>
        </h2>
        <p className="text-xs text-muted-foreground">
          {view.detail.map((sentence) => ts(sentence)).join(' ')}
        </p>
      </div>
      <Button asChild size="sm" variant="outline">
        {'to' in view.action ? (
          <Link to={view.action.to}>{ts(view.action.label)}</Link>
        ) : (
          <a href={view.action.href} target="_blank" rel="noopener noreferrer">
            {ts(view.action.label)}
            <ExternalLink aria-hidden="true" />
          </a>
        )}
      </Button>
      {offer.visible && (
        <button
          type="button"
          onClick={offer.dismiss}
          className="shrink-0 rounded p-0.5 text-muted-foreground hover:text-foreground"
          aria-label={ts('Dismiss')}
        >
          <X className="h-4 w-4" />
        </button>
      )}
    </section>
  );
}
