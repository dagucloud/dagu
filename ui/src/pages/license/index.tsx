import { SigningKeys } from '@/features/identities/SigningKeys';
import { useContext, useEffect, useRef, useState } from 'react';
import { useLocation } from 'react-router-dom';
import { ExternalLink } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import Title from '@/components/ui/title';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { MonitoringDialog } from '@/components/MonitoringDialog';
import { ConnectSection } from './ConnectSection';
import { FeatureList } from './FeatureList';
import { CalloutLink, LicenseAlerts, LicenseCallout } from './LicenseAlerts';
import { LicenseOverview } from './LicenseOverview';
import { AuditSection } from './AuditSection';
import { MonitoringSection } from './MonitoringSection';
import { RemoteAccessSection } from './RemoteAccessSection';
import { useLicenseConnect } from './useLicenseConnect';
import { AppBarContext } from '@/contexts/AppBarContext';
import { LicenseContext } from '@/contexts/LicenseContext';
import type { LicenseStatus } from '@/contexts/ConfigContext';
import { useClient } from '@/hooks/api';
import { useLicenseState } from '@/hooks/useLicense';
import { useLicenseMonitoring } from '@/hooks/useLicenseMonitoring';
import { useLicenseRemoteAccess } from '@/hooks/useLicenseRemoteAccess';
import {
  LicenseConnectStatusState,
  LicenseMonitoringLevel,
} from '@/api/v1/schema';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import {
  consoleAlertsURL,
  consoleBaseURL,
  hasActiveLicense,
  hasLicense,
  isFreeLicense,
  isLicenseManagedByEnv,
  licenseLink,
} from '@/lib/license';

/** How often the time of the last report is refreshed. */
const MONITORING_REFRESH_MS = 30_000;

/** How often the state of the remote access connection is refreshed. */
const REMOTE_ACCESS_REFRESH_MS = 10_000;

/** Explains how to stop using a license that Dagu loads again on restart. */
const restartNotes: Record<string, string> = {
  config:
    'license.key in the config file activates this license again when Dagu restarts. Remove it to stop using the license.',
  file: 'The license file is loaded again when Dagu restarts. Remove it to stop using the license.',
};

/**
 * The server's plan and its connection to Dagu Cloud. A wide page shows what
 * Dagu Cloud does for the server beside what the plan holds.
 */
export default function LicensePage() {
  const { license, loading, error: statusError, now } = useLicenseState();
  const { mutate } = useContext(LicenseContext)!;
  const { selectedRemoteNode, setTitle } = useContext(AppBarContext);
  const remoteNode = selectedRemoteNode || 'local';
  const client = useClient();
  const { t, ts } = useI18n();
  const { hash, key: locationKey } = useLocation();
  const [key, setKey] = useState('');
  const [keyOpen, setKeyOpen] = useState(false);
  const [pendingAction, setPendingAction] = useState<
    'activate' | 'deactivate' | null
  >(null);
  const [showDeactivateConfirm, setShowDeactivateConfirm] = useState(false);
  const [activateError, setActivateError] = useState<string | null>(null);
  const [deactivateError, setDeactivateError] = useState<string | null>(null);
  const [notice, setNotice] = useState<{
    text: string;
    releaseFailed?: boolean;
  } | null>(null);
  const connect = useLicenseConnect(remoteNode);
  const granted = connect.status?.state === LicenseConnectStatusState.granted;
  const { clear: clearConnect } = connect;
  // Only a license that checks in with Dagu Console can report to it.
  const online = !loading && !statusError && Boolean(license.serverId);
  // The offer to connect shows a level that the configuration sets.
  const offersConnect =
    !loading &&
    !statusError &&
    license.community &&
    !isLicenseManagedByEnv(license);
  const monitoring = useLicenseMonitoring(remoteNode, {
    enabled: online || offersConnect,
    refreshInterval: online ? MONITORING_REFRESH_MS : 0,
  });
  const { refresh: refreshMonitoring } = monitoring;
  const remoteAccess = useLicenseRemoteAccess(remoteNode, {
    enabled: online || offersConnect,
    refreshInterval: online ? REMOTE_ACCESS_REFRESH_MS : 0,
  });
  const [choosingLevel, setChoosingLevel] = useState(false);
  // Set while a Dagu Console page opened from here may change the plan.
  const consoleOpened = useRef(false);

  useEffect(() => {
    setTitle(t('navigation.license'));
  }, [setTitle, t]);

  // A visit to #remote-access asks for MCP clients: on a server not yet
  // connected, the offer to connect lands with them and the trial chosen.
  const mcpRequested = hash === '#remote-access';

  // Each visit to #activate, even a repeated one, opens the key form, which
  // takes focus, in view. A visit to #monitoring or #remote-access waits for
  // its section, which appears once the license status is known. Leaving
  // them forgets the last visit, since history can return to its entry while
  // this page stays.
  const handledVisit = useRef<string | null>(null);
  useEffect(() => {
    if (
      hash !== '#activate' &&
      hash !== '#monitoring' &&
      hash !== '#remote-access'
    ) {
      handledVisit.current = null;
      return;
    }
    // A server not yet connected turns remote access on as it connects.
    const id =
      hash === '#remote-access' && !online ? 'monitoring' : hash.slice(1);
    const target = document.getElementById(id);
    if (!target || handledVisit.current === locationKey) return;
    handledVisit.current = locationKey;
    if (hash === '#activate') setKeyOpen(true);
    target.scrollIntoView({ block: 'start' });
  }, [hash, locationKey, loading, statusError, online]);

  useEffect(() => {
    if (!granted) return;
    // Handle each approval once, even if this effect runs again later.
    clearConnect();
    setActivateError(null);
    setDeactivateError(null);
    void mutate().then(async (next) => {
      setNotice({
        text:
          next && hasLicense(next)
            ? next.workspace
              ? ts('Connected to {workspace}.', { workspace: next.workspace })
              : ts('Connected to Dagu Cloud.')
            : ts('License status updated.'),
      });
      if (!next?.serverId) return;
      try {
        const { data } = await client.GET('/license/monitoring', {
          params: { query: { remoteNode } },
        });
        // Replaces the status read before connecting, which the level chosen
        // when connecting has changed.
        if (data) void refreshMonitoring(data, { revalidate: false });
      } catch {
        // The next refresh reads it.
      }
    });
  }, [
    granted,
    clearConnect,
    mutate,
    ts,
    client,
    remoteNode,
    refreshMonitoring,
  ]);

  // A plan changed in Dagu Console, as when a trial started there, shows as
  // soon as the person comes back from it: to this tab, or to this window
  // from Console in another.
  useEffect(() => {
    if (!online) return;
    const onReturn = () => {
      if (document.hidden || !consoleOpened.current) return;
      consoleOpened.current = false;
      client
        .POST('/license/refresh', { params: { query: { remoteNode } } })
        .then(({ data }) => {
          if (data) void mutate(data, { revalidate: false });
        })
        .catch(() => undefined);
    };
    document.addEventListener('visibilitychange', onReturn);
    window.addEventListener('focus', onReturn);
    return () => {
      document.removeEventListener('visibilitychange', onReturn);
      window.removeEventListener('focus', onReturn);
    };
  }, [online, client, remoteNode, mutate]);

  async function handleActivate(e: React.FormEvent) {
    e.preventDefault();
    if (!key.trim()) return;
    setPendingAction('activate');
    setActivateError(null);
    setNotice(null);
    try {
      const next = await mutate(
        async () => {
          const { error: apiError } = await client.POST('/license/activate', {
            params: { query: { remoteNode } },
            body: { key: key.trim() },
          });
          if (apiError)
            throw new Error(apiError.message || ts('Activation failed'));
          const status = await client.GET('/license/status', {
            params: { query: { remoteNode } },
          });
          if (!status.data) throw new Error(ts('License status unavailable'));
          return status.data;
        },
        { revalidate: true }
      );
      setKey('');
      setKeyOpen(false);
      setNotice({
        text:
          next && hasLicense(next)
            ? ts('License activated.')
            : ts('License status updated.'),
      });
    } catch (err) {
      setActivateError(
        err instanceof Error ? err.message : ts('Activation failed')
      );
    } finally {
      setPendingAction(null);
    }
  }

  async function handleDeactivate() {
    setShowDeactivateConfirm(false);
    setPendingAction('deactivate');
    setDeactivateError(null);
    setNotice(null);
    const disconnecting = connectedToConsole;
    let releaseFailed = false;
    try {
      await mutate(
        async () => {
          const { data, error: apiError } = await client.POST(
            '/license/deactivate',
            { params: { query: { remoteNode } } }
          );
          if (apiError)
            throw new Error(apiError.message || ts('Deactivation failed'));
          releaseFailed = Boolean(data?.releaseFailed);
          return {
            valid: false,
            plan: '',
            features: [],
            expiry: '',
            gracePeriod: false,
            graceEndsAt: '',
            community: true,
            source: '',
            warningCode: '',
            error: '',
          } satisfies LicenseStatus;
        },
        { revalidate: true }
      );
      setNotice(
        releaseFailed
          ? {
              text: ts(
                'Disconnected here, but Dagu Console could not be reached. Disconnect this server in Dagu Console to free its slot.'
              ),
              releaseFailed,
            }
          : {
              text: ts(
                disconnecting
                  ? 'Disconnected. Running in community mode.'
                  : 'License deactivated. Running in community mode.'
              ),
            }
      );
    } catch (err) {
      setDeactivateError(
        err instanceof Error ? err.message : ts('Deactivation failed')
      );
    } finally {
      setPendingAction(null);
    }
  }

  const known = !loading && !statusError;
  const usesCloud = offersConnect || online;
  const via = license.connectedVia;
  const connectedToConsole = via === 'console' || via === 'key';
  const managedByEnv = isLicenseManagedByEnv(license);
  const free = isFreeLicense(license);
  const restartNote = via ? restartNotes[via] : undefined;
  const consoleHref = license.consoleUrl || licenseLink('manage', 'plan-page');
  const busy = Boolean(pendingAction);
  const remoteAccessPlan = free
    ? 'free'
    : hasActiveLicense(license)
      ? license.plan === 'trial'
        ? 'trial'
        : 'paid'
      : undefined;

  return (
    <div className="@container flex flex-col gap-4 pb-8">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <Title>{t('navigation.license')}</Title>
          <p className="text-sm text-muted-foreground">
            {ts(
              'License, Dagu Cloud connection, monitoring, and remote MCP for this server.'
            )}
          </p>
        </div>
        {known && !license.community && (
          <div className="flex flex-wrap items-center gap-2">
            {free && (
              <Button asChild size="sm" variant="outline">
                <a
                  href={consoleHref}
                  target="_blank"
                  rel="noopener noreferrer"
                  onClick={() => (consoleOpened.current = true)}
                >
                  {ts('Start free trial')}
                </a>
              </Button>
            )}
            <Button asChild size="sm" variant="outline">
              <a
                href={consoleHref}
                target="_blank"
                rel="noopener noreferrer"
                onClick={() => (consoleOpened.current = true)}
              >
                <ExternalLink className="h-3.5 w-3.5" />
                {ts('Manage in Dagu Console')}
              </a>
            </Button>
          </div>
        )}
      </div>

      {notice &&
        (notice.releaseFailed ? (
          <LicenseCallout
            tone="warning"
            title={ts('Disconnected')}
            action={
              <CalloutLink href={licenseLink('manage', 'plan-page')}>
                {ts('Open Dagu Console')}
              </CalloutLink>
            }
          >
            {notice.text}
          </LicenseCallout>
        ) : (
          <p role="status" className="text-sm text-muted-foreground">
            {notice.text}
          </p>
        ))}
      {statusError ? (
        <LicenseCallout
          tone="warning"
          title={ts('License status unavailable')}
          action={
            <Button size="sm" variant="outline" onClick={() => void mutate()}>
              {ts('Retry')}
            </Button>
          }
        />
      ) : (
        known && (
          <LicenseAlerts
            license={license}
            now={now}
            consoleHref={consoleHref}
          />
        )
      )}
      {loading && (
        <p role="status" className="text-sm text-muted-foreground">
          {ts('Checking license…')}
        </p>
      )}

      {/* What Dagu Cloud does for this server, beside what its plan holds. */}
      <div
        className={cn(
          'grid items-start gap-4',
          usesCloud && '@5xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]'
        )}
      >
        {usesCloud && (
          <div className="flex min-w-0 flex-col gap-4">
            {offersConnect && (
              <ConnectSection
                connect={connect}
                monitoring={monitoring.monitoring}
                remoteAccess={remoteAccess.remoteAccess}
                disabled={busy}
                mcpRequested={mcpRequested}
              />
            )}

            {online && (
              <MonitoringSection
                monitoring={monitoring.monitoring}
                now={now}
                loadError={Boolean(monitoring.error)}
                onRetry={() => void monitoring.refresh()}
                onChoose={() => setChoosingLevel(true)}
                onTurnOff={() =>
                  monitoring.setLevel(LicenseMonitoringLevel.off)
                }
                alertsURL={consoleAlertsURL(license)}
                alertChannels={hasActiveLicense(license)}
              />
            )}
            {online && <AuditSection monitoring={monitoring.monitoring} />}
            {online && (
              <RemoteAccessSection
                remoteAccess={remoteAccess.remoteAccess}
                remoteNode={remoteNode}
                consoleURL={consoleBaseURL(license)}
                plan={remoteAccessPlan}
                trialEndsAt={
                  license.plan === 'trial' ? license.expiry : undefined
                }
                trialURL={consoleHref}
                onOpenTrial={() => (consoleOpened.current = true)}
                showActivity={license.features.includes('audit')}
                loadError={Boolean(remoteAccess.error)}
                onRetry={() => void remoteAccess.refresh()}
                onChange={remoteAccess.update}
              />
            )}
          </div>
        )}
        <div className="flex min-w-0 flex-col gap-4">
          {known && (
            <LicenseOverview
              license={license}
              remoteNode={remoteNode}
              busy={busy}
            />
          )}
          {known && <FeatureList license={license} />}

          <section
            id="activate"
            className="card-obsidian p-4 space-y-3 scroll-mt-4"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="min-w-0 flex-1 space-y-1">
                <h2 className="text-sm font-medium">{ts('License key')}</h2>
                <p className="text-xs text-muted-foreground">
                  {ts('Enter a server key or license key from Dagu Console.')}
                </p>
              </div>
              {!keyOpen && (
                <Button
                  size="sm"
                  variant="outline"
                  aria-expanded={false}
                  aria-controls="license-key-form"
                  onClick={() => setKeyOpen(true)}
                >
                  {ts(
                    license.community
                      ? 'Use a license key'
                      : 'Use a different license key'
                  )}
                </Button>
              )}
            </div>
            {keyOpen && (
              <form
                id="license-key-form"
                onSubmit={handleActivate}
                className="flex flex-wrap gap-2"
              >
                <Input
                  type="password"
                  autoComplete="off"
                  autoFocus
                  value={key}
                  onChange={(e) => setKey(e.target.value)}
                  placeholder="DAGU-XXXX-XXXX-XXXX-XXXX"
                  className="font-mono text-sm h-8 min-w-0 flex-1 basis-60"
                  aria-label={ts('License key')}
                  disabled={busy}
                />
                <div className="flex gap-2">
                  <Button
                    type="submit"
                    size="sm"
                    variant="primary"
                    className="h-8"
                    disabled={busy || !key.trim()}
                  >
                    {ts(
                      pendingAction === 'activate'
                        ? 'Activating...'
                        : 'Activate'
                    )}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="h-8"
                    disabled={busy}
                    onClick={() => {
                      setKeyOpen(false);
                      setKey('');
                      setActivateError(null);
                    }}
                  >
                    {ts('Cancel')}
                  </Button>
                </div>
              </form>
            )}
            {activateError && (
              <p role="alert" className="text-sm text-destructive">
                {activateError}
              </p>
            )}
          </section>
          {known && !license.community && (
            <section
              className="rounded-lg border border-destructive/30 bg-card p-4 shadow-sm space-y-3 dark:shadow-none"
              aria-labelledby="license-danger-zone"
            >
              <h2 id="license-danger-zone" className="text-sm font-medium">
                {ts('Danger zone')}
              </h2>
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="min-w-0 flex-1 space-y-1">
                  <p className="text-sm font-medium">
                    {ts(
                      connectedToConsole
                        ? 'Disconnect this server'
                        : 'Deactivate License'
                    )}
                  </p>
                  <p className="text-xs text-muted-foreground">
                    {managedByEnv ? (
                      ts(
                        'This license is configured via an environment variable (DAGU_LICENSE or DAGU_LICENSE_KEY). To deactivate, remove the environment variable and restart Dagu.'
                      )
                    ) : (
                      <>
                        {ts(
                          connectedToConsole
                            ? 'Disconnecting frees this server’s slot in Dagu Console and returns it to community mode.'
                            : 'Remove the license from this machine and return to community mode.'
                        )}
                        {restartNote && <> {ts(restartNote)}</>}
                      </>
                    )}
                  </p>
                </div>
                {!managedByEnv && (
                  <Button
                    variant="destructive"
                    size="sm"
                    disabled={busy}
                    onClick={() => setShowDeactivateConfirm(true)}
                  >
                    {connectedToConsole
                      ? ts(
                          pendingAction === 'deactivate'
                            ? 'Disconnecting...'
                            : 'Disconnect'
                        )
                      : ts(
                          pendingAction === 'deactivate'
                            ? 'Deactivating...'
                            : 'Deactivate License'
                        )}
                  </Button>
                )}
              </div>
              {deactivateError && (
                <p role="alert" className="text-sm text-destructive">
                  {deactivateError}
                </p>
              )}
            </section>
          )}
        </div>
      </div>

      {/* Connecting the server above changes what this section shows. */}
      <SigningKeys
        key={license.serverId}
        connected={Boolean(license.serverId)}
      />

      <MonitoringDialog
        open={choosingLevel}
        level={monitoring.monitoring?.level}
        onSave={async (level) => {
          await monitoring.setLevel(level);
          setChoosingLevel(false);
        }}
        onCancel={() => setChoosingLevel(false)}
      />
      <ConfirmModal
        title={ts(
          connectedToConsole ? 'Disconnect this server' : 'Deactivate License'
        )}
        buttonText={ts(connectedToConsole ? 'Disconnect' : 'Deactivate')}
        visible={showDeactivateConfirm}
        dismissModal={() => setShowDeactivateConfirm(false)}
        onSubmit={handleDeactivate}
      >
        <p className="text-sm">
          {ts(
            free
              ? 'Dagu Console stops monitoring this server, and its free slot becomes available to another server.'
              : connectedToConsole
                ? 'Paid features become unavailable on this server and its slot in Dagu Console is freed for another server. Existing API keys remain active.'
                : 'This will deactivate the license on this server. Paid features will become unavailable. Existing API keys remain active.'
          )}
        </p>
      </ConfirmModal>
    </div>
  );
}
