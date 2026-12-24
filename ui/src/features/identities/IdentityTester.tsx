// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CheckCircle2, Info, XCircle } from 'lucide-react';
import React, { useState } from 'react';
import type { components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { fetchWithTimeout } from '@/lib/requestTimeout';
import {
  type IdentityQuery,
  type IdentityRequest,
  useRefreshIdentitySetups,
} from './useIdentitySetup';

type IdentityTest = components['schemas']['IdentityTest'];

/**
 * How long the page waits for a test: the server's longest, an upload of its
 * keys of 5 seconds, a Vault login of 30, and a revocation of 10, and a little
 * more, so the server's answer reaches the page.
 */
const TEST_TIMEOUT_MS = (5 + 30 + 10 + 5) * 1000;

/**
 * Sends the provider of the identity that request names the token that a run
 * gets, and shows what the provider answered. Its caller remounts it for
 * another identity or DAG.
 */
export function IdentityTester({
  request,
  query,
}: {
  request: IdentityRequest;
  query: IdentityQuery;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const refreshSetups = useRefreshIdentitySetups();
  const [testing, setTesting] = useState(false);
  const [test, setTest] = useState<IdentityTest>();
  const [refusal, setRefusal] = useState<string>();

  async function run() {
    setTesting(true);
    setTest(undefined);
    setRefusal(undefined);
    try {
      const { data, error } = await client.POST('/identity/test', {
        params: { query },
        body: request,
        fetch: (input: Request) =>
          fetchWithTimeout(input, undefined, TEST_TIMEOUT_MS),
      });
      if (data) setTest(data);
      else setRefusal(error?.message || ts('The test failed.'));
    } catch (err) {
      setRefusal(err instanceof Error ? err.message : ts('The test failed.'));
    } finally {
      setTesting(false);
      // A test creates the server's first key, which some setups hold.
      refreshSetups();
    }
  }

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <Button size="sm" onClick={() => void run()} disabled={testing}>
          {testing ? ts('Testing...') : ts('Test')}
        </Button>
        <span className="text-xs text-muted-foreground">
          {ts(
            'Once the trust is in place, test it with the token that a run gets.'
          )}
        </span>
      </div>
      {refusal && (
        <p
          role="alert"
          className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
        >
          {refusal}
        </p>
      )}
      {test && <TestResult test={test} />}
    </div>
  );
}

function TestResult({ test }: { test: IdentityTest }): React.ReactElement {
  const { ts } = useI18n();
  const [Icon, color, answer] = !test.ok
    ? ([XCircle, 'text-destructive', test.error] as const)
    : test.principal
      ? ([
          CheckCircle2,
          'text-success',
          ts('Accepted as {principal}', { principal: test.principal }),
        ] as const)
      : // For an oidc identity, and for Google Cloud without a service
        // account. The notes say what the test left open.
        ([
          Info,
          'text-muted-foreground',
          ts('The test cannot tell whether a run gets access.'),
        ] as const);
  return (
    <div role="status" className="space-y-2">
      <div className="flex items-start gap-2">
        <Icon className={`mt-0.5 h-4 w-4 shrink-0 ${color}`} />
        <span className="min-w-0 whitespace-normal break-words">
          {!test.ok && (
            <span className="block font-medium">{ts('The test failed.')}</span>
          )}
          {answer}
        </span>
      </div>
      {!test.principal && (
        <p className="whitespace-normal break-words">
          <span className="text-muted-foreground">{ts('Needed trust')}</span>{' '}
          <span>{test.trust}</span>
        </p>
      )}
      {test.notes.map((note) => (
        <p
          key={note}
          className="whitespace-normal break-words text-xs text-muted-foreground"
        >
          {note}
        </p>
      ))}
    </div>
  );
}
