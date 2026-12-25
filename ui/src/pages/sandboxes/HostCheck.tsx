// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle } from 'lucide-react';
import React from 'react';
import type { components } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { useI18n } from '@/i18n/I18nProvider';
import { CopyableBlock } from './CopyableBlock';
import { HostLoadError } from './HostLoadError';
import type { SandboxHost } from './hosts';

type SandboxHostNeed = components['schemas']['SandboxHostNeed'];

/**
 * The answer of the check of a host: what the host lacks to run a sandbox,
 * with the commands that add it, or the error of the check. Nothing while
 * the host can run one. unsupported tells a host where Dagu never starts a
 * sandbox, whatever it adds. host, set where the page shows more than one
 * host, names the host.
 */
export function HostCheck({
  missing,
  unsupported,
  error,
  onRetry,
  host,
}: {
  missing: SandboxHostNeed[];
  unsupported: boolean;
  error: unknown;
  onRetry: () => void;
  host?: SandboxHost;
}): React.ReactElement | null {
  if (error) {
    return host ? (
      <HostLoadError error={error} host={host.name} onRetry={onRetry} />
    ) : (
      <InlineLoadError error={error} onRetry={onRetry} />
    );
  }
  if (missing.length === 0) return null;
  return (
    <MissingNeeds missing={missing} unsupported={unsupported} host={host} />
  );
}

/**
 * What the host lacks to run a sandbox, with the commands that add it. On a
 * host where Dagu never starts one, nothing that it adds helps.
 */
function MissingNeeds({
  missing,
  unsupported,
  host,
}: {
  missing: SandboxHostNeed[];
  unsupported: boolean;
  host?: SandboxHost;
}): React.ReactElement {
  const { ts } = useI18n();
  let effect = ts(
    'Each sandboxed step fails here until the host has what is missing.'
  );
  if (unsupported) {
    effect = ts('Each sandboxed step fails here.');
  } else if (host && !host.server) {
    effect = ts(
      'Its workers take no sandboxed step until it has what is missing.'
    );
  }
  return (
    <section
      aria-labelledby="sandbox-host-check"
      className="rounded-md border border-warning/30 bg-warning/10 p-3"
    >
      <div className="flex min-w-0 items-start gap-2">
        <AlertTriangle
          className="mt-0.5 h-4 w-4 shrink-0 text-warning"
          aria-hidden="true"
        />
        <div className="min-w-0 flex-1 space-y-2 text-sm">
          <div>
            <h2
              id="sandbox-host-check"
              className="text-sm font-medium text-foreground"
            >
              {host
                ? ts('The host {host} cannot run a sandbox', {
                    host: host.name,
                  })
                : ts('This host cannot run a sandbox')}
            </h2>
            <p className="text-muted-foreground">{effect}</p>
          </div>
          <ul className="space-y-2">
            {missing.map((need) => (
              <li key={need.what} className="space-y-1">
                <div className="break-words text-foreground">{need.what}</div>
                {need.fix && (
                  <CopyableBlock
                    text={need.fix}
                    label={ts('Copy the commands')}
                  />
                )}
              </li>
            ))}
          </ul>
        </div>
      </div>
    </section>
  );
}
