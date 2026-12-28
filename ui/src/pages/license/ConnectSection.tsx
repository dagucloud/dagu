// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useId, useState } from 'react';
import { ExternalLink, Loader2 } from 'lucide-react';
import {
  LicenseConnectStatusState,
  LicenseMonitoringLevel,
  LicenseRemoteAccessLevel,
} from '@/api/v1/schema';
import {
  ReportingChoices,
  type ReportingLevel,
} from '@/components/MonitoringDialog';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { useClock } from '@/hooks/useClock';
import type { LicenseMonitoring } from '@/hooks/useLicenseMonitoring';
import type { LicenseRemoteAccess } from '@/hooks/useLicenseRemoteAccess';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { monitoringLevelLabels, remoteMCPRoleLabels } from '@/lib/license';
import { LicenseCallout } from './LicenseAlerts';
import {
  DEFAULT_REMOTE_ACCESS_LEVEL,
  RemoteAccessChoices,
  type OnLevel,
} from './RemoteAccessSection';
import type { useLicenseConnect } from './useLicenseConnect';

function Countdown({ expiresAt }: { expiresAt?: string }) {
  const { ts } = useI18n();
  const valid = !!expiresAt && dayjs(expiresAt).isValid();
  // The text is the snapshot of the shared clock: a render when it changes.
  const time = useClock(valid ? 1000 : null, (now) => {
    if (!valid) return '';
    const seconds = Math.max(0, dayjs(expiresAt).diff(dayjs(now), 'second'));
    return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
  });
  if (!valid) return null;
  return (
    <span className="text-xs text-muted-foreground">
      {ts('Expires in {time}', { time })}
    </span>
  );
}

/** A checkbox whose label is followed by a line on what it does. */
function CheckboxOption({
  checked,
  disabled,
  onChange,
  label,
  note,
}: {
  checked: boolean;
  disabled: boolean;
  onChange: (checked: boolean) => void;
  label: string;
  note: string;
}) {
  const noteId = useId();
  return (
    <div className="space-y-0.5">
      <label className="flex items-center gap-2 text-sm">
        <Checkbox
          checked={checked}
          disabled={disabled}
          onCheckedChange={(value) => onChange(value === true)}
          aria-describedby={noteId}
        />
        {label}
      </label>
      <p id={noteId} className="max-w-2xl pl-6 text-xs text-muted-foreground">
        {note}
      </p>
    </div>
  );
}

/**
 * Shows a request to connect the selected server to Dagu Console while it
 * waits for approval, or why the last request failed with a way to retry.
 * Otherwise it offers to connect the server so that Dagu Console monitors it
 * for free, reporting from the moment it connects at the level chosen here,
 * or at the level the configuration sets, optionally to let MCP clients use
 * it through Dagu Cloud at a chosen level, which needs a plan or a trial, and
 * to start the trial of paid features in the same approval: always with
 * remote MCP, and otherwise unless declined.
 */
export function ConnectSection({
  connect,
  monitoring,
  remoteAccess,
  disabled,
  mcpRequested = false,
}: {
  connect: ReturnType<typeof useLicenseConnect>;
  /** What the server reports; unknown while loading or unavailable. */
  monitoring?: LicenseMonitoring;
  /** How far MCP calls may go; unknown while loading or unavailable. */
  remoteAccess?: LicenseRemoteAccess;
  disabled: boolean;
  /**
   * Whether MCP clients, and the trial they need, start out chosen, as when a
   * page asked for remote access.
   */
  mcpRequested?: boolean;
}) {
  const { ts } = useI18n();
  const {
    status,
    connectUrl,
    starting,
    error,
    failure,
    popupBlocked,
    start,
    retry,
    cancel,
  } = connect;
  const [report, setReport] = useState<ReportingLevel>(
    LicenseMonitoringLevel.errors
  );
  const [trial, setTrial] = useState(true);
  const [mcp, setMCP] = useState(mcpRequested);
  const [mcpLevel, setMCPLevel] = useState<OnLevel>(
    DEFAULT_REMOTE_ACCESS_LEVEL
  );
  useEffect(() => {
    if (mcpRequested) setMCP(true);
  }, [mcpRequested]);
  // A level an administrator chose before, as on a server that connected
  // earlier, stays chosen.
  const chosen =
    monitoring?.chosen && monitoring.level !== LicenseMonitoringLevel.off
      ? monitoring.level
      : undefined;
  useEffect(() => {
    if (chosen) setReport(chosen);
  }, [chosen]);
  const pending = status?.state === LicenseConnectStatusState.pending;
  const configured = monitoring?.configured ? monitoring.level : undefined;
  const accessConfigured = remoteAccess?.levelConfigured
    ? remoteAccess.level
    : undefined;
  // Dagu Cloud refuses remote MCP without a plan or a trial, so choosing it
  // starts the trial.
  const trialRequired = accessConfigured
    ? accessConfigured !== LicenseRemoteAccessLevel.off
    : mcp;
  const startsTrial = trial || trialRequired;

  if (failure)
    return (
      <LicenseCallout
        tone="error"
        title={ts('Could not connect to Dagu Cloud')}
        action={
          <Button
            size="sm"
            variant="outline"
            disabled={disabled || starting}
            onClick={() => void retry()}
          >
            {starting && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
            {ts('Try again')}
          </Button>
        }
      >
        {failure}
      </LicenseCallout>
    );
  if (!pending)
    return (
      <section
        id="monitoring"
        className="card-obsidian p-4 space-y-3 scroll-mt-4"
        aria-labelledby="license-free-monitoring"
      >
        <div className="space-y-1">
          <h2 id="license-free-monitoring" className="text-sm font-medium">
            {ts('Connect to Dagu Cloud')}
          </h2>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Watches this server from outside and alerts you when it goes down or a workflow fails. Free for up to 3 servers.'
            )}{' '}
            {ts(
              "A paid plan or a trial adds alerts when a scheduled run doesn't start or runs too long, and shows all your servers in one place."
            )}
          </p>
        </div>
        {configured ? (
          <div className="space-y-1">
            <p className="flex flex-wrap gap-x-2 text-sm">
              <span className="text-muted-foreground">{ts('Reports')}</span>
              <span>{ts(monitoringLevelLabels[configured])}</span>
            </p>
            <p className="text-xs text-muted-foreground">
              {ts(
                'cloud.report in the server configuration sets this. Change it there and restart Dagu.'
              )}
            </p>
          </div>
        ) : (
          <ReportingChoices
            selected={report}
            onSelect={setReport}
            disabled={disabled || starting}
          />
        )}
        {accessConfigured ? (
          <div className="space-y-1">
            <p className="flex flex-wrap gap-x-2 text-sm">
              <span className="text-muted-foreground">{ts('Remote MCP')}</span>
              <span>{ts(remoteMCPRoleLabels[accessConfigured])}</span>
            </p>
            <p className="text-xs text-muted-foreground">
              {ts(
                'cloud.remote_access in the server configuration sets this. Change it there and restart Dagu.'
              )}
            </p>
          </div>
        ) : (
          <div className="space-y-2">
            <CheckboxOption
              checked={mcp}
              disabled={disabled || starting}
              onChange={setMCP}
              label={ts('Remote MCP through Dagu Cloud')}
              note={ts(
                'MCP clients connect to Dagu Cloud with OAuth. Dagu Cloud relays their calls over an outbound connection from this server, so it needs no public IP or open port.'
              )}
            />
            {mcp && (
              <RemoteAccessChoices
                selected={mcpLevel}
                onSelect={setMCPLevel}
                disabled={disabled || starting}
                className="ml-4"
              />
            )}
          </div>
        )}
        <CheckboxOption
          checked={startsTrial}
          disabled={disabled || starting || trialRequired}
          onChange={setTrial}
          label={ts('Start free trial')}
          note={ts(
            trialRequired
              ? 'Required for remote MCP. 14 days, no card needed. Also includes SSO, RBAC, audit logs, incident routing, and CPU, memory, and disk monitoring.'
              : '14 days, no card needed. Includes remote MCP, SSO, RBAC, audit logs, incident routing, and CPU, memory, and disk monitoring.'
          )}
        />
        <div className="flex justify-end">
          <Button
            size="sm"
            variant="primary"
            disabled={disabled || starting}
            onClick={() =>
              void start(
                configured ? undefined : report,
                startsTrial,
                mcp && !accessConfigured ? mcpLevel : undefined
              )
            }
          >
            {starting ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
            ) : (
              <ExternalLink className="h-3.5 w-3.5" />
            )}
            {ts(startsTrial ? 'Connect and start trial' : 'Connect for free')}
          </Button>
        </div>
      </section>
    );
  return (
    <section
      className="card-obsidian p-4 space-y-3"
      aria-labelledby="license-connect"
    >
      <h2 id="license-connect" className="text-sm font-medium">
        {ts('Waiting for approval')}
      </h2>
      <p className="text-sm">
        {ts(
          'Approve this server in Dagu Console. Check that the console shows this code:'
        )}
      </p>
      <p className="font-mono text-lg tracking-widest">{status.code}</p>
      {popupBlocked && (
        <p className="text-sm text-warning">
          {ts(
            'Your browser blocked the new tab. Open Dagu Console to continue.'
          )}
        </p>
      )}
      {error && (
        <p role="alert" className="text-sm text-destructive">
          {error}
        </p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <Button asChild size="sm" variant="primary">
          <a href={connectUrl} target="_blank" rel="noopener noreferrer">
            <ExternalLink className="h-3.5 w-3.5" />
            {ts('Open Dagu Console')}
          </a>
        </Button>
        <Button size="sm" variant="outline" onClick={() => void cancel()}>
          {ts('Cancel')}
        </Button>
        <Countdown expiresAt={status.expiresAt} />
      </div>
    </section>
  );
}
