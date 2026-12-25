// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle } from 'lucide-react';
import React from 'react';
import type { components } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { useI18n } from '@/i18n/I18nProvider';
import { CopyableBlock } from './CopyableBlock';

type SandboxHostNeed = components['schemas']['SandboxHostNeed'];

/**
 * The answer of the check of the host: what the host lacks to run a
 * sandbox, with the commands that add it, or the error of the check.
 * Nothing while the host can run one.
 */
export function HostCheck({
  missing,
  error,
  onRetry,
}: {
  missing: SandboxHostNeed[];
  error: unknown;
  onRetry: () => void;
}): React.ReactElement | null {
  if (error) return <InlineLoadError error={error} onRetry={onRetry} />;
  if (missing.length === 0) return null;
  return <MissingNeeds missing={missing} />;
}

/** What the host lacks to run a sandbox, with the commands that add it. */
function MissingNeeds({
  missing,
}: {
  missing: SandboxHostNeed[];
}): React.ReactElement {
  const { ts } = useI18n();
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
              {ts('This host cannot run a sandbox')}
            </h2>
            <p className="text-muted-foreground">
              {ts(
                'Each sandboxed step fails here until the host has what is missing.'
              )}
            </p>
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
