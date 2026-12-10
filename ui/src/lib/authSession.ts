// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { isDesktopSession, noteDesktopResponse } from './desktopSession';

export const TOKEN_KEY = 'dagu_auth_token';
export const AUTH_TOKEN_EXPIRES_AT_KEY = 'dagu_auth_token_expires_at';
export const AUTH_SESSION_CHANGED_EVENT = 'dagu:auth-session-changed';

const MAX_TIMER_DELAY_MS = 2 ** 31 - 1;

declare const getConfig: undefined | (() => { authMode?: string });

type AuthSessionReason =
  | 'login'
  | 'logout'
  | 'setup'
  | 'external'
  | 'expired'
  | 'unauthorized';

export type AuthSessionChange = {
  token: string | null;
  expiresAt: string | null;
  reason: AuthSessionReason;
};

function dispatchSessionChange(change: AuthSessionChange): void {
  window.dispatchEvent(
    new CustomEvent<AuthSessionChange>(AUTH_SESSION_CHANGED_EVENT, {
      detail: change,
    })
  );
}

function readRuntimeAuthMode(): string | undefined {
  try {
    if (typeof getConfig === 'function') {
      return getConfig().authMode;
    }
  } catch {
    return undefined;
  }
  return undefined;
}

export function isBuiltinAuthMode(): boolean {
  return readRuntimeAuthMode() === 'builtin';
}

function parseExpiresAt(value: string | null): number | null {
  if (!value) {
    return null;
  }
  const timestamp = Date.parse(value);
  return Number.isNaN(timestamp) ? null : timestamp;
}

function base64URLDecode(value: string): string {
  const base64 = value.replace(/-/g, '+').replace(/_/g, '/');
  const padded = base64.padEnd(
    base64.length + ((4 - (base64.length % 4)) % 4),
    '='
  );
  return globalThis.atob(padded);
}

function decodeJWTExpiresAt(token: string): string | null {
  const parts = token.split('.');
  const payload = parts[1];
  if (parts.length !== 3 || !payload || payload.trim() === '') {
    return null;
  }

  try {
    const parsed = JSON.parse(base64URLDecode(payload)) as { exp?: unknown };
    if (typeof parsed.exp !== 'number') {
      return null;
    }
    return new Date(parsed.exp * 1000).toISOString();
  } catch {
    return null;
  }
}

export function setAuthSession(
  token: string,
  expiresAt?: string | null,
  reason: AuthSessionReason = 'login'
): void {
  const resolvedExpiresAt = expiresAt ?? decodeJWTExpiresAt(token);
  localStorage.setItem(TOKEN_KEY, token);
  if (resolvedExpiresAt) {
    localStorage.setItem(AUTH_TOKEN_EXPIRES_AT_KEY, resolvedExpiresAt);
  } else {
    localStorage.removeItem(AUTH_TOKEN_EXPIRES_AT_KEY);
  }
  dispatchSessionChange({
    token,
    expiresAt: resolvedExpiresAt,
    reason,
  });
}

export function clearAuthSession(reason: AuthSessionReason = 'logout'): void {
  const hadToken = localStorage.getItem(TOKEN_KEY) !== null;
  const hadExpiresAt = localStorage.getItem(AUTH_TOKEN_EXPIRES_AT_KEY) !== null;
  localStorage.removeItem(TOKEN_KEY);
  localStorage.removeItem(AUTH_TOKEN_EXPIRES_AT_KEY);
  if (reason === 'logout' || hadToken || hadExpiresAt) {
    dispatchSessionChange({ token: null, expiresAt: null, reason });
  }
}

export function getAuthExpiresAt(): string | null {
  return localStorage.getItem(AUTH_TOKEN_EXPIRES_AT_KEY);
}

export function isAuthSessionExpired(now: number): boolean {
  const expiresAt = parseExpiresAt(getAuthExpiresAt());
  return expiresAt !== null && expiresAt <= now;
}

export function scheduleAuthSessionExpiry(): () => void {
  let timeout: number | null = null;

  const scheduleNextCheck = () => {
    const expiresAt = parseExpiresAt(getAuthExpiresAt());
    if (expiresAt === null) {
      return;
    }

    const remaining = expiresAt - Date.now();
    if (remaining <= 0) {
      clearAuthSession('expired');
      return;
    }

    timeout = window.setTimeout(
      scheduleNextCheck,
      Math.min(remaining, MAX_TIMER_DELAY_MS)
    );
  };

  scheduleNextCheck();
  return () => {
    if (timeout !== null) {
      window.clearTimeout(timeout);
    }
  };
}

export function getAuthToken(): string | null {
  // A desktop session acts as the desktop user and sends no token.
  if (isDesktopSession()) {
    return null;
  }
  const token = localStorage.getItem(TOKEN_KEY);
  if (!token) {
    return null;
  }
  // localStorage is intentionally lock-free across tabs. If TOKEN_KEY changes
  // between getAuthToken, isAuthSessionExpired, and clearAuthSession, the server
  // still rejects stale credentials and handleAuthResponse clears the session.
  if (isAuthSessionExpired(Date.now())) {
    clearAuthSession('expired');
    return null;
  }
  return token;
}

export function handleAuthResponse(response: Response): void {
  // A desktop session holds no token to clear, and keeps the page.
  if (isDesktopSession()) {
    noteDesktopResponse(response);
    return;
  }
  if (response.status !== 401 || !isBuiltinAuthMode()) {
    return;
  }
  if (localStorage.getItem(TOKEN_KEY)) {
    clearAuthSession('unauthorized');
  }
}

export function addAuthSessionListener(
  listener: (change: AuthSessionChange) => void
): () => void {
  const handler = (event: Event) => {
    listener((event as CustomEvent<AuthSessionChange>).detail);
  };
  window.addEventListener(AUTH_SESSION_CHANGED_EVENT, handler);
  return () => window.removeEventListener(AUTH_SESSION_CHANGED_EVENT, handler);
}
