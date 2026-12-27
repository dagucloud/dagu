// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The card that shows how far an update of Dagu Desktop is, in the stack of
 * the notifications of its window. One card goes through the stages: the
 * check, the download, the restart that installs it, and what came of it.
 *
 * @module components
 */
import { AlertCircle, ArrowUpCircle, Check, Download, X } from 'lucide-react';
import * as React from 'react';
import { createPortal } from 'react-dom';
import { Button } from '@/components/ui/button';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { getNotificationRoot } from '@/components/ui/notification-root';
import { Spinner } from '@/components/ui/spinner';
import { useDesktopUpdate } from '@/hooks/useDesktopUpdate';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';
import { desktopBridge, type DesktopUpdate } from '@/lib/desktopSession';
import { formatBytes } from '@/lib/formatBytes';
import { hasUnsavedEdits } from '@/lib/unsavedEdits';
import { cn } from '@/lib/utils';

const RELEASE_URL = 'https://github.com/dagucloud/dagu/releases/tag/v';
const UP_TO_DATE_DISMISS_MS = 5000;

function updateApp() {
  void desktopBridge()
    ?.updateApp?.()
    .catch(() => {});
}

function tryAgain() {
  void desktopBridge()
    ?.showUpdate?.()
    .catch(() => {});
}

function dismiss() {
  void desktopBridge()
    ?.dismissUpdate?.()
    .catch(() => {});
}

export function DesktopUpdateCard() {
  const update = useDesktopUpdate();
  if (!update) return null;
  const content = update.shown ? (
    <Stage update={update} />
  ) : update.updatedTo ? (
    <Updated version={update.updatedTo} />
  ) : null;
  return content && createPortal(content, getNotificationRoot());
}

function Stage({ update }: { update: DesktopUpdate }) {
  const { ts } = useI18n();
  switch (update.stage) {
    case 'idle':
      return null;
    case 'checking':
      return (
        <Card
          icon={<Spinner className="size-4 text-muted-foreground" />}
          title={ts('Checking for updates…')}
          dismissLabel={ts('Hide')}
        />
      );
    case 'downloading':
      return (
        <Card
          icon={<Download className="size-4 text-info" />}
          title={ts('Downloading Dagu Desktop {version}', {
            version: update.version,
          })}
          dismissLabel={ts('Hide')}
        >
          <DownloadProgress
            downloaded={update.downloadedBytes}
            total={update.totalBytes}
          />
        </Card>
      );
    case 'ready':
      return <ReadyToRestart version={update.version} />;
    case 'installing':
      return (
        <Card
          icon={<Spinner className="size-4 text-info" />}
          title={ts('Installing Dagu Desktop {version}…', {
            version: update.version,
          })}
        >
          <I18nText text="Dagu Desktop restarts by itself when it is done." />
        </Card>
      );
    case 'upToDate':
      return <UpToDate version={update.version} />;
    case 'failed':
      return (
        <Card
          urgent
          icon={<AlertCircle className="size-4 text-destructive" />}
          title={ts('Dagu Desktop was not updated')}
          dismissLabel={ts('Dismiss')}
        >
          <p className="break-words">{update.message}</p>
          <div className="mt-3">
            <Button size="sm" onClick={tryAgain}>
              <I18nText text="Try again" />
            </Button>
          </div>
        </Card>
      );
  }
}

/** Shows the bytes of a download, and the share of them when total is known. */
function DownloadProgress({
  downloaded,
  total,
}: {
  downloaded: number;
  total: number | null;
}) {
  const { ts } = useI18n();
  const percent = total
    ? Math.min(100, Math.floor((downloaded * 100) / total))
    : undefined;
  return (
    <>
      <div
        role="progressbar"
        aria-label={ts('Download progress')}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={percent}
        className="mt-1 h-1.5 overflow-hidden rounded-full bg-muted"
      >
        <div
          className="h-full rounded-full bg-primary-fill transition-[width] duration-300 ease-out motion-reduce:transition-none"
          style={{ width: `${percent ?? 0}%` }}
        />
      </div>
      <div className="mt-1.5 flex justify-between text-xs tabular-nums">
        <span>{percent !== undefined && `${percent}%`}</span>
        <span>
          {total
            ? `${formatBytes(downloaded, 0)} / ${formatBytes(total, 0)}`
            : downloaded > 0 && formatBytes(downloaded, 0)}
        </span>
      </div>
    </>
  );
}

/** Offers the restart, which asks first when it would lose edits. */
function ReadyToRestart({ version }: { version: string }) {
  const { ts } = useI18n();
  const [confirming, setConfirming] = React.useState(false);
  return (
    <>
      <Card
        icon={<ArrowUpCircle className="size-4 text-primary" />}
        title={ts('Dagu Desktop {version} is ready', { version })}
      >
        <I18nText text="Restart to update. Runs in progress keep running." />{' '}
        <WhatsNew version={version} />
        <div className="mt-3 flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="primary"
            onClick={() =>
              hasUnsavedEdits() ? setConfirming(true) : updateApp()
            }
          >
            <I18nText text="Restart to update" />
          </Button>
          <Button size="sm" variant="ghost" onClick={dismiss}>
            <I18nText text="Later" />
          </Button>
        </div>
      </Card>
      <I18nProps>
        <ConfirmModal
          title="Restart to update"
          buttonText="Discard and restart"
          initialFocus="cancel"
          visible={confirming}
          dismissModal={() => setConfirming(false)}
          onSubmit={() => {
            setConfirming(false);
            updateApp();
          }}
        >
          <I18nText text="This page has unsaved changes. The restart discards them." />
        </ConfirmModal>
      </I18nProps>
    </>
  );
}

/** Goes away by itself, since it leaves the user nothing to do. */
function UpToDate({ version }: { version: string }) {
  const { ts } = useI18n();
  React.useEffect(() => {
    const timer = window.setTimeout(dismiss, UP_TO_DATE_DISMISS_MS);
    return () => window.clearTimeout(timer);
  }, []);
  return (
    <Card
      icon={<Check className="size-4 text-success" />}
      title={ts('Dagu Desktop is up to date')}
      dismissLabel={ts('Dismiss')}
    >
      {ts('Version {version}', { version })}
    </Card>
  );
}

function Updated({ version }: { version: string }) {
  const { ts } = useI18n();
  return (
    <Card
      icon={<Check className="size-4 text-success" />}
      title={ts('Dagu Desktop was updated to {version}', { version })}
      dismissLabel={ts('Dismiss')}
    >
      <WhatsNew version={version} />
    </Card>
  );
}

function WhatsNew({ version }: { version: string }) {
  return (
    <a
      href={`${RELEASE_URL}${version}`}
      target="_blank"
      rel="noopener noreferrer"
      className="whitespace-nowrap font-medium text-primary hover:underline"
    >
      <I18nText text="What's new" />
    </a>
  );
}

/** The frame of every stage, with a dismiss button when it has a label. */
function Card({
  icon,
  title,
  urgent = false,
  dismissLabel,
  children,
}: {
  icon: React.ReactNode;
  title: string;
  urgent?: boolean;
  dismissLabel?: string;
  children?: React.ReactNode;
}) {
  return (
    <div
      data-testid="desktop-update"
      className={cn(
        'pointer-events-auto relative flex items-start gap-3 rounded-lg border border-border bg-card px-4 py-3 text-sm text-card-foreground shadow-lg animate-in fade-in slide-in-from-bottom-2 duration-200 motion-reduce:animate-none',
        dismissLabel && 'pr-11'
      )}
    >
      <span aria-hidden="true" className="mt-0.5 shrink-0">
        {icon}
      </span>
      <div className="min-w-0 flex-1">
        {/* A screen reader hears each stage, and not each percent. */}
        <div role={urgent ? 'alert' : 'status'} className="font-medium">
          {title}
        </div>
        {children && (
          <div className="mt-1 text-muted-foreground">{children}</div>
        )}
      </div>
      {dismissLabel && (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={dismissLabel}
          className="absolute right-2 top-2"
          onClick={dismiss}
        >
          <X className="h-4 w-4" />
        </Button>
      )}
    </div>
  );
}
