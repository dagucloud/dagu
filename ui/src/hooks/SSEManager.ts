// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { getAuthHeaders } from '@/lib/authHeaders';
import {
  addAuthSessionListener,
  getAuthToken,
  handleAuthResponse,
  isBuiltinAuthMode,
} from '@/lib/authSession';
import {
  type EventSourceLike,
  isDesktopSession,
  openEventSource,
} from '@/lib/desktopSession';
import { NAMESPACE_PARAM } from '@/lib/namespace';

const MAX_RETRY_DELAY_MS = 16000;
const CONNECT_TIMEOUT_MS = 15000;
const MUTATION_DEBOUNCE_MS = 200;
const DRAINING_GRACE_PERIOD_MS = 2000;
const FALLBACK_AFTER_RETRIES = 5;
const HEARTBEAT_TIMEOUT_MULTIPLIER = 3;
const HEARTBEAT_TIMEOUT_GRACE_MS = 5000;
const HEARTBEAT_RESUME_GRACE_MS = 2000;
const DEFAULT_RESUME_STALE_MS = 15000;
const AUTHENTICATION_REQUIRED_MESSAGE = 'Authentication required';

export interface SSEConnectionState {
  isConnected: boolean;
  isConnecting: boolean;
  shouldUseFallback: boolean;
  error: Error | null;
}

export interface SubscriberCallbacks {
  onData: (data: unknown) => void;
  onStateChange: (state: SSEConnectionState) => void;
}

interface TopicSubscription {
  subscribers: Map<string, SubscriberCallbacks>;
  lastPayload: unknown | null;
  error: Error | null;
}

interface ActiveMutation {
  controller: AbortController;
  closedTopics: Set<string>;
}

interface ManagedConnection {
  key: string;
  apiURL: string;
  remoteNode: string;
  /** The namespace of the stream, or '' for none. */
  namespace: string;
  eventSource: EventSourceLike | null;
  sessionId: string | null;
  lastEventId: string;
  pendingLastEventId: string;
  streamEpoch: string;
  heartbeatIntervalMs: number;
  lastActivityAt: number;
  retryCount: number;
  retryTimeout: ReturnType<typeof setTimeout> | null;
  connectTimeout: ReturnType<typeof setTimeout> | null;
  heartbeatTimeout: ReturnType<typeof setTimeout> | null;
  drainTimeout: ReturnType<typeof setTimeout> | null;
  mutationTimeout: ReturnType<typeof setTimeout> | null;
  activeMutation: ActiveMutation | null;
  /** Topic changes that failed in a row; the next waits longer. */
  mutationFailures: number;
  topics: Map<string, TopicSubscription>;
  serverTopics: Set<string>;
  /**
   * Topics on a fresh or cross-epoch stream that have not yet delivered their
   * first snapshot (or closed via topic_error). lastEventId stays held back
   * until this set drains so a mid-bootstrap drop cannot skip the remaining
   * topics on the next reconnect. A topic whose first read fails keeps it held
   * back, so the next stream loads every topic again.
   */
  awaitingInitialSnapshot: Set<string>;
  pendingAdd: Set<string>;
  pendingRemove: Set<string>;
  state: SSEConnectionState;
}

interface ControlEvent {
  sessionID: string;
  epoch?: string;
  heartbeatIntervalMs?: number;
  subscribed?: string[];
  errors?: Array<{ topic: string; code: string; message: string }>;
}

interface TopicErrorEvent {
  topic?: string;
  code?: string;
  message?: string;
}

interface TopicMutationResponse {
  subscribed?: string[];
  errors?: Array<{ topic: string; code: string; message: string }>;
}

/** The body of a topic change response: its result, or why it failed. */
type TopicMutationBody =
  | TopicMutationResponse
  | { error?: string; message?: string };

let subscriberIdCounter = 0;

// A stream reads the topics of one namespace, so each namespace gets its own.
function buildConnectionKey(
  apiURL: string,
  remoteNode: string,
  namespace: string
): string {
  return `${apiURL}|${remoteNode}|${namespace}`;
}

function buildTopic(topicType: string, identifier: string = ''): string {
  return `${topicType}:${identifier}`;
}

function canonicalizeQuery(params: URLSearchParams): string {
  const entries = Array.from(params.entries())
    .filter(([key]) => key !== 'token' && key !== 'remoteNode')
    .sort(([keyA, valueA], [keyB, valueB]) => {
      if (keyA === keyB) {
        return valueA.localeCompare(valueB);
      }
      return keyA.localeCompare(keyB);
    });

  const next = new URLSearchParams();
  for (const [key, value] of entries) {
    next.append(key, value);
  }
  return next.toString();
}

function decodePathSegments(path: string): string[] {
  return path
    .split('/')
    .filter(Boolean)
    .map((segment) => decodeURIComponent(segment));
}

export function endpointToTopic(endpoint: string): string {
  const url = new URL(endpoint, window.location.origin);
  const query = canonicalizeQuery(url.searchParams);
  const segments = decodePathSegments(url.pathname);

  if (segments[0] !== 'events') {
    throw new Error(`Unsupported SSE endpoint: ${endpoint}`);
  }

  if (segments.length === 2 && segments[1] === 'dags') {
    return buildTopic('dagslist', query);
  }
  if (segments.length === 3 && segments[1] === 'dags') {
    return buildTopic('dag', segments[2]);
  }
  if (
    segments.length === 4 &&
    segments[1] === 'dags' &&
    segments[3] === 'dag-runs'
  ) {
    return buildTopic(
      'daghistory',
      query ? `${segments[2]}?${query}` : segments[2]
    );
  }
  if (segments.length === 2 && segments[1] === 'dag-runs') {
    return buildTopic('dagruns', query);
  }
  if (segments.length === 2 && segments[1] === 'service-dags') {
    return buildTopic('servicedags', query);
  }
  if (segments.length === 2 && segments[1] === 'dag-run-activity') {
    return buildTopic('dagrunactivity', query);
  }
  if (segments.length === 2 && segments[1] === 'connection-attention') {
    // Each subscriber sees its own namespace's counts under the one identifier.
    return buildTopic('connectionattention', 'all');
  }
  if (segments.length === 2 && segments[1] === 'dag-run-changes') {
    // The change feed has one topic, with a fixed identifier.
    return buildTopic('dagrunchanges', 'all');
  }
  if (segments.length === 4 && segments[1] === 'dag-runs') {
    return buildTopic('dagrun', `${segments[2]}/${segments[3]}`);
  }
  if (
    segments.length === 6 &&
    segments[1] === 'dag-runs' &&
    segments[4] === 'sub-dag-runs'
  ) {
    return buildTopic(
      'subdagrun',
      `${segments[2]}/${segments[3]}/${segments[5]}`
    );
  }
  if (
    segments.length === 5 &&
    segments[1] === 'dag-runs' &&
    segments[4] === 'logs'
  ) {
    const identifier = `${segments[2]}/${segments[3]}`;
    return buildTopic(
      'dagrunlogs',
      query ? `${identifier}?${query}` : identifier
    );
  }
  if (
    segments.length === 7 &&
    segments[1] === 'dag-runs' &&
    segments[4] === 'logs' &&
    segments[5] === 'steps'
  ) {
    return buildTopic(
      url.searchParams.get('stream') === 'stderr' ? 'steperrorlog' : 'steplog',
      `${segments[2]}/${segments[3]}/${segments[6]}`
    );
  }
  if (segments.length === 2 && segments[1] === 'queues') {
    return buildTopic('queues', query);
  }
  if (
    segments.length === 4 &&
    segments[1] === 'queues' &&
    segments[3] === 'items'
  ) {
    return buildTopic('queueitems', segments[2]);
  }
  if (segments.length === 3 && segments[1] === 'backfills') {
    return buildTopic('backfill', segments[2]);
  }
  if (segments.length === 2 && segments[1] === 'wiki-tree') {
    return buildTopic('wikitree', query);
  }
  if (segments.length >= 3 && segments[1] === 'wiki') {
    const identifier = segments.slice(2).join('/');
    return buildTopic(
      'wikipage',
      query ? `${identifier}?${query}` : identifier
    );
  }
  if (segments.length === 2 && segments[1] === 'docs-tree') {
    return buildTopic('doctree', query);
  }
  if (segments.length >= 3 && segments[1] === 'docs') {
    const identifier = segments.slice(2).join('/');
    return buildTopic('doc', query ? `${identifier}?${query}` : identifier);
  }

  throw new Error(`Unsupported SSE endpoint: ${endpoint}`);
}

function topicForRemoteNode(topic: string, remoteNode: string): string {
  if (!remoteNode || remoteNode === 'local') return topic;
  if (topic.startsWith('wikipage:')) return `doc:${topic.slice(9)}`;
  if (topic.startsWith('wikitree:')) return `doctree:${topic.slice(9)}`;
  return topic;
}

function setNamespace(url: URL, namespace: string): void {
  if (namespace) {
    url.searchParams.set(NAMESPACE_PARAM, namespace);
  }
}

function buildStreamUrl(
  apiURL: string,
  remoteNode: string,
  namespace: string,
  topics: string[],
  lastEventId: string,
  streamEpoch: string
): URL {
  const url = new URL(`${apiURL}/events/stream`, window.location.origin);
  for (const topic of [...topics].sort()) {
    url.searchParams.append('topic', topic);
  }
  url.searchParams.set('remoteNode', remoteNode);
  setNamespace(url, namespace);

  if (lastEventId && streamEpoch) {
    url.searchParams.set('lastEventId', lastEventId);
    url.searchParams.set('streamEpoch', streamEpoch);
  }

  return url;
}

function buildMutationUrl(
  apiURL: string,
  remoteNode: string,
  namespace: string
): string {
  const url = new URL(`${apiURL}/events/stream/topics`, window.location.origin);
  url.searchParams.set('remoteNode', remoteNode);
  setNamespace(url, namespace);
  return url.toString();
}

function buildTopicState(
  conn: ManagedConnection,
  topic: string,
  topicEntry?: TopicSubscription
): SSEConnectionState {
  const isSubscribed = conn.serverTopics.has(topic);
  const isPendingAdd = conn.pendingAdd.has(topic);

  return {
    isConnected: conn.state.isConnected && isSubscribed,
    isConnecting: conn.state.isConnecting || isPendingAdd,
    shouldUseFallback: conn.state.shouldUseFallback,
    error: topicEntry?.error ?? conn.state.error,
  };
}

function calculateRetryDelay(retryCount: number): number {
  return Math.min(1000 * 2 ** retryCount, MAX_RETRY_DELAY_MS);
}

/** The wait before a topic change that failed is asked for again. */
function mutationRetryDelay(failures: number): number {
  return Math.min(MUTATION_DEBOUNCE_MS * 2 ** failures, MAX_RETRY_DELAY_MS);
}

/**
 * Client errors that a later topic change can pass: Request Timeout and Too
 * Many Requests, as a proxy in front of the server can answer.
 */
const TRANSIENT_CLIENT_STATUSES: ReadonlySet<number> = new Set([408, 429]);

/** Whether the server rejects a topic change again when asked again. */
function rejectsTopicChange(status: number): boolean {
  return (
    status >= 400 && status < 500 && !TRANSIENT_CLIENT_STATUSES.has(status)
  );
}

export class SSEManager {
  private connections = new Map<string, ManagedConnection>();
  private lifecycleListening = false;
  private hiddenAt: number | null = null;

  private readonly handleVisibilityChange = () => {
    if (typeof document === 'undefined') {
      return;
    }
    if (document.visibilityState === 'hidden') {
      if (this.hiddenAt === null) {
        this.hiddenAt = Date.now();
      }
      return;
    }

    const now = Date.now();
    const hiddenDuration =
      this.hiddenAt !== null ? Math.max(0, now - this.hiddenAt) : 0;
    this.hiddenAt = null;
    this.recoverConnectionsOnResume(now, hiddenDuration, false);
  };

  private readonly handlePageShow = (event: PageTransitionEvent) => {
    if (!event.persisted) {
      return;
    }
    this.hiddenAt = null;
    this.recoverConnectionsOnResume(Date.now(), 0, true);
  };

  private readonly handleOnline = () => {
    this.recoverConnectionsOnResume(Date.now(), 0, true);
  };

  constructor() {
    addAuthSessionListener((change) => {
      if (!change.token) {
        return;
      }

      for (const conn of Array.from(this.connections.values())) {
        if (conn.state.error?.message === AUTHENTICATION_REQUIRED_MESSAGE) {
          this.ensureConnected(conn);
        }
      }
    });
  }

  private syncLifecycleListeners(): void {
    const shouldListen = this.connections.size > 0;
    if (shouldListen === this.lifecycleListening) {
      return;
    }
    if (typeof document === 'undefined' || typeof window === 'undefined') {
      return;
    }
    if (shouldListen) {
      this.lifecycleListening = true;
      this.hiddenAt = document.visibilityState === 'hidden' ? Date.now() : null;
      document.addEventListener(
        'visibilitychange',
        this.handleVisibilityChange
      );
      window.addEventListener('pageshow', this.handlePageShow);
      window.addEventListener('online', this.handleOnline);
    } else {
      this.lifecycleListening = false;
      this.hiddenAt = null;
      document.removeEventListener(
        'visibilitychange',
        this.handleVisibilityChange
      );
      window.removeEventListener('pageshow', this.handlePageShow);
      window.removeEventListener('online', this.handleOnline);
    }
  }

  private recoverConnectionsOnResume(
    now: number,
    hiddenDuration: number,
    force: boolean
  ): void {
    for (const conn of Array.from(this.connections.values())) {
      if (conn.topics.size === 0) {
        continue;
      }
      if (
        !conn.eventSource &&
        !conn.retryTimeout &&
        conn.state.error?.message === AUTHENTICATION_REQUIRED_MESSAGE
      ) {
        continue;
      }
      if (force || conn.retryTimeout !== null) {
        this.connect(conn);
        continue;
      }
      if (!conn.eventSource) {
        continue;
      }
      // A server that advertises no heartbeat interval sends heartbeats no
      // listener sees, so its stream is judged by how long the tab was hidden.
      const stale =
        conn.heartbeatIntervalMs > 0
          ? now - conn.lastActivityAt >=
            conn.heartbeatIntervalMs + HEARTBEAT_RESUME_GRACE_MS
          : hiddenDuration >= DEFAULT_RESUME_STALE_MS;
      if (stale) {
        this.connect(conn);
      }
    }
  }

  subscribe(
    endpoint: string,
    remoteNode: string,
    apiURL: string,
    callbacks: SubscriberCallbacks,
    namespace: string = ''
  ): () => void {
    return this.subscribeTopic(
      topicForRemoteNode(endpointToTopic(endpoint), remoteNode),
      remoteNode,
      apiURL,
      callbacks,
      namespace
    );
  }

  subscribeTopic(
    topic: string,
    remoteNode: string,
    apiURL: string,
    callbacks: SubscriberCallbacks,
    namespace: string = ''
  ): () => void {
    const key = buildConnectionKey(apiURL, remoteNode, namespace);
    const subscriberId = String(++subscriberIdCounter);
    const conn = this.getOrCreateConnection(key, apiURL, remoteNode, namespace);

    if (conn.drainTimeout) {
      clearTimeout(conn.drainTimeout);
      conn.drainTimeout = null;
    }

    let topicEntry = conn.topics.get(topic);
    const isNewTopic = !topicEntry;
    if (!topicEntry) {
      topicEntry = {
        subscribers: new Map(),
        lastPayload: null,
        error: null,
      };
      conn.topics.set(topic, topicEntry);
    }

    topicEntry.subscribers.set(subscriberId, callbacks);

    try {
      if (isNewTopic) {
        this.handleTopicAdded(conn, topic);
      } else {
        this.ensureConnected(conn);
      }
    } catch (error) {
      // The caller gets no unsubscribe when the stream cannot open, so the
      // subscription must not outlive this call.
      this.unsubscribe(key, topic, subscriberId);
      throw error;
    }

    callbacks.onStateChange(buildTopicState(conn, topic, topicEntry));
    if (topicEntry.lastPayload !== null) {
      callbacks.onData(topicEntry.lastPayload);
    }

    return () => this.unsubscribe(key, topic, subscriberId);
  }

  private getOrCreateConnection(
    key: string,
    apiURL: string,
    remoteNode: string,
    namespace: string
  ): ManagedConnection {
    const existing = this.connections.get(key);
    if (existing) {
      return existing;
    }

    const conn: ManagedConnection = {
      key,
      apiURL,
      remoteNode,
      namespace,
      eventSource: null,
      sessionId: null,
      lastEventId: '',
      pendingLastEventId: '',
      streamEpoch: '',
      heartbeatIntervalMs: 0,
      lastActivityAt: 0,
      retryCount: 0,
      retryTimeout: null,
      connectTimeout: null,
      heartbeatTimeout: null,
      drainTimeout: null,
      mutationTimeout: null,
      activeMutation: null,
      mutationFailures: 0,
      topics: new Map(),
      serverTopics: new Set(),
      awaitingInitialSnapshot: new Set(),
      pendingAdd: new Set(),
      pendingRemove: new Set(),
      state: {
        isConnected: false,
        isConnecting: false,
        shouldUseFallback: false,
        error: null,
      },
    };

    this.connections.set(key, conn);
    this.syncLifecycleListeners();
    return conn;
  }

  private handleTopicAdded(conn: ManagedConnection, topic: string): void {
    conn.pendingRemove.delete(topic);

    if (conn.sessionId && conn.state.isConnected) {
      if (!conn.serverTopics.has(topic)) {
        conn.pendingAdd.add(topic);
        if (conn.awaitingInitialSnapshot.size > 0) {
          conn.awaitingInitialSnapshot.add(topic);
        }
        this.notifyTopicState(conn, topic);
        this.scheduleMutation(conn);
      }
      return;
    }

    if (conn.eventSource && conn.state.isConnecting) {
      conn.pendingAdd.add(topic);
      this.notifyTopicState(conn, topic);
      return;
    }

    this.ensureConnected(conn);
  }

  private unsubscribe(key: string, topic: string, subscriberId: string): void {
    const conn = this.connections.get(key);
    if (!conn) {
      return;
    }

    const topicEntry = conn.topics.get(topic);
    if (!topicEntry) {
      return;
    }

    topicEntry.subscribers.delete(subscriberId);
    if (topicEntry.subscribers.size > 0) {
      return;
    }

    conn.topics.delete(topic);
    conn.pendingAdd.delete(topic);
    this.markInitialSnapshotSettled(conn, topic);

    if (
      conn.sessionId &&
      (conn.state.isConnected ||
        conn.state.isConnecting ||
        conn.serverTopics.has(topic))
    ) {
      conn.pendingRemove.add(topic);
      this.scheduleMutation(conn);
    }

    if (conn.topics.size === 0) {
      this.startDraining(conn);
    }
  }

  private startDraining(conn: ManagedConnection): void {
    if (conn.drainTimeout) {
      return;
    }

    conn.drainTimeout = setTimeout(() => {
      conn.drainTimeout = null;
      if (conn.topics.size > 0) {
        return;
      }
      this.disposeConnection(conn);
    }, DRAINING_GRACE_PERIOD_MS);
  }

  private ensureConnected(conn: ManagedConnection): void {
    if (conn.topics.size === 0) {
      return;
    }
    if (conn.eventSource || conn.retryTimeout) {
      return;
    }
    this.connect(conn);
  }

  /** Opens a stream now, replacing the current one and any pending retry. */
  private connect(conn: ManagedConnection): void {
    if (conn.topics.size === 0) {
      return;
    }
    if (conn.retryTimeout) {
      clearTimeout(conn.retryTimeout);
      conn.retryTimeout = null;
    }
    this.closeStream(conn);

    const token = getAuthToken();
    if (isBuiltinAuthMode() && !token && !isDesktopSession()) {
      this.updateState(conn, {
        isConnected: false,
        isConnecting: false,
        shouldUseFallback: false,
        error: new Error(AUTHENTICATION_REQUIRED_MESSAGE),
      });
      return;
    }

    const sentCursor = Boolean(conn.lastEventId && conn.streamEpoch);
    const prevEpoch = conn.streamEpoch;
    const url = buildStreamUrl(
      conn.apiURL,
      conn.remoteNode,
      conn.namespace,
      Array.from(conn.topics.keys()),
      conn.lastEventId,
      conn.streamEpoch
    );
    if (token) {
      url.searchParams.set('token', token);
    }
    const eventSource = openEventSource(url);
    conn.eventSource = eventSource;
    for (const topicEntry of conn.topics.values()) {
      topicEntry.error = null;
    }

    this.updateState(conn, {
      isConnected: false,
      isConnecting: true,
      shouldUseFallback: conn.retryCount >= FALLBACK_AFTER_RETRIES,
      error: null,
    });

    conn.connectTimeout = setTimeout(() => {
      if (conn.eventSource !== eventSource || conn.sessionId) {
        return;
      }
      this.handleDisconnect(conn, new Error('SSE connect timeout'));
    }, CONNECT_TIMEOUT_MS);

    eventSource.addEventListener('control', (event) => {
      if (conn.eventSource !== eventSource) {
        return;
      }

      try {
        const control = JSON.parse(
          (event as MessageEvent).data
        ) as ControlEvent;
        const nextEpoch =
          typeof control.epoch === 'string' ? control.epoch : '';
        const requiresFullBootstrap = !sentCursor || nextEpoch !== prevEpoch;
        conn.sessionId = control.sessionID;
        conn.streamEpoch = nextEpoch;
        conn.heartbeatIntervalMs = control.heartbeatIntervalMs ?? 0;
        conn.serverTopics = new Set(control.subscribed ?? []);
        if (requiresFullBootstrap) {
          // Hold lastEventId until every active local topic (including topics
          // queued in pendingAdd while connecting) delivers its initial
          // snapshot or settles via error/unsubscribe, so a mid-bootstrap
          // disconnect cannot skip the remaining topics.
          conn.lastEventId = '';
          conn.awaitingInitialSnapshot = new Set(
            Array.from(conn.topics.keys()).filter(
              (topic) =>
                conn.serverTopics.has(topic) || conn.pendingAdd.has(topic)
            )
          );
        }
        conn.retryCount = 0;
        conn.mutationFailures = 0;

        if (conn.connectTimeout) {
          clearTimeout(conn.connectTimeout);
          conn.connectTimeout = null;
        }

        // Clear pendingAdd for topics the server already subscribed via the
        // initial URL params. Without this, scheduleMutation would fire a
        // redundant POST that wastes an HTTP connection slot.
        for (const topic of conn.serverTopics) {
          conn.pendingAdd.delete(topic);
          const topicEntry = conn.topics.get(topic);
          if (topicEntry) {
            topicEntry.error = null;
          }
        }

        this.noteStreamActivity(conn, eventSource);

        this.updateState(conn, {
          isConnected: true,
          isConnecting: false,
          shouldUseFallback: false,
          error: null,
        });

        if (control.errors && control.errors.length > 0) {
          console.warn('SSE control errors:', control.errors);
        }

        this.scheduleMutation(conn, 0);
      } catch (error) {
        this.handleDisconnect(
          conn,
          error instanceof Error ? error : new Error('Invalid control event')
        );
      }
    });

    eventSource.addEventListener('heartbeat', () => {
      if (conn.eventSource !== eventSource) {
        return;
      }
      this.noteStreamActivity(conn, eventSource);
    });

    eventSource.addEventListener('topic_error', (event) => {
      if (conn.eventSource !== eventSource) {
        return;
      }
      this.noteStreamActivity(conn, eventSource);
      try {
        const parsed = JSON.parse(
          (event as MessageEvent).data
        ) as TopicErrorEvent;
        if (!parsed.topic) {
          return;
        }
        conn.serverTopics.delete(parsed.topic);
        conn.pendingAdd.delete(parsed.topic);
        conn.activeMutation?.closedTopics.add(parsed.topic);
        this.markInitialSnapshotSettled(conn, parsed.topic);
        const topicEntry = conn.topics.get(parsed.topic);
        if (!topicEntry) {
          return;
        }
        topicEntry.error = new Error(parsed.message || 'SSE topic closed');
        this.notifyTopicEntryState(conn, parsed.topic, topicEntry);
      } catch (error) {
        console.warn('Invalid SSE topic_error event:', error);
      }
    });

    eventSource.addEventListener('message', (event) => {
      if (conn.eventSource !== eventSource) {
        return;
      }
      this.noteStreamActivity(conn, eventSource);

      const messageEvent = event as MessageEvent;

      try {
        const parsed = JSON.parse(messageEvent.data) as {
          topic?: string;
          payload?: unknown;
        };
        if (!parsed.topic) {
          return;
        }
        this.markInitialSnapshotSettled(conn, parsed.topic);
        if (messageEvent.lastEventId) {
          if (conn.awaitingInitialSnapshot.size === 0) {
            conn.lastEventId = messageEvent.lastEventId;
            conn.pendingLastEventId = '';
          } else {
            conn.pendingLastEventId = messageEvent.lastEventId;
          }
        }
        const topicEntry = conn.topics.get(parsed.topic);
        if (!topicEntry) {
          return;
        }
        topicEntry.lastPayload = parsed.payload ?? null;
        for (const subscriber of topicEntry.subscribers.values()) {
          subscriber.onData(parsed.payload ?? null);
        }
      } catch (error) {
        this.updateState(conn, {
          error:
            error instanceof Error
              ? error
              : new Error('Invalid JSON response from SSE'),
        });
      }
    });

    eventSource.onerror = () => {
      if (conn.eventSource !== eventSource) {
        return;
      }

      this.handleDisconnect(conn, new Error('SSE connection lost'));
    };
  }

  private markInitialSnapshotSettled(
    conn: ManagedConnection,
    topic: string
  ): void {
    if (!conn.awaitingInitialSnapshot.delete(topic)) {
      return;
    }
    if (conn.awaitingInitialSnapshot.size === 0 && conn.pendingLastEventId) {
      conn.lastEventId = conn.pendingLastEventId;
      conn.pendingLastEventId = '';
    }
  }

  private clearHeartbeatTimeout(conn: ManagedConnection): void {
    if (conn.heartbeatTimeout) {
      clearTimeout(conn.heartbeatTimeout);
      conn.heartbeatTimeout = null;
    }
  }

  private noteStreamActivity(
    conn: ManagedConnection,
    eventSource: EventSourceLike
  ): void {
    conn.lastActivityAt = Date.now();
    this.clearHeartbeatTimeout(conn);
    if (conn.heartbeatIntervalMs <= 0) {
      return;
    }
    const timeoutMs =
      conn.heartbeatIntervalMs * HEARTBEAT_TIMEOUT_MULTIPLIER +
      HEARTBEAT_TIMEOUT_GRACE_MS;
    conn.heartbeatTimeout = setTimeout(() => {
      conn.heartbeatTimeout = null;
      if (conn.eventSource !== eventSource) {
        return;
      }
      this.handleDisconnect(conn, new Error('SSE heartbeat timeout'));
    }, timeoutMs);
  }

  /**
   * Closes the stream, if one is open, and drops what belongs to its session:
   * its timers, the topic change in flight, and the topics the server
   * reported. The resume position stays.
   */
  private closeStream(conn: ManagedConnection): void {
    if (conn.eventSource) {
      conn.eventSource.close();
      conn.eventSource = null;
    }
    if (conn.connectTimeout) {
      clearTimeout(conn.connectTimeout);
      conn.connectTimeout = null;
    }
    this.clearHeartbeatTimeout(conn);
    if (conn.mutationTimeout) {
      clearTimeout(conn.mutationTimeout);
      conn.mutationTimeout = null;
    }
    // flushMutation ignores the outcome of a change it no longer tracks.
    const mutation = conn.activeMutation;
    conn.activeMutation = null;
    mutation?.controller.abort();

    conn.sessionId = null;
    conn.heartbeatIntervalMs = 0;
    conn.lastActivityAt = 0;
    conn.pendingLastEventId = '';
    conn.serverTopics.clear();
    conn.awaitingInitialSnapshot.clear();
    conn.pendingAdd.clear();
    conn.pendingRemove.clear();
  }

  private handleDisconnect(conn: ManagedConnection, error: Error): void {
    this.closeStream(conn);

    const hasTopics = conn.topics.size > 0;
    const nextRetryCount = conn.retryCount + 1;
    const shouldUseFallback = nextRetryCount >= FALLBACK_AFTER_RETRIES;

    this.updateState(conn, {
      isConnected: false,
      isConnecting: hasTopics && !shouldUseFallback,
      shouldUseFallback,
      error,
    });

    if (!hasTopics) {
      return;
    }

    const delay = calculateRetryDelay(conn.retryCount);
    conn.retryCount = nextRetryCount;

    conn.retryTimeout = setTimeout(() => {
      conn.retryTimeout = null;
      this.connect(conn);
    }, delay);
  }

  private scheduleMutation(
    conn: ManagedConnection,
    delay: number = MUTATION_DEBOUNCE_MS
  ): void {
    if (!conn.sessionId || !conn.state.isConnected) {
      return;
    }
    if (conn.mutationTimeout) {
      clearTimeout(conn.mutationTimeout);
    }

    conn.mutationTimeout = setTimeout(() => {
      conn.mutationTimeout = null;
      void this.flushMutation(conn);
    }, delay);
  }

  private async flushMutation(conn: ManagedConnection): Promise<void> {
    if (conn.activeMutation || !conn.sessionId || !conn.state.isConnected) {
      return;
    }

    const mutationSessionId = conn.sessionId;
    const mutationEventSource = conn.eventSource;
    const add = Array.from(conn.pendingAdd).filter((topic) =>
      conn.topics.has(topic)
    );
    const remove: string[] = [];
    for (const topic of conn.pendingRemove) {
      if (conn.topics.has(topic)) {
        conn.pendingRemove.delete(topic);
        continue;
      }
      remove.push(topic);
    }
    if (add.length === 0 && remove.length === 0) {
      return;
    }

    const mutation: ActiveMutation = {
      controller: new AbortController(),
      closedTopics: new Set(),
    };
    const isStaleMutation = () =>
      conn.activeMutation !== mutation ||
      conn.sessionId !== mutationSessionId ||
      conn.eventSource !== mutationEventSource;

    conn.activeMutation = mutation;
    // Set when the change failed and can be asked for again later.
    let retryDelay: number | null = null;
    try {
      const response = await fetch(
        buildMutationUrl(conn.apiURL, conn.remoteNode, conn.namespace),
        {
          method: 'POST',
          headers: getAuthHeaders(),
          signal: mutation.controller.signal,
          body: JSON.stringify({
            sessionID: mutationSessionId,
            add,
            remove,
          }),
        }
      );
      handleAuthResponse(response);

      if (isStaleMutation()) {
        return;
      }

      if (response.status === 404) {
        this.handleDisconnect(conn, new Error('SSE session expired'));
        return;
      }

      // An error response that is not JSON, as a proxy in front of the server
      // can send, reads as an empty body.
      let body: TopicMutationBody = {};
      try {
        body = await response.json();
      } catch (parseError) {
        if (response.ok) {
          throw parseError;
        }
      }

      if (isStaleMutation()) {
        return;
      }

      // The server answers a partial success with 403 and a mutation body.
      // Any other 403, such as an auth or proxy denial, is a rejection.
      const isPartialSuccess = response.status === 403 && 'subscribed' in body;
      if (!response.ok && !isPartialSuccess) {
        const message =
          'message' in body && typeof body.message === 'string'
            ? body.message
            : 'Failed to update SSE topics';
        if (rejectsTopicChange(response.status)) {
          // The server rejects the same change again: the topics that it
          // would add fall back to polling instead. Its removals are asked
          // for again on their own, so that the server stops sending those
          // topics, unless they were the whole change.
          for (const topic of add) {
            if (!mutation.closedTopics.has(topic)) {
              conn.pendingAdd.delete(topic);
              this.markInitialSnapshotSettled(conn, topic);
            }
          }
          if (add.length === 0) {
            for (const topic of remove) {
              conn.pendingRemove.delete(topic);
            }
          }
          this.updateState(conn, { error: new Error(message) });
          return;
        }
        throw new Error(message);
      }
      conn.mutationFailures = 0;

      if ('subscribed' in body) {
        const nextSubscribed = new Set(body.subscribed ?? []);
        // Exclude topics that already received topic_error while this POST was
        // in flight so the older subscription snapshot cannot re-enable them.
        for (const closedTopic of mutation.closedTopics) {
          nextSubscribed.delete(closedTopic);
        }
        conn.serverTopics = nextSubscribed;
        for (const topic of conn.serverTopics) {
          const topicEntry = conn.topics.get(topic);
          if (topicEntry) {
            topicEntry.error = null;
          }
        }
      }
      for (const topic of add) {
        if (!mutation.closedTopics.has(topic)) {
          conn.pendingAdd.delete(topic);
          if (!conn.serverTopics.has(topic)) {
            this.markInitialSnapshotSettled(conn, topic);
          }
        }
      }
      for (const topic of remove) {
        conn.pendingRemove.delete(topic);
        if (
          conn.topics.has(topic) &&
          !conn.serverTopics.has(topic) &&
          !mutation.closedTopics.has(topic)
        ) {
          conn.pendingAdd.add(topic);
        }
      }

      if ('errors' in body && body.errors && body.errors.length > 0) {
        console.warn('SSE topic mutation errors:', body.errors);
      }
      this.notifyAllTopicStates(conn);
    } catch (error) {
      if (isStaleMutation()) {
        return;
      }
      for (const topic of remove) {
        if (conn.topics.has(topic) && !mutation.closedTopics.has(topic)) {
          conn.pendingRemove.delete(topic);
          conn.serverTopics.delete(topic);
          conn.pendingAdd.add(topic);
        }
      }
      this.updateState(conn, {
        error:
          error instanceof Error
            ? error
            : new Error('Failed to update SSE topics'),
      });
      retryDelay = mutationRetryDelay(conn.mutationFailures);
      conn.mutationFailures += 1;
    } finally {
      if (conn.activeMutation === mutation) {
        conn.activeMutation = null;
        if (
          (conn.pendingAdd.size > 0 || conn.pendingRemove.size > 0) &&
          conn.sessionId &&
          conn.state.isConnected
        ) {
          this.scheduleMutation(conn, retryDelay ?? 0);
        }
      }
    }
  }

  private updateState(
    conn: ManagedConnection,
    partial: Partial<SSEConnectionState>
  ): void {
    conn.state = {
      ...conn.state,
      ...partial,
    };

    this.notifyAllTopicStates(conn);
  }

  private notifyAllTopicStates(conn: ManagedConnection): void {
    for (const [topic, topicEntry] of conn.topics.entries()) {
      this.notifyTopicEntryState(conn, topic, topicEntry);
    }
  }

  private notifyTopicState(conn: ManagedConnection, topic: string): void {
    const topicEntry = conn.topics.get(topic);
    if (!topicEntry) {
      return;
    }
    this.notifyTopicEntryState(conn, topic, topicEntry);
  }

  private notifyTopicEntryState(
    conn: ManagedConnection,
    topic: string,
    topicEntry: TopicSubscription
  ): void {
    const topicState = buildTopicState(conn, topic, topicEntry);
    for (const subscriber of topicEntry.subscribers.values()) {
      subscriber.onStateChange(topicState);
    }
  }

  private disposeConnection(conn: ManagedConnection): void {
    if (conn.retryTimeout) {
      clearTimeout(conn.retryTimeout);
      conn.retryTimeout = null;
    }
    if (conn.drainTimeout) {
      clearTimeout(conn.drainTimeout);
      conn.drainTimeout = null;
    }
    this.closeStream(conn);

    this.connections.delete(conn.key);
    this.syncLifecycleListeners();
  }

  disposeAll(): void {
    for (const conn of Array.from(this.connections.values())) {
      this.disposeConnection(conn);
    }
  }
}

export const sseManager = new SSEManager();
