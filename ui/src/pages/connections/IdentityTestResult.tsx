// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionIdentityScope,
  type ConnectionProviderName,
  type components,
} from '@/api/v1/schema';
import { useI18n } from '@/i18n/I18nProvider';
import { CheckCircle2, Info, XCircle } from 'lucide-react';
import React from 'react';
import { PROVIDER_LABELS } from './shared';

type ConnectionProbe = components['schemas']['ConnectionProbe'];
type IdentityTest = components['schemas']['ConnectionIdentityTest'];

/**
 * The test of an identity connection: what the provider answered to the
 * token that the server minted, the claims of that token, and what the
 * provider must hold. scope is that of the connection.
 */
export function IdentityTestResult({
  provider,
  scope,
  probe,
  test,
}: {
  provider: ConnectionProviderName;
  scope: ConnectionIdentityScope;
  probe: ConnectionProbe;
  test: IdentityTest;
}): React.ReactElement {
  const { ts } = useI18n();
  const claims = [
    [ts('Issuer (iss)'), test.issuer],
    [ts('Subject (sub)'), test.subject],
    [ts('Audience (aud)'), test.audience],
  ] as const;
  return (
    <div className="space-y-3">
      <div className="flex items-start gap-2">
        {!probe.ok ? (
          <XCircle className="mt-0.5 h-4 w-4 shrink-0 text-destructive" />
        ) : test.principal ? (
          <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-success" />
        ) : (
          <Info className="mt-0.5 h-4 w-4 shrink-0 text-muted-foreground" />
        )}
        <span className="min-w-0">
          <span className="font-medium">{PROVIDER_LABELS[provider]}</span>
          {!probe.ok && (
            <>
              {' · '}
              <span>{ts('The test failed.')}</span>
            </>
          )}
          <span className="block whitespace-normal break-words text-muted-foreground">
            {!probe.ok
              ? probe.error
              : test.principal
                ? ts('Accepted as {principal}', { principal: test.principal })
                : // Only the relying party of an oidc identity can say
                  // whether it accepts the token.
                  ts('The token was minted, and no provider checked it.')}
          </span>
        </span>
      </div>
      {!probe.ok && scope === ConnectionIdentityScope.dag && (
        <p className="rounded-md bg-warning/10 p-2 text-xs">
          {ts(
            'If the provider refused the token, the trust can still be right. The token names this test, not a DAG, and a provider that trusts one DAG refuses it. Run the DAG to check its trust.'
          )}
        </p>
      )}
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
        {claims.map(([label, value]) => (
          <React.Fragment key={label}>
            <dt className="text-muted-foreground">{label}</dt>
            <dd className="min-w-0 break-all">
              <code className="text-xs">{value}</code>
            </dd>
          </React.Fragment>
        ))}
        <dt className="text-muted-foreground">{ts('Needed trust')}</dt>
        <dd className="min-w-0 whitespace-normal break-words">{test.trust}</dd>
      </dl>
      {test.notes.length > 0 && (
        <ul className="list-disc space-y-1 pl-5 text-xs text-muted-foreground">
          {test.notes.map((note) => (
            <li key={note} className="whitespace-normal break-words">
              {note}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
