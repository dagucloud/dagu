// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionAuthorizationPhase,
  ConnectionRedirectMode,
  type components,
} from '@/api/v1/schema';
import { useClient } from '@/hooks/api';
import { subscribeClock } from '@/hooks/useClock';
import { useI18n } from '@/i18n/I18nProvider';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { LOCAL_NODE } from './shared';

export type ConnectStart =
  components['schemas']['ConnectionAuthorizationStart'];
export type ConnectState = components['schemas']['ConnectionAuthorization'];

// Polled only while a server callback session waits for the provider's
// redirect, or a device code session for the server's poll of the
// provider, until the session's lifetime ends at the latest.
const POLL_INTERVAL_MS = 2000;

// The modes whose session moves on without the browser, so it is polled.
const POLLED_MODES: ReadonlySet<ConnectionRedirectMode> = new Set([
  ConnectionRedirectMode.server_callback,
  ConnectionRedirectMode.device_code,
]);

// A session expires 10 minutes after it starts (Spec 107, Sessions). The
// poll measures this on the browser's clock, which may differ from the
// server's expiresAt.
const SESSION_LIFETIME_MS = 10 * 60_000;

/** The reason the server gives a session that outlived its expiry. */
export const EXPIRED_REASON = 'expired';

const POPUP_FEATURES = 'popup,width=520,height=680';

const TOO_MANY_REQUESTS = 429;

function messageOf(error: unknown, fallback: string): string {
  const message = (error as { message?: unknown } | undefined)?.message;
  return typeof message === 'string' && message !== '' ? message : fallback;
}

/**
 * Drives one connect or reconnect session of a connection: starts it with
 * the consent popup, follows it until the account is ready to confirm, and
 * confirms or cancels it. `start` asks for mode, or for the server's choice
 * when mode is undefined. It opens the popup before any request, so the
 * browser does not block it; in device code mode it opens none, since the
 * user enters the code on any device. A server callback or device code
 * session is polled while it waits; a paste session waits for `complete`
 * with the address the browser ended on. An empty workspace names the
 * notification connection, whose sessions have their own paths.
 */
export function useConnectSession(
  name: string,
  workspace: string,
  mode?: ConnectionRedirectMode
) {
  const client = useClient();
  const { ts } = useI18n();
  const deviceCode = mode === ConnectionRedirectMode.device_code;
  const [session, setSession] = useState<ConnectStart | null>(null);
  // When the session's lifetime ends, on the browser's clock.
  const [deadline, setDeadline] = useState<number | null>(null);
  const [state, setState] = useState<ConnectState | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [popupBlocked, setPopupBlocked] = useState(false);
  // The session whose answers the hook still takes. A reset or a new start
  // drops the answers of the one before.
  const current = useRef<string | null>(null);
  // Advances on each start, reset, and unmount. A start whose request
  // returns under a later generation cancels the session it created.
  const generation = useRef(0);
  // The session still in progress, which a reset or an unmount cancels.
  const inProgress = useRef<string | null>(null);

  const api = useMemo(
    () => sessionAPI(client, name, workspace),
    [client, name, workspace]
  );

  const cancel = useCallback(
    (handle: string) => {
      void api.cancel(handle).catch(() => {
        // The session expires on its own.
      });
    },
    [api]
  );

  // Reads the session's state and returns it, or null when the read gave
  // none. A refusal, such as a 404 once the connection is removed, ends the
  // session here, since no later read can succeed.
  const read = useCallback(
    async (handle: string): Promise<ConnectState | null> => {
      const { data, error, response } = await api.read(handle);
      if (current.current !== handle) return null;
      if (data) {
        setState(data);
        return data;
      }
      if (response.status >= 400 && response.status < 500) {
        const failed = {
          phase: ConnectionAuthorizationPhase.failed,
          reason: messageOf(error, ts('Could not sign in.')),
        };
        setState(failed);
        return failed;
      }
      return null;
    },
    [api, ts]
  );

  const phase = state?.phase;
  const handle = session?.session;
  const active =
    phase === ConnectionAuthorizationPhase.waiting ||
    phase === ConnectionAuthorizationPhase.confirm;
  useEffect(() => {
    inProgress.current = active && handle ? handle : null;
  }, [active, handle]);

  const cancelRef = useRef(cancel);
  useEffect(() => {
    cancelRef.current = cancel;
  }, [cancel]);
  useEffect(
    () => () => {
      generation.current += 1;
      if (inProgress.current) cancelRef.current(inProgress.current);
    },
    []
  );

  const polling =
    !!session &&
    POLLED_MODES.has(session.mode) &&
    phase === ConnectionAuthorizationPhase.waiting;
  useEffect(() => {
    if (!polling || !handle || deadline === null) return;
    // One read at a time, so an older answer never replaces a newer one.
    let reading = false;
    let ended = false;
    return subscribeClock(POLL_INTERVAL_MS, () => {
      if (reading || ended) return;
      reading = true;
      const last = Date.now() >= deadline;
      read(handle)
        .catch(() => null)
        .then((latest) => {
          // At the deadline the server's answer decides. A session it still
          // reports as waiting, or that cannot be read, ends here. The phase
          // change ends this subscription.
          if (!last || current.current !== handle) return;
          if (latest && latest.phase !== ConnectionAuthorizationPhase.waiting) {
            return;
          }
          ended = true;
          cancel(handle);
          setState({
            phase: ConnectionAuthorizationPhase.failed,
            reason: EXPIRED_REASON,
          });
        })
        .finally(() => {
          reading = false;
        });
    });
  }, [polling, handle, deadline, read, cancel]);

  const start = useCallback(async () => {
    // Opened before any await so the browser treats it as a user action.
    const popup = deviceCode
      ? null
      : window.open('about:blank', '_blank', POPUP_FEATURES);
    if (popup) popup.opener = null;
    setBusy(true);
    setError(null);
    setPopupBlocked(false);
    current.current = null;
    setSession(null);
    setDeadline(null);
    setState(null);
    generation.current += 1;
    const started = generation.current;
    // Taken before the request, so the local deadline is never after the
    // server's.
    const startedAt = Date.now();
    try {
      const { data, error: apiError, response } = await api.start(mode);
      if (started !== generation.current) {
        // Closed while the request was in flight.
        popup?.close();
        if (data) cancel(data.session);
        return;
      }
      // The server caps the device code sessions it polls at once.
      if (deviceCode && response.status === TOO_MANY_REQUESTS) {
        throw new Error(
          ts(
            'Too many sign-ins with a code are waiting on this server. Try again once one ends.'
          )
        );
      }
      if (apiError || !data) {
        throw new Error(messageOf(apiError, ts('Could not start signing in.')));
      }
      current.current = data.session;
      setSession(data);
      setDeadline(startedAt + SESSION_LIFETIME_MS);
      setState({ phase: ConnectionAuthorizationPhase.waiting });
      if (popup) {
        popup.location.href = data.authorizationUrl;
      } else if (!deviceCode) {
        setPopupBlocked(true);
      }
    } catch (err) {
      popup?.close();
      if (started === generation.current) {
        setError(messageOf(err, ts('Could not start signing in.')));
      }
    } finally {
      if (started === generation.current) setBusy(false);
    }
  }, [api, cancel, deviceCode, mode, ts]);

  const complete = useCallback(
    async (redirectUrl: string) => {
      if (!session) return;
      const started = generation.current;
      setBusy(true);
      setError(null);
      try {
        const { error: apiError } = await api.complete(redirectUrl);
        if (started !== generation.current) return;
        // A refused consent fails the session, which the read reports.
        if (apiError) setError(messageOf(apiError, ts('Could not sign in.')));
        await read(session.session);
      } catch (err) {
        if (started === generation.current) {
          setError(messageOf(err, ts('Could not sign in.')));
        }
      } finally {
        if (started === generation.current) setBusy(false);
      }
    },
    [api, session, read, ts]
  );

  const confirm = useCallback(async () => {
    if (!session) return false;
    const started = generation.current;
    setBusy(true);
    setError(null);
    try {
      const { error: apiError } = await api.confirm(session.session);
      // A reset or a new start while the request ran owns the dialog now.
      // A confirm that went through still reports success, since the
      // connection's tokens changed.
      if (started !== generation.current) return !apiError;
      if (apiError) {
        throw new Error(messageOf(apiError, ts('Could not confirm.')));
      }
      setState({ phase: ConnectionAuthorizationPhase.connected });
      return true;
    } catch (err) {
      if (started !== generation.current) return false;
      setError(messageOf(err, ts('Could not confirm.')));
      // A session that ended, such as one past its expiry, then reads as
      // failed, which offers another start.
      await read(session.session).catch(() => {});
      return false;
    } finally {
      if (started === generation.current) setBusy(false);
    }
  }, [api, session, read, ts]);

  // Ends a session that is still in progress, so its tokens never go live,
  // and forgets it.
  const reset = useCallback(() => {
    generation.current += 1;
    if (inProgress.current) cancel(inProgress.current);
    inProgress.current = null;
    current.current = null;
    setSession(null);
    setDeadline(null);
    setState(null);
    setError(null);
    setPopupBlocked(false);
    setBusy(false);
  }, [cancel]);

  return {
    session,
    state,
    busy,
    error,
    popupBlocked,
    start,
    complete,
    confirm,
    reset,
  };
}

/**
 * The session requests of the connection name in workspace, or of the
 * notification connection when workspace is empty.
 */
function sessionAPI(
  client: ReturnType<typeof useClient>,
  name: string,
  workspace: string
) {
  if (workspace === '') {
    const query = { remoteNode: LOCAL_NODE };
    const path = '/notification-settings/connection/authorization' as const;
    return {
      start: (mode?: ConnectionRedirectMode) =>
        client.POST(path, { params: { query }, body: { mode } }),
      read: (session: string) =>
        client.GET(path, { params: { query: { ...query, session } } }),
      cancel: (session: string) =>
        client.DELETE(path, { params: { query: { ...query, session } } }),
      complete: (redirectUrl: string) =>
        client.POST(`${path}/complete`, {
          params: { query },
          body: { redirectUrl },
        }),
      confirm: (session: string) =>
        client.POST(`${path}/confirm`, {
          params: { query },
          body: { session },
        }),
    };
  }
  const params = {
    path: { name },
    query: { workspace, remoteNode: LOCAL_NODE },
  };
  const withSession = (session: string) => ({
    path: params.path,
    query: { ...params.query, session },
  });
  return {
    start: (mode?: ConnectionRedirectMode) =>
      client.POST('/connections/{name}/authorization', {
        params,
        body: { mode },
      }),
    read: (session: string) =>
      client.GET('/connections/{name}/authorization', {
        params: withSession(session),
      }),
    cancel: (session: string) =>
      client.DELETE('/connections/{name}/authorization', {
        params: withSession(session),
      }),
    complete: (redirectUrl: string) =>
      client.POST('/connections/{name}/authorization/complete', {
        params,
        body: { redirectUrl },
      }),
    confirm: (session: string) =>
      client.POST('/connections/{name}/authorization/confirm', {
        params,
        body: { session },
      }),
  };
}
