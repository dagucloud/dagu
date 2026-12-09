// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { SSEConnectionState } from '../SSEManager';
import { endpointToTopic, SSEManager } from '../SSEManager';
import { setAuthSession } from '../../lib/authSession';
import { startDesktopSession } from '../../lib/desktopSession';

class MockEventSource {
  static instances: MockEventSource[] = [];

  readonly url: string;
  readonly close = vi.fn();
  onerror: (() => void) | null = null;
  private listeners = new Map<
    string,
    Set<(event: MessageEvent<string>) => void>
  >();

  constructor(url: string) {
    this.url = url;
    MockEventSource.instances.push(this);
  }

  addEventListener(
    type: string,
    listener: (event: MessageEvent<string>) => void
  ) {
    const listeners = this.listeners.get(type) ?? new Set();
    listeners.add(listener);
    this.listeners.set(type, listeners);
  }

  emit(type: string, data: unknown, lastEventId = '') {
    const listeners = this.listeners.get(type);
    if (!listeners) {
      return;
    }

    const event = {
      data: JSON.stringify(data),
      lastEventId,
    } as MessageEvent<string>;
    for (const listener of listeners) {
      listener(event);
    }
  }
}

function snapshotState(state: SSEConnectionState): SSEConnectionState {
  return {
    isConnected: state.isConnected,
    isConnecting: state.isConnecting,
    shouldUseFallback: state.shouldUseFallback,
    error: state.error,
  };
}

function lastState(
  states: SSEConnectionState[]
): SSEConnectionState | undefined {
  return states[states.length - 1];
}

function lastEventSource(): MockEventSource | undefined {
  return MockEventSource.instances[MockEventSource.instances.length - 1];
}

describe('endpointToTopic', () => {
  it('maps every supported SSE endpoint to its topic', () => {
    const cases: Array<[string, string]> = [
      ['/events/dags?perPage=100&page=1', 'dagslist:page=1&perPage=100'],
      ['/events/dags/example.yaml', 'dag:example.yaml'],
      ['/events/dags/example.yaml/dag-runs', 'daghistory:example.yaml'],
      [
        '/events/dags/example.yaml/dag-runs?includeBackfill=true',
        'daghistory:example.yaml?includeBackfill=true',
      ],
      [
        '/events/dag-runs?page=2&status=running',
        'dagruns:page=2&status=running',
      ],
      ['/events/dag-runs/mydag/run-1', 'dagrun:mydag/run-1'],
      [
        '/events/dag-run-activity?workspace=ops&hours=24',
        'dagrunactivity:hours=24&workspace=ops',
      ],
      ['/events/dag-run-changes', 'dagrunchanges:all'],
      [
        '/events/dag-runs/mydag/run-1/sub-dag-runs/sub-1',
        'subdagrun:mydag/run-1/sub-1',
      ],
      [
        '/events/dag-runs/mydag/run-1/logs?tail=500',
        'dagrunlogs:mydag/run-1?tail=500',
      ],
      [
        '/events/dag-runs/mydag/run-1/logs/steps/build',
        'steplog:mydag/run-1/build',
      ],
      ['/events/queues?status=active&page=3', 'queues:page=3&status=active'],
      ['/events/queues/default/items', 'queueitems:default'],
      ['/events/backfills/bf123456', 'backfill:bf123456'],
      ['/events/service-dags?workspace=ops', 'servicedags:workspace=ops'],
      ['/events/wiki-tree?prefix=docs', 'wikitree:prefix=docs'],
      [
        '/events/wiki/docs/deploy?workspace=ops',
        'wikipage:docs/deploy?workspace=ops',
      ],
      ['/events/docs-tree?prefix=docs', 'doctree:prefix=docs'],
      [
        '/events/docs/docs/deploy?workspace=ops',
        'doc:docs/deploy?workspace=ops',
      ],
    ];

    for (const [endpoint, topic] of cases) {
      expect(endpointToTopic(endpoint)).toBe(topic);
    }
  });
});

describe('SSEManager', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    MockEventSource.instances = [];
    vi.stubGlobal('EventSource', MockEventSource);
    vi.stubGlobal('fetch', vi.fn());
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  it('uses legacy Wiki topics when subscribing through a remote node', () => {
    const manager = new SSEManager();
    const unsubscribe = manager.subscribe(
      '/events/wiki/runbooks/deploy?workspace=ops',
      'remote-a',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: () => undefined,
      }
    );

    const streamURL = new URL(MockEventSource.instances[0]!.url);
    expect(streamURL.searchParams.getAll('topic')).toEqual([
      'doc:runbooks/deploy?workspace=ops',
    ]);

    unsubscribe();
  });

  // A stream reads the topics of one project: every subscriber of a project
  // shares its stream, another project opens its own, and a stream closes
  // once unused.
  it('opens one stream per project', () => {
    const manager = new SSEManager();
    const callbacks = {
      onData: () => undefined,
      onStateChange: () => undefined,
    };
    const leaveOps = manager.subscribe(
      '/events/dags',
      'local',
      '/api/v1',
      callbacks,
      'ops'
    );
    const leaveInfra = manager.subscribe(
      '/events/dags',
      'local',
      '/api/v1',
      callbacks,
      'infra'
    );
    const leaveOpsRun = manager.subscribe(
      '/events/dag-runs/etl/r1',
      'local',
      '/api/v1',
      callbacks,
      'ops'
    );

    expect(
      MockEventSource.instances.map((source) =>
        new URL(source.url).searchParams.get('project')
      )
    ).toEqual(['ops', 'infra']);

    leaveOps();
    leaveOpsRun();
    // The grace period of an unused stream.
    vi.advanceTimersByTime(2000);
    expect(MockEventSource.instances[0]!.close).toHaveBeenCalled();
    expect(MockEventSource.instances[1]!.close).not.toHaveBeenCalled();
    leaveInfra();
  });

  it('keeps a fresh topic pending until the server acknowledges the subscription', async () => {
    const manager = new SSEManager();
    const primaryStates: SSEConnectionState[] = [];
    const secondaryStates: SSEConnectionState[] = [];

    const unsubscribePrimary = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => primaryStates.push(snapshotState(state)),
      }
    );

    expect(MockEventSource.instances).toHaveLength(1);
    const eventSource = MockEventSource.instances[0];
    expect(eventSource).toBeDefined();
    if (!eventSource) {
      throw new Error('expected EventSource instance');
    }
    eventSource.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });

    expect(lastState(primaryStates)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    vi.mocked(fetch).mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        subscribed: ['dag:test.yaml', 'queueitems:default'],
        errors: [],
      }),
    } as Response);

    const unsubscribeSecondary = manager.subscribeTopic(
      'queueitems:default',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => secondaryStates.push(snapshotState(state)),
      }
    );

    expect(lastState(secondaryStates)).toMatchObject({
      isConnected: false,
      isConnecting: true,
      shouldUseFallback: false,
    });

    await vi.advanceTimersByTimeAsync(200);

    expect(lastState(secondaryStates)).toMatchObject({
      isConnected: true,
      isConnecting: false,
      shouldUseFallback: false,
    });

    unsubscribeSecondary();
    unsubscribePrimary();
  });

  it('leaves rejected topics offline after the mutation response arrives', async () => {
    const manager = new SSEManager();
    const secondaryStates: SSEConnectionState[] = [];

    const unsubscribePrimary = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: () => undefined,
      }
    );

    const eventSource = MockEventSource.instances[0];
    expect(eventSource).toBeDefined();
    if (!eventSource) {
      throw new Error('expected EventSource instance');
    }
    eventSource.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });

    vi.mocked(fetch).mockResolvedValue({
      ok: false,
      status: 403,
      json: async () => ({
        subscribed: ['dag:test.yaml'],
        errors: [
          {
            topic: 'queueitems:default',
            code: 'unauthorized',
            message: 'forbidden',
          },
        ],
      }),
    } as Response);

    const unsubscribeSecondary = manager.subscribeTopic(
      'queueitems:default',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => secondaryStates.push(snapshotState(state)),
      }
    );

    await vi.advanceTimersByTimeAsync(200);

    expect(lastState(secondaryStates)).toMatchObject({
      isConnected: false,
      isConnecting: false,
      shouldUseFallback: false,
    });

    unsubscribeSecondary();
    unsubscribePrimary();
  });

  // A server that rejects a topic change as invalid rejects it again: the
  // topic falls back to polling and is not asked for again.
  it('stops asking for a topic change that the server rejects', async () => {
    const manager = new SSEManager();
    const secondaryStates: SSEConnectionState[] = [];
    const unsubscribePrimary = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      { onData: () => undefined, onStateChange: () => undefined }
    );
    MockEventSource.instances[0]!.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });
    vi.mocked(fetch).mockResolvedValue({
      ok: false,
      status: 400,
      json: async () => ({ code: 'invalid_topic', message: 'bad topic' }),
    } as Response);

    const unsubscribeSecondary = manager.subscribeTopic(
      'queueitems:default',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => secondaryStates.push(snapshotState(state)),
      }
    );
    await vi.advanceTimersByTimeAsync(200);
    await vi.advanceTimersByTimeAsync(5000);

    expect(fetch).toHaveBeenCalledTimes(1);
    expect(lastState(secondaryStates)).toMatchObject({
      isConnected: false,
      isConnecting: false,
    });

    unsubscribeSecondary();
    unsubscribePrimary();
  });

  // A rejected change that also removes topics asks for the removals again on
  // their own, so that the server stops sending topics nothing reads.
  it('asks again to remove the topics of a rejected change', async () => {
    const manager = new SSEManager();
    const unsubscribePrimary = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      { onData: () => undefined, onStateChange: () => undefined }
    );
    const unsubscribeRemoved = manager.subscribeTopic(
      'queueitems:default',
      'local',
      '/api/v1',
      { onData: () => undefined, onStateChange: () => undefined }
    );
    MockEventSource.instances[0]!.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml', 'queueitems:default'],
    });
    vi.mocked(fetch)
      .mockResolvedValueOnce({
        ok: false,
        status: 400,
        json: async () => ({ code: 'invalid_topic', message: 'bad topic' }),
      } as Response)
      .mockResolvedValue({
        ok: true,
        status: 200,
        json: async () => ({ subscribed: ['dag:test.yaml'], errors: [] }),
      } as Response);

    unsubscribeRemoved();
    const unsubscribeAdded = manager.subscribeTopic(
      'queues:',
      'local',
      '/api/v1',
      { onData: () => undefined, onStateChange: () => undefined }
    );
    await vi.advanceTimersByTimeAsync(200);
    await vi.advanceTimersByTimeAsync(5000);

    const bodies = vi
      .mocked(fetch)
      .mock.calls.map(([, init]) => JSON.parse(String(init?.body)));
    expect(bodies).toMatchObject([
      { add: ['queues:'], remove: ['queueitems:default'] },
      { add: [], remove: ['queueitems:default'] },
    ]);

    unsubscribeAdded();
    unsubscribePrimary();
  });

  // A server that fails a topic change can take it later: it is asked again
  // after a wait that grows with each failure, not at once. A timeout or a
  // rate limit, though client errors, can pass later too.
  it.each([503, 408, 429])(
    'asks again for a topic change that failed with %i after a wait',
    async (status) => {
      const manager = new SSEManager();
      const secondaryStates: SSEConnectionState[] = [];
      const unsubscribePrimary = manager.subscribeTopic(
        'dag:test.yaml',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );
      MockEventSource.instances[0]!.emit('control', {
        sessionID: 'session-1',
        subscribed: ['dag:test.yaml'],
      });
      vi.mocked(fetch)
        .mockResolvedValueOnce({
          ok: false,
          status,
          json: async () => ({ message: 'unavailable' }),
        } as Response)
        .mockResolvedValue({
          ok: true,
          status: 200,
          json: async () => ({
            subscribed: ['dag:test.yaml', 'queueitems:default'],
            errors: [],
          }),
        } as Response);

      const unsubscribeSecondary = manager.subscribeTopic(
        'queueitems:default',
        'local',
        '/api/v1',
        {
          onData: () => undefined,
          onStateChange: (state) => secondaryStates.push(snapshotState(state)),
        }
      );
      await vi.advanceTimersByTimeAsync(200);
      await vi.advanceTimersByTimeAsync(100);
      expect(fetch).toHaveBeenCalledTimes(1);

      await vi.advanceTimersByTimeAsync(100);
      expect(fetch).toHaveBeenCalledTimes(2);
      expect(lastState(secondaryStates)).toMatchObject({
        isConnected: true,
        isConnecting: false,
      });

      unsubscribeSecondary();
      unsubscribePrimary();
    }
  );

  it('ignores stale 404 mutation responses after a reconnect', async () => {
    const manager = new SSEManager();
    const secondaryStates: SSEConnectionState[] = [];
    let resolveFirstMutation:
      | ((value: Response | PromiseLike<Response>) => void)
      | undefined;

    vi.mocked(fetch).mockImplementation(
      () =>
        new Promise<Response>((resolve) => {
          resolveFirstMutation = resolve;
        })
    );

    const unsubscribePrimary = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: () => undefined,
      }
    );

    const firstEventSource = MockEventSource.instances[0];
    if (!firstEventSource) {
      throw new Error('expected EventSource instance');
    }
    firstEventSource.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });

    const unsubscribeSecondary = manager.subscribeTopic(
      'queueitems:default',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => secondaryStates.push(snapshotState(state)),
      }
    );

    await vi.advanceTimersByTimeAsync(200);
    firstEventSource.onerror?.();
    await vi.advanceTimersByTimeAsync(1000);

    const secondEventSource = MockEventSource.instances[1];
    if (!secondEventSource) {
      throw new Error('expected replacement EventSource instance');
    }
    secondEventSource.emit('control', {
      sessionID: 'session-2',
      subscribed: ['dag:test.yaml', 'queueitems:default'],
    });

    resolveFirstMutation?.({
      ok: false,
      status: 404,
      json: async () => ({
        message: 'unknown_session',
      }),
    } as Response);
    await Promise.resolve();
    await Promise.resolve();

    expect(secondEventSource.close).not.toHaveBeenCalled();
    expect(lastState(secondaryStates)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    unsubscribeSecondary();
    unsubscribePrimary();
  });

  it('ignores stale mutation payloads that refer to an older session', async () => {
    const manager = new SSEManager();
    const secondaryStates: SSEConnectionState[] = [];
    let resolveFirstMutation:
      | ((value: Response | PromiseLike<Response>) => void)
      | undefined;

    vi.mocked(fetch).mockImplementation(
      () =>
        new Promise<Response>((resolve) => {
          resolveFirstMutation = resolve;
        })
    );

    const unsubscribePrimary = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: () => undefined,
      }
    );

    const firstEventSource = MockEventSource.instances[0];
    if (!firstEventSource) {
      throw new Error('expected EventSource instance');
    }
    firstEventSource.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });

    const unsubscribeSecondary = manager.subscribeTopic(
      'queueitems:default',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => secondaryStates.push(snapshotState(state)),
      }
    );

    await vi.advanceTimersByTimeAsync(200);
    firstEventSource.onerror?.();
    await vi.advanceTimersByTimeAsync(1000);

    const secondEventSource = MockEventSource.instances[1];
    if (!secondEventSource) {
      throw new Error('expected replacement EventSource instance');
    }
    secondEventSource.emit('control', {
      sessionID: 'session-2',
      subscribed: ['dag:test.yaml', 'queueitems:default'],
    });

    resolveFirstMutation?.({
      ok: true,
      status: 200,
      json: async () => ({
        subscribed: ['dag:test.yaml'],
        errors: [],
      }),
    } as Response);
    await Promise.resolve();
    await Promise.resolve();

    expect(lastState(secondaryStates)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    unsubscribeSecondary();
    unsubscribePrimary();
  });

  it('resubscribes a topic removed by an in-flight stale mutation', async () => {
    const manager = new SSEManager();
    const states: SSEConnectionState[] = [];
    let resolveRemoveMutation:
      | ((value: Response | PromiseLike<Response>) => void)
      | undefined;

    vi.mocked(fetch)
      .mockImplementationOnce(
        () =>
          new Promise<Response>((resolve) => {
            resolveRemoveMutation = resolve;
          })
      )
      .mockResolvedValueOnce({
        ok: true,
        status: 200,
        json: async () => ({
          subscribed: ['dag:test.yaml'],
          errors: [],
        }),
      } as Response);

    const unsubscribeInitial = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: () => undefined,
      }
    );

    const eventSource = MockEventSource.instances[0];
    if (!eventSource) {
      throw new Error('expected EventSource instance');
    }
    eventSource.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });

    unsubscribeInitial();
    await vi.advanceTimersByTimeAsync(200);
    expect(fetch).toHaveBeenCalledTimes(1);

    const unsubscribeResubscribed = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => states.push(snapshotState(state)),
      }
    );

    expect(lastState(states)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    resolveRemoveMutation?.({
      ok: true,
      status: 200,
      json: async () => ({
        subscribed: [],
        errors: [],
      }),
    } as Response);
    await Promise.resolve();
    await Promise.resolve();

    expect(lastState(states)).toMatchObject({
      isConnected: false,
      isConnecting: true,
    });

    await vi.advanceTimersByTimeAsync(200);

    expect(fetch).toHaveBeenCalledTimes(2);
    expect(lastState(states)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    unsubscribeResubscribed();
  });

  it('re-adds an active topic when an in-flight stale remove fails', async () => {
    const manager = new SSEManager();
    const states: SSEConnectionState[] = [];
    let rejectRemoveMutation: ((reason?: unknown) => void) | undefined;

    vi.mocked(fetch)
      .mockImplementationOnce(
        () =>
          new Promise<Response>((_resolve, reject) => {
            rejectRemoveMutation = reject;
          })
      )
      .mockResolvedValueOnce({
        ok: true,
        status: 200,
        json: async () => ({
          subscribed: ['dag:test.yaml'],
          errors: [],
        }),
      } as Response);

    const unsubscribeInitial = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: () => undefined,
      }
    );

    const eventSource = MockEventSource.instances[0];
    if (!eventSource) {
      throw new Error('expected EventSource instance');
    }
    eventSource.emit('control', {
      sessionID: 'session-1',
      subscribed: ['dag:test.yaml'],
    });

    unsubscribeInitial();
    await vi.advanceTimersByTimeAsync(200);
    expect(fetch).toHaveBeenCalledTimes(1);

    const unsubscribeResubscribed = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => states.push(snapshotState(state)),
      }
    );

    expect(lastState(states)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    rejectRemoveMutation?.(new Error('network failed after server remove'));
    await Promise.resolve();
    await Promise.resolve();

    expect(lastState(states)).toMatchObject({
      isConnected: false,
      isConnecting: true,
    });

    await vi.advanceTimersByTimeAsync(200);

    expect(fetch).toHaveBeenCalledTimes(2);
    expect(lastState(states)).toMatchObject({
      isConnected: true,
      isConnecting: false,
    });

    unsubscribeResubscribed();
  });

  it('enables fallback only after the retry threshold is reached', async () => {
    const manager = new SSEManager();
    const states: SSEConnectionState[] = [];

    const unsubscribe = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => states.push(snapshotState(state)),
      }
    );

    const retryDelays = [1000, 2000, 4000, 8000];
    for (const delay of retryDelays) {
      const eventSource = lastEventSource();
      if (!eventSource) {
        throw new Error('expected EventSource instance');
      }
      eventSource.onerror?.();
      expect(lastState(states)).toMatchObject({
        isConnected: false,
        isConnecting: true,
        shouldUseFallback: false,
      });
      await vi.advanceTimersByTimeAsync(delay);
    }

    const thresholdEventSource = lastEventSource();
    if (!thresholdEventSource) {
      throw new Error('expected EventSource instance');
    }
    thresholdEventSource.onerror?.();
    expect(lastState(states)).toMatchObject({
      isConnected: false,
      isConnecting: false,
      shouldUseFallback: true,
    });

    await vi.advanceTimersByTimeAsync(16000);
    expect(lastState(states)).toMatchObject({
      isConnected: false,
      isConnecting: true,
      shouldUseFallback: true,
    });

    const recoveredEventSource = lastEventSource();
    if (!recoveredEventSource) {
      throw new Error('expected EventSource instance');
    }
    recoveredEventSource.emit('control', {
      sessionID: 'session-recovered',
      subscribed: ['dag:test.yaml'],
    });
    expect(lastState(states)).toMatchObject({
      isConnected: true,
      isConnecting: false,
      shouldUseFallback: false,
    });

    unsubscribe();
  });

  it('does not open a builtin-auth stream when the local token is expired', () => {
    vi.stubGlobal('getConfig', () => ({ authMode: 'builtin' }));
    localStorage.setItem('dagu_auth_token', 'expired-token');
    localStorage.setItem(
      'dagu_auth_token_expires_at',
      new Date(Date.now() - 1000).toISOString()
    );

    const manager = new SSEManager();
    const states: SSEConnectionState[] = [];

    const unsubscribe = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => states.push(snapshotState(state)),
      }
    );

    expect(MockEventSource.instances).toHaveLength(0);
    expect(localStorage.getItem('dagu_auth_token')).toBeNull();
    expect(lastState(states)).toMatchObject({
      isConnected: false,
      isConnecting: false,
      shouldUseFallback: false,
    });

    unsubscribe();
  });

  it('retries builtin-auth streams when a token becomes available', () => {
    vi.stubGlobal('getConfig', () => ({ authMode: 'builtin' }));

    const manager = new SSEManager();
    const states: SSEConnectionState[] = [];

    const unsubscribe = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      {
        onData: () => undefined,
        onStateChange: (state) => states.push(snapshotState(state)),
      }
    );

    expect(MockEventSource.instances).toHaveLength(0);
    expect(lastState(states)?.error?.message).toBe('Authentication required');

    setAuthSession('fresh-token', new Date(Date.now() + 60_000).toISOString());

    expect(MockEventSource.instances).toHaveLength(1);
    expect(lastEventSource()?.url).toContain('token=fresh-token');

    unsubscribe();
  });

  it('opens a desktop session stream through the bridge without a token', async () => {
    vi.stubGlobal('getConfig', () => ({ authMode: 'builtin' }));
    const bridgeHeaders: Array<Record<string, string>> = [];
    vi.stubGlobal('daguDesktop', {
      openEventSource: (url: string, headers: Record<string, string>) => {
        bridgeHeaders.push(headers);
        return new MockEventSource(url);
      },
      openWebSocket: vi.fn(),
    });
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response('{}', { headers: { 'Dagu-Desktop-Generation': 'g1' } })
    );
    await startDesktopSession('/api/v1');

    const manager = new SSEManager();
    const unsubscribe = manager.subscribeTopic(
      'dag:test.yaml',
      'local',
      '/api/v1',
      { onData: () => undefined, onStateChange: () => undefined }
    );

    expect(bridgeHeaders).toEqual([{ 'Dagu-Desktop-Generation': 'g1' }]);
    const streamURL = new URL(lastEventSource()!.url);
    expect(streamURL.searchParams.has('token')).toBe(false);
    expect(streamURL.searchParams.getAll('topic')).toEqual(['dag:test.yaml']);

    unsubscribe();
  });
});
