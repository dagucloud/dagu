// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback } from 'react';
import useSWR, { useSWRConfig } from 'swr';
import type { components } from '@/api/v1/schema';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { LOCAL_NODE } from '@/pages/connections/shared';

export type IdentityRequest = components['schemas']['IdentityRequest'];
export type IdentitySetupResponse = components['schemas']['IdentitySetup'];

/** Where the DAG and the connections of an IdentityRequest are. */
export type IdentityQuery = {
  remoteNode: string;
  workspace?: string;
  library?: 'true';
};

const SETUP_KEY = 'POST /identity/setup';

/**
 * The setup that body asks for, or nothing while body is null. A changed body
 * drops the last answer at once, so no document of other settings stays on
 * the page to copy.
 */
export function useIdentitySetup(
  body: IdentityRequest | null,
  query: IdentityQuery
): {
  setup: IdentitySetupResponse | undefined;
  error: Error | undefined;
  retry: () => void;
} {
  const client = useClient();
  const namespace = useRequestNamespace();
  const { ts } = useI18n();
  const { data, error, mutate } = useSWR<IdentitySetupResponse, Error>(
    body && [SETUP_KEY, namespace, query, body],
    async () => {
      const {
        data: setup,
        error: apiError,
        response,
      } = await client.POST('/identity/setup', {
        params: { query },
        body: body!,
      });
      if (response.status === 403 && query.remoteNode !== LOCAL_NODE) {
        throw new Error(
          ts(
            'Dagu shows the setup of an identity on a remote node only to admins. Open this page on that server instead.'
          )
        );
      }
      if (apiError || !setup) {
        throw new Error(apiError?.message || ts('Could not get the setup.'));
      }
      return setup;
    },
    // The page shows the error in place, so it raises no notice.
    { shouldRetryOnError: false, onError: () => undefined }
  );
  return { setup: data, error, retry: () => void mutate() };
}

/** Asks again for each setup that a page shows, as after the first key. */
export function useRefreshIdentitySetups(): () => void {
  const { mutate } = useSWRConfig();
  return useCallback(() => {
    void mutate((key) => Array.isArray(key) && key[0] === SETUP_KEY);
  }, [mutate]);
}
