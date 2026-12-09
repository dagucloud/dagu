import createClient, { Middleware } from 'openapi-fetch';
import { useCallback, useMemo } from 'react';
import {
  createQueryHook,
  createImmutableHook,
  createInfiniteHook,
} from 'swr-openapi';
import type { paths } from '../api/v1/schema';
import { useRequestProject } from '../contexts/ProjectContext';
import { withProject } from '../lib/project';
import { getSessionHeaders } from '../lib/authHeaders';
import { handleAuthResponse } from '../lib/authSession';
import { fetchWithTimeout } from '../lib/requestTimeout';

const authMiddleware: Middleware = {
  async onRequest({ request }) {
    for (const [name, value] of Object.entries(getSessionHeaders())) {
      request.headers.set(name, value);
    }
    return request;
  },
  async onResponse({ response }) {
    handleAuthResponse(response);
    return response;
  },
};

const client = createClient<paths>({
  baseUrl: getConfig().apiURL,
  fetch: fetchWithTimeout,
});
client.use(authMiddleware);

const prefix = '/';

// swr-openapi uses `null` init as the real conditional-fetch switch.
// Do not use SWR's `isPaused` to turn GET requests on or off.
const useSWRQuery = createQueryHook(client, prefix);
const useSWRImmutable = createImmutableHook(client, prefix);
const useSWRInfinite = createInfiniteHook(client, prefix);

// While projects are on, each request of an operation that takes project
// names the project of the page, unless it names one itself. The project
// is part of the init, so the SWR key of a query holds it too, and a page
// of another project reads its own entry of the cache.

function useProjectInit<Init>(path: unknown, init: Init): Init {
  const project = useRequestProject();
  return useMemo(
    () => withProject('get', String(path), init, project),
    [init, path, project]
  );
}

/**
 * SWR arms a refresh timer for a skipped query (a `null` init) too, and the
 * timer wakes the page for nothing. A skipped query never refreshes, so its
 * refresh interval is dropped.
 */
export const useQuery = ((
  path: unknown,
  init?: unknown,
  config?: { refreshInterval?: unknown }
) =>
  (useSWRQuery as (...args: unknown[]) => unknown)(
    path,
    useProjectInit(path, init),
    init === null && config?.refreshInterval
      ? { ...config, refreshInterval: 0 }
      : config
  )) as unknown as typeof useSWRQuery;

export const useImmutable = ((
  path: unknown,
  init?: unknown,
  config?: unknown
) =>
  (useSWRImmutable as (...args: unknown[]) => unknown)(
    path,
    useProjectInit(path, init),
    config
  )) as unknown as typeof useSWRImmutable;

export const useInfinite = ((
  path: unknown,
  getInit: (index: number, previous: unknown) => unknown,
  config?: unknown
) => {
  const project = useRequestProject();
  const projectGetInit = useCallback(
    (index: number, previous: unknown) =>
      withProject('get', String(path), getInit(index, previous), project),
    [getInit, path, project]
  );
  return (useSWRInfinite as (...args: unknown[]) => unknown)(
    path,
    projectGetInit,
    config
  );
}) as unknown as typeof useSWRInfinite;

type Client = typeof client;
const METHODS = [
  'GET',
  'PUT',
  'POST',
  'DELETE',
  'OPTIONS',
  'HEAD',
  'PATCH',
  'TRACE',
] as const;

function projectClient(project: string): Client {
  const scoped: Record<string, unknown> = { ...client };
  for (const method of METHODS) {
    const call = client[method] as (path: unknown, init?: unknown) => unknown;
    scoped[method] = (path: unknown, init?: unknown) =>
      call(path, withProject(method, String(path), init, project));
  }
  return scoped as unknown as Client;
}

/** The API client, whose requests address the project of the page. */
export function useClient(): Client {
  const project = useRequestProject();
  return useMemo(() => (project ? projectClient(project) : client), [project]);
}
