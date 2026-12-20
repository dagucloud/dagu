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

const MAX_RETRY_DELAY_MS = 16000;
const CONNECT_TIMEOUT_MS = 15000;
const MUTATION_DEBOUNCE_MS = 200;
const DRAINING_GRACE_PERIOD_MS = 2000;
const FALLBACK_AFTER_RETRIES = 5;
const HEARTBEAT_TIMEOUT_MULTIPLIER = 3;
const HEARTBEAT_TIMEOUT_GRACE_MS = 5000;
const HEARTBEAT_RESUME_GRACE_MS = 2000;
const DEFAULT_RESUME_STALE_MS = 15000;
const MAX_TIMER_DELAY_MS = 2 ** 31 - 1;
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
  id: number;
  controller: AbortController;
  closedTopics: Set<string>;
}

interface ManagedConnection {
  key: string;
  apiURL: string;
  remoteNode: string;
  /** The project of the stream, or '' for none. */
  project: string;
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
   * first snapshot (or closed via topic_error). lastEventId and retryCount stay
   * held back until this set drains so a mid-bootstrap drop cannot skip the
   * remaining topics on the next reconnect.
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

let subscriberIdCounter = 0;
let mutationIdCounter = 0;

// A stream reads the topics of one project, so each project gets its own.
function buildConnectionKey(
  apiURL: string,
  remoteNode: string,
  project: string
): string {
  return `${apiURL}|${remoteNode}|${project}`;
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
    // Each subscriber sees its own workspaces under the one identifier.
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
      'steplog',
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

function setProject(url: URL, project: string): void {
  if (project) {
    url.searchParams.set('project', project);
  }
}

function buildStreamUrl(
  apiURL: string,
  remoteNode: string,
  project: string,
  topics: string[],
  lastEventId: string,
  streamEpoch: string
): URL {
  const url = new URL(`${apiURL}/events/stream`, window.location.origin);
  for (const topic of [...topics].sort()) {
    url.searchParams.append('topic', topic);
  }
  url.searchParams.set('remoteNode', remoteNode);
  setProject(url, project);

  if (lastEventId && streamEpoch) {
    url.searchParams.set('lastEventId', lastEventId);
    url.searchParams.set('streamEpoch', streamEpoch);
  }

  return url;
}

function buildMutationUrl(
  apiURL: string,
  remoteNode: string,
  project: string
): string {
  const url = new URL(`${apiURL}/events/stream/topics`, window.location.origin);
  url.searchParams.set('remoteNode', remoteNode);
  setProject(url, project);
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
        this.reconnectFresh(conn);
        continue;
      }
      if (!conn.eventSource) {
        continue;
      }
      const staleThreshold =
        conn.heartbeatIntervalMs > 0
          ? conn.heartbeatIntervalMs + HEARTBEAT_RESUME_GRACE_MS
          : DEFAULT_RESUME_STALE_MS;
      const silentFor =
        conn.lastActivityAt > 0
          ? Math.max(0, now - conn.lastActivityAt)
          : hiddenDuration;
      if (
        silentFor >= staleThreshold ||
        (conn.heartbeatIntervalMs <= 0 &&
          hiddenDuration >= DEFAULT_RESUME_STALE_MS)
      ) {
        this.reconnectFresh(conn);
      }
    }
  }

  private reconnectFresh(conn: ManagedConnection): void {
    if (conn.topics.size === 0) {
      return;
    }
    if (conn.retryTimeout) {
      clearTimeout(conn.retryTimeout);
      conn.retryTimeout = null;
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
    this.cancelActiveMutation(conn);
    if (conn.eventSource) {
      conn.eventSource.close();
      conn.eventSource = null;
    }

    conn.sessionId = null;
    conn.serverTopics.clear();
    conn.awaitingInitialSnapshot.clear();
    conn.pendingAdd.clear();
    conn.pendingRemove.clear();
    conn.mutationFailures = 0;
    conn.retryCount = 0;
    // Omit lastEventId on resume so the server always sends fresh snapshots.
    conn.lastEventId = '';
    conn.pendingLastEventId = '';
    conn.streamEpoch = '';

    this.connect(conn);
  }

  subscribe(
    endpoint: string,
    remoteNode: string,
    apiURL: string,
    callbacks: SubscriberCallbacks,
    project: string = ''
  ): () => void {
    return this.subscribeTopic(
      topicForRemoteNode(endpointToTopic(endpoint), remoteNode),
      remoteNode,
      apiURL,
      callbacks,
      project
    );
  }

  subscribeTopic(
    topic: string,
    remoteNode: string,
    apiURL: string,
    callbacks: SubscriberCallbacks,
    project: string = ''
  ): () => void {
    const key = buildConnectionKey(apiURL, remoteNode, project);
    const subscriberId = String(++subscriberIdCounter);
    const conn = this.getOrCreateConnection(key, apiURL, remoteNode, project);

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

    if (isNewTopic) {
      this.handleTopicAdded(conn, topic);
    } else {
      this.ensureConnected(conn);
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
    project: string
  ): ManagedConnection {
    const existing = this.connections.get(key);
    if (existing) {
      return existing;
    }

    const conn: ManagedConnection = {
      key,
      apiURL,
      remoteNode,
      project,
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

  private connect(conn: ManagedConnection): void {
    if (conn.topics.size === 0) {
      return;
    }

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

    if (conn.eventSource) {
      conn.eventSource.close();
      conn.eventSource = null;
    }
    if (conn.connectTimeout) {
      clearTimeout(conn.connectTimeout);
      conn.connectTimeout = null;
    }
    this.clearHeartbeatTimeout(conn);
    this.cancelActiveMutation(conn);

    const sentCursor = Boolean(conn.lastEventId && conn.streamEpoch);
    const prevEpoch = conn.streamEpoch;
    const url = buildStreamUrl(
      conn.apiURL,
      conn.remoteNode,
      conn.project,
      Array.from(conn.topics.keys()),
      conn.lastEventId,
      conn.streamEpoch
    );
    if (token) {
      url.searchParams.set('token', token);
    }
    const eventSource = openEventSource(url);
    conn.eventSource = eventSource;
    conn.sessionId = null;
    conn.heartbeatIntervalMs = 0;
    conn.lastActivityAt = 0;
    conn.pendingLastEventId = '';
    conn.serverTopics.clear();
    conn.awaitingInitialSnapshot.clear();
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
      eventSource.close();
      conn.eventSource = null;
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
        conn.heartbeatIntervalMs =
          typeof control.heartbeatIntervalMs === 'number' &&
          Number.isFinite(control.heartbeatIntervalMs) &&
          control.heartbeatIntervalMs > 0
            ? control.heartbeatIntervalMs
            : 0;
        conn.serverTopics = new Set(control.subscribed ?? []);
        if (requiresFullBootstrap) {
          // Hold lastEventId and retryCount until every active local topic
          // (including topics queued in pendingAdd while connecting) delivers
          // its initial snapshot or settles via error/unsubscribe, so a
          // mid-bootstrap disconnect cannot skip the remaining topics.
          conn.lastEventId = '';
          conn.pendingLastEventId = '';
          conn.awaitingInitialSnapshot = new Set(conn.topics.keys());
          for (const topic of conn.awaitingInitialSnapshot) {
            if (!conn.serverTopics.has(topic) && !conn.pendingAdd.has(topic)) {
              conn.awaitingInitialSnapshot.delete(topic);
            }
          }
        } else {
          conn.awaitingInitialSnapshot.clear();
          conn.pendingLastEventId = '';
        }
        if (conn.awaitingInitialSnapshot.size === 0) {
          conn.retryCount = 0;
        }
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
        eventSource.close();
        conn.eventSource = null;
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

      eventSource.close();
      conn.eventSource = null;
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
    if (conn.awaitingInitialSnapshot.size === 0) {
      conn.retryCount = 0;
      if (conn.pendingLastEventId) {
        conn.lastEventId = conn.pendingLastEventId;
        conn.pendingLastEventId = '';
      }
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
    const timeoutMs = Math.min(
      conn.heartbeatIntervalMs * HEARTBEAT_TIMEOUT_MULTIPLIER +
        HEARTBEAT_TIMEOUT_GRACE_MS,
      MAX_TIMER_DELAY_MS
    );
    conn.heartbeatTimeout = setTimeout(() => {
      conn.heartbeatTimeout = null;
      if (conn.eventSource !== eventSource) {
        return;
      }
      eventSource.close();
      conn.eventSource = null;
      // Clear lastEventId so the replacement stream sends full snapshots.
      conn.lastEventId = '';
      conn.pendingLastEventId = '';
      conn.streamEpoch = '';
      this.handleDisconnect(conn, new Error('SSE heartbeat timeout'));
    }, timeoutMs);
  }

  private cancelActiveMutation(conn: ManagedConnection): void {
    if (!conn.activeMutation) {
      return;
    }
    const active = conn.activeMutation;
    conn.activeMutation = null;
    active.controller.abort();
  }

  private handleDisconnect(conn: ManagedConnection, error: Error): void {
    if (conn.connectTimeout) {
      clearTimeout(conn.connectTimeout);
      conn.connectTimeout = null;
    }
    this.clearHeartbeatTimeout(conn);
    if (conn.mutationTimeout) {
      clearTimeout(conn.mutationTimeout);
      conn.mutationTimeout = null;
    }
    this.cancelActiveMutation(conn);

    conn.sessionId = null;
    conn.serverTopics.clear();
    conn.awaitingInitialSnapshot.clear();
    conn.pendingLastEventId = '';
    conn.pendingAdd.clear();
    conn.pendingRemove.clear();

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
      id: ++mutationIdCounter,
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
        buildMutationUrl(conn.apiURL, conn.remoteNode, conn.project),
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
        conn.pendingAdd.clear();
        conn.pendingRemove.clear();
        if (conn.eventSource) {
          conn.eventSource.close();
          conn.eventSource = null;
        }
        this.handleDisconnect(conn, new Error('SSE session expired'));
        return;
      }

      const body = (await response.json()) as
        | TopicMutationResponse
        | { error?: string; message?: string };

      if (isStaleMutation()) {
        return;
      }

      if (!response.ok && response.status !== 403) {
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
    if (conn.eventSource) {
      conn.eventSource.close();
      conn.eventSource = null;
    }
    if (conn.retryTimeout) {
      clearTimeout(conn.retryTimeout);
      conn.retryTimeout = null;
    }
    if (conn.connectTimeout) {
      clearTimeout(conn.connectTimeout);
      conn.connectTimeout = null;
    }
    this.clearHeartbeatTimeout(conn);
    if (conn.drainTimeout) {
      clearTimeout(conn.drainTimeout);
      conn.drainTimeout = null;
    }
    if (conn.mutationTimeout) {
      clearTimeout(conn.mutationTimeout);
      conn.mutationTimeout = null;
    }
    this.cancelActiveMutation(conn);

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
