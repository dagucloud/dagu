// Copyright The Dagu Authors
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
      [
        '/events/dag-runs/mydag/run-1/logs/steps/build?stream=stderr',
        'steperrorlog:mydag/run-1/build',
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

  // A stream reads the topics of one namespace: every subscriber of a namespace
  // shares its stream, another namespace opens its own, and a stream closes
  // once unused.
  it('opens one stream per namespace', () => {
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
        new URL(source.url).searchParams.get('namespace')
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
  // topic falls back to polling and is not asked for again. A 403 without a
  // mutation body, or an error body that is not JSON as a proxy can send, is
  // such a rejection too.
  it.each([
    {
      name: 'JSON error body',
      response: {
        ok: false,
        status: 400,
        json: async () => ({ code: 'invalid_topic', message: 'bad topic' }),
      },
      expectedError: 'bad topic',
    },
    {
      name: 'non-JSON error body',
      response: {
        ok: false,
        status: 400,
        json: async () => {
          throw new SyntaxError('Unexpected token < in JSON');
        },
      },
      expectedError: 'Failed to update SSE topics',
    },
    {
      name: 'JSON 403 error body',
      response: {
        ok: false,
        status: 403,
        json: async () => ({
          code: 'auth.forbidden',
          message: 'Insufficient permissions',
        }),
      },
      expectedError: 'Insufficient permissions',
    },
    {
      name: 'non-JSON 403 body',
      response: {
        ok: false,
        status: 403,
        json: async () => {
          throw new SyntaxError('Unexpected token < in JSON');
        },
      },
      expectedError: 'Failed to update SSE topics',
    },
  ])(
    'stops asking for a topic change that the server rejects ($name)',
    async ({ response, expectedError }) => {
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
      vi.mocked(fetch).mockResolvedValue(response as Response);

      const unsubscribeSecondary = manager.subscribeTopic(
        'queueitems:default',
        'local',
        '/api/v1',
        {
          onData: () => undefined,
          onStateChange: (state) => secondaryStates.push(snapshotState(state)),
        }
      );
      try {
        await vi.advanceTimersByTimeAsync(200);
        await vi.advanceTimersByTimeAsync(5000);

        expect(fetch).toHaveBeenCalledTimes(1);
        expect(lastState(secondaryStates)).toMatchObject({
          isConnected: false,
          isConnecting: false,
        });
        expect(lastState(secondaryStates)?.error?.message).toBe(expectedError);
      } finally {
        unsubscribeSecondary();
        unsubscribePrimary();
      }
    }
  );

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
    manager.disposeAll();
  });

  describe('stream liveness, tab resume, and topic errors', () => {
    const setVisibilityState = (state: DocumentVisibilityState) => {
      Object.defineProperty(document, 'visibilityState', {
        configurable: true,
        get: () => state,
      });
      document.dispatchEvent(new Event('visibilitychange'));
    };

    afterEach(() => {
      Object.defineProperty(document, 'visibilityState', {
        configurable: true,
        get: () => 'visible',
      });
    });

    it('sends streamEpoch with lastEventId on disconnect reconnect', async () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dagruns:status=1',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagruns:status=1'],
      });
      first.emit(
        'message',
        { topic: 'dagruns:status=1', payload: { dagRuns: [] } },
        '7'
      );

      first.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);

      const reconnectURL = new URL(lastEventSource()!.url);
      expect(reconnectURL.searchParams.get('lastEventId')).toBe('7');
      expect(reconnectURL.searchParams.get('streamEpoch')).toBe('boot-a');

      unsubscribe();
      manager.disposeAll();
    });

    it('omits lastEventId on reconnect when the server advertised no epoch', async () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dagruns:status=1',
        'remote-old',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        subscribed: ['dagruns:status=1'],
      });
      first.emit(
        'message',
        { topic: 'dagruns:status=1', payload: { dagRuns: [] } },
        '7'
      );

      first.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);

      const reconnectURL = new URL(lastEventSource()!.url);
      expect(reconnectURL.searchParams.has('lastEventId')).toBe(false);
      expect(reconnectURL.searchParams.has('streamEpoch')).toBe(false);

      unsubscribe();
      manager.disposeAll();
    });

    it('resumes from the last event when returning to a tab after a silent stream stall', () => {
      const manager = new SSEManager();
      const received: unknown[] = [];
      const unsubscribe = manager.subscribeTopic(
        'dagrun:repro/run-1',
        'local',
        '/api/v1',
        {
          onData: (data) => received.push(data),
          onStateChange: () => undefined,
        }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagrun:repro/run-1'],
      });
      first.emit(
        'message',
        { topic: 'dagrun:repro/run-1', payload: { status: 'running' } },
        '3'
      );

      // Tab goes hidden and no heartbeats arrive while hidden for 20s.
      setVisibilityState('hidden');
      vi.advanceTimersByTime(20000);
      setVisibilityState('visible');

      expect(first.close).toHaveBeenCalledTimes(1);
      expect(MockEventSource.instances).toHaveLength(2);
      const resumedURL = new URL(lastEventSource()!.url);
      expect(resumedURL.searchParams.get('lastEventId')).toBe('3');
      expect(resumedURL.searchParams.get('streamEpoch')).toBe('boot-a');

      const second = lastEventSource()!;
      second.emit('control', {
        sessionID: 'session-2',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagrun:repro/run-1'],
      });
      second.emit(
        'message',
        { topic: 'dagrun:repro/run-1', payload: { status: 'succeeded' } },
        '4'
      );
      expect(received).toEqual([
        { status: 'running' },
        { status: 'succeeded' },
      ]);

      unsubscribe();
      manager.disposeAll();
    });

    it('keeps a healthy stream open on quick tab switch or when heartbeats stay current', () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dagrun:repro/run-1',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagrun:repro/run-1'],
      });

      // Short 3s hide: still fresh, no reconnect churn.
      setVisibilityState('hidden');
      vi.advanceTimersByTime(3000);
      setVisibilityState('visible');
      expect(MockEventSource.instances).toHaveLength(1);

      // Long hide where server heartbeats kept arriving every 10s.
      setVisibilityState('hidden');
      vi.advanceTimersByTime(10000);
      first.emit('heartbeat', {});
      vi.advanceTimersByTime(10000);
      first.emit('heartbeat', {});
      vi.advanceTimersByTime(4000);
      setVisibilityState('visible');
      expect(MockEventSource.instances).toHaveLength(1);
      expect(first.close).not.toHaveBeenCalled();

      unsubscribe();
      manager.disposeAll();
    });

    it('judges an older server without heartbeatIntervalMs by how long the tab was hidden', () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dagruns:status=1',
        'remote-old',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        subscribed: ['dagruns:status=1'],
      });

      // No watchdog reconnect while active against older remote node.
      vi.advanceTimersByTime(60000);
      expect(MockEventSource.instances).toHaveLength(1);

      // Its heartbeats are invisible, so a minute without messages does not
      // make a short hide reconnect.
      setVisibilityState('hidden');
      vi.advanceTimersByTime(1000);
      setVisibilityState('visible');
      expect(MockEventSource.instances).toHaveLength(1);

      // Returning after being hidden >= 15s reconnects.
      setVisibilityState('hidden');
      vi.advanceTimersByTime(20000);
      setVisibilityState('visible');
      expect(first.close).toHaveBeenCalledTimes(1);
      expect(MockEventSource.instances).toHaveLength(2);

      unsubscribe();
      manager.disposeAll();
    });

    it('reconnects an active stream after missed heartbeats and resets timer on heartbeat', async () => {
      const manager = new SSEManager();
      const states: SSEConnectionState[] = [];
      const unsubscribe = manager.subscribeTopic(
        'dagrun:repro/run-1',
        'local',
        '/api/v1',
        {
          onData: () => undefined,
          onStateChange: (s) => states.push(snapshotState(s)),
        }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagrun:repro/run-1'],
      });
      first.emit(
        'message',
        { topic: 'dagrun:repro/run-1', payload: { status: 'running' } },
        '5'
      );

      // Heartbeats keep the connection alive past 35s.
      vi.advanceTimersByTime(25000);
      first.emit('heartbeat', {});
      vi.advanceTimersByTime(25000);
      expect(first.close).not.toHaveBeenCalled();
      expect(MockEventSource.instances).toHaveLength(1);

      // 35s of silence (3 * 10s + 5s grace) triggers watchdog disconnect.
      vi.advanceTimersByTime(10000);
      expect(first.close).toHaveBeenCalledTimes(1);
      expect(lastState(states)?.error?.message).toBe('SSE heartbeat timeout');

      // The reconnect resumes from the last event it received.
      await vi.advanceTimersByTimeAsync(1000);
      expect(MockEventSource.instances).toHaveLength(2);
      const nextURL = new URL(lastEventSource()!.url);
      expect(nextURL.searchParams.get('lastEventId')).toBe('5');
      expect(nextURL.searchParams.get('streamEpoch')).toBe('boot-a');

      unsubscribe();
      manager.disposeAll();
    });

    it('cancels retry backoff immediately on visibilitychange, pageshow, and online', () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dag:test.yaml',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      // Fail enough times to sit in long backoff.
      for (let i = 0; i < 4; i++) {
        lastEventSource()!.onerror?.();
        vi.advanceTimersByTime(1000 * 2 ** i);
      }
      lastEventSource()!.onerror?.();
      const countBeforeWake = MockEventSource.instances.length;

      // Returning to the tab reconnects immediately instead of waiting 16s.
      setVisibilityState('hidden');
      setVisibilityState('visible');
      expect(MockEventSource.instances).toHaveLength(countBeforeWake + 1);

      // Persisted pageshow (bfcache restore) reconnects at once.
      const beforePageShow = lastEventSource()!;
      beforePageShow.emit('control', {
        sessionID: 'session-bf',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:test.yaml'],
      });
      const pageShow = new Event('pageshow') as PageTransitionEvent;
      Object.defineProperty(pageShow, 'persisted', { value: true });
      window.dispatchEvent(pageShow);
      expect(beforePageShow.close).toHaveBeenCalledTimes(1);
      expect(MockEventSource.instances).toHaveLength(countBeforeWake + 2);

      // Browser online event reconnects at once.
      const beforeOnline = lastEventSource()!;
      beforeOnline.emit('control', {
        sessionID: 'session-on',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:test.yaml'],
      });
      window.dispatchEvent(new Event('online'));
      expect(beforeOnline.close).toHaveBeenCalledTimes(1);
      expect(MockEventSource.instances).toHaveLength(countBeforeWake + 3);

      unsubscribe();
      manager.disposeAll();
    });

    // A page whose stream never opens, as behind a proxy that buffers it,
    // must keep polling when the tab returns and the reconnect fails again.
    it('keeps fallback polling when the tab returns while the stream still fails', () => {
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

      for (let i = 0; i < 4; i++) {
        lastEventSource()!.onerror?.();
        vi.advanceTimersByTime(1000 * 2 ** i);
      }
      lastEventSource()!.onerror?.();
      expect(lastState(states)?.shouldUseFallback).toBe(true);

      setVisibilityState('hidden');
      setVisibilityState('visible');
      expect(lastState(states)).toMatchObject({
        isConnecting: true,
        shouldUseFallback: true,
      });

      unsubscribe();
      manager.disposeAll();
    });

    it('drops only the affected topic on topic_error so fallback polling activates', () => {
      const manager = new SSEManager();
      const statesA: SSEConnectionState[] = [];
      const statesB: SSEConnectionState[] = [];

      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: (s) => statesA.push(snapshotState(s)),
      });
      const unsubB = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: (s) => statesB.push(snapshotState(s)),
      });

      const source = lastEventSource()!;
      source.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml', 'dag:b.yaml'],
      });

      source.emit('topic_error', {
        topic: 'dag:a.yaml',
        code: 'forbidden',
        message: 'namespace access revoked',
      });

      expect(lastState(statesA)).toMatchObject({
        isConnected: false,
        isConnecting: false,
      });
      expect(lastState(statesA)?.error?.message).toBe(
        'namespace access revoked'
      );
      expect(lastState(statesB)).toMatchObject({
        isConnected: true,
        isConnecting: false,
        error: null,
      });

      unsubA();
      unsubB();
      manager.disposeAll();
    });

    it('detaches lifecycle listeners once all connections are disposed', () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dag:test.yaml',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );
      unsubscribe();
      manager.disposeAll();

      const instancesBefore = MockEventSource.instances.length;
      window.dispatchEvent(new Event('online'));
      setVisibilityState('hidden');
      vi.advanceTimersByTime(30000);
      setVisibilityState('visible');
      expect(MockEventSource.instances).toHaveLength(instancesBefore);
    });

    // A subscription that throws hands its caller no unsubscribe, as when
    // the page has no EventSource, so its topic must not open a stream later.
    it('keeps no topic of a subscription whose stream could not open', () => {
      const manager = new SSEManager();
      vi.stubGlobal('EventSource', undefined);
      expect(() =>
        manager.subscribeTopic('dag:test.yaml', 'local', '/api/v1', {
          onData: () => undefined,
          onStateChange: () => undefined,
        })
      ).toThrow();

      vi.stubGlobal('EventSource', MockEventSource);
      window.dispatchEvent(new Event('online'));
      expect(MockEventSource.instances).toHaveLength(0);

      manager.disposeAll();
    });

    it('clears lastEventId when a reconnect receives a new server epoch before any snapshot', async () => {
      const manager = new SSEManager();
      const unsubscribe = manager.subscribeTopic(
        'dagruns:status=1',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      // First session on boot-a receives event 7.
      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagruns:status=1'],
      });
      first.emit(
        'message',
        { topic: 'dagruns:status=1', payload: { dagRuns: [] } },
        '7'
      );

      // Server restarts (boot-b). Second session gets control with boot-b, then
      // disconnects BEFORE any snapshot message arrives.
      first.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);
      const second = lastEventSource()!;
      expect(new URL(second.url).searchParams.get('lastEventId')).toBe('7');
      expect(new URL(second.url).searchParams.get('streamEpoch')).toBe(
        'boot-a'
      );

      second.emit('control', {
        sessionID: 'session-2',
        epoch: 'boot-b',
        heartbeatIntervalMs: 10000,
        subscribed: ['dagruns:status=1'],
      });
      second.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);
      expect(MockEventSource.instances).toHaveLength(3);

      // Third session must NOT send old event 7 paired with boot-b.
      const thirdURL = new URL(lastEventSource()!.url);
      expect(thirdURL.searchParams.has('lastEventId')).toBe(false);
      expect(thirdURL.searchParams.has('streamEpoch')).toBe(false);

      unsubscribe();
      manager.disposeAll();
    });

    it('holds lastEventId back until every active topic (including pendingAdd) receives a snapshot', async () => {
      const manager = new SSEManager();
      vi.mocked(fetch).mockResolvedValueOnce({
        ok: true,
        status: 200,
        json: async () => ({
          subscribed: ['dag:a.yaml', 'dag:b.yaml'],
          errors: [],
        }),
      } as Response);

      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });
      // Subscribed while connecting: queued in pendingAdd, not in initial URL.
      const unsubB = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });

      const first = lastEventSource()!;
      expect(new URL(first.url).searchParams.getAll('topic')).toEqual([
        'dag:a.yaml',
      ]);
      // Realistic control event: server only subscribed dag:a.yaml from the URL.
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml'],
      });
      // Topic A delivers its snapshot before topic B's snapshot arrives.
      first.emit('message', { topic: 'dag:a.yaml', payload: { rev: 1 } }, '10');
      first.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);

      // Reconnect must omit lastEventId so topic B is not skipped, and now
      // includes both topics in its initial URL.
      const second = lastEventSource()!;
      const secondURL = new URL(second.url);
      expect(secondURL.searchParams.getAll('topic')).toEqual([
        'dag:a.yaml',
        'dag:b.yaml',
      ]);
      expect(secondURL.searchParams.has('lastEventId')).toBe(false);
      expect(secondURL.searchParams.has('streamEpoch')).toBe(false);

      // Drop mid-bootstrap again after A arrives on the two-topic URL.
      second.emit('control', {
        sessionID: 'session-2',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml', 'dag:b.yaml'],
      });
      second.emit(
        'message',
        { topic: 'dag:a.yaml', payload: { rev: 2 } },
        '11'
      );
      second.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);

      const third = lastEventSource()!;
      const thirdURL = new URL(third.url);
      expect(thirdURL.searchParams.has('lastEventId')).toBe(false);
      expect(thirdURL.searchParams.has('streamEpoch')).toBe(false);

      // Once both A and B arrive, the cursor commits and is sent on later reconnects.
      third.emit('control', {
        sessionID: 'session-3',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml', 'dag:b.yaml'],
      });
      third.emit('message', { topic: 'dag:a.yaml', payload: { rev: 3 } }, '12');
      third.emit('message', { topic: 'dag:b.yaml', payload: { rev: 3 } }, '13');
      third.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);

      const fourthURL = new URL(lastEventSource()!.url);
      expect(fourthURL.searchParams.get('lastEventId')).toBe('13');
      expect(fourthURL.searchParams.get('streamEpoch')).toBe('boot-a');

      unsubA();
      unsubB();
      manager.disposeAll();
    });

    it('settles rejected pendingAdd topics so cursor commit is not blocked', async () => {
      const manager = new SSEManager();
      vi.mocked(fetch).mockResolvedValueOnce({
        ok: false,
        status: 403,
        json: async () => ({
          subscribed: ['dag:a.yaml'],
          errors: [
            { topic: 'dag:denied.yaml', code: 'forbidden', message: 'denied' },
          ],
        }),
      } as Response);

      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });
      const unsubDenied = manager.subscribeTopic(
        'dag:denied.yaml',
        'local',
        '/api/v1',
        { onData: () => undefined, onStateChange: () => undefined }
      );

      const first = lastEventSource()!;
      first.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml'],
      });
      first.emit('message', { topic: 'dag:a.yaml', payload: { rev: 1 } }, '20');
      // Flush POST for dag:denied.yaml -> 403 settles it, committing cursor 20.
      await vi.advanceTimersByTimeAsync(0);

      first.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);

      const reconnectURL = new URL(lastEventSource()!.url);
      expect(reconnectURL.searchParams.get('lastEventId')).toBe('20');
      expect(reconnectURL.searchParams.get('streamEpoch')).toBe('boot-a');

      unsubA();
      unsubDenied();
      manager.disposeAll();
    });

    // The server skips a topic whose first read fails, so its snapshot may
    // never come. The stream still counts as open for retry backoff.
    it('restarts retry backoff once a stream opens, even with a snapshot outstanding', async () => {
      const manager = new SSEManager();
      const states: SSEConnectionState[] = [];
      const onStateChange = (state: SSEConnectionState) =>
        states.push(snapshotState(state));
      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange,
      });
      const unsubB = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange,
      });

      for (let i = 0; i < 5; i++) {
        const source = lastEventSource()!;
        source.emit('control', {
          sessionID: `session-${i}`,
          epoch: 'boot-a',
          heartbeatIntervalMs: 10000,
          subscribed: ['dag:a.yaml', 'dag:b.yaml'],
        });
        source.emit(
          'message',
          { topic: 'dag:a.yaml', payload: { rev: i } },
          String(i + 1)
        );
        source.onerror?.();
        expect(lastState(states)?.shouldUseFallback).toBe(false);
        await vi.advanceTimersByTimeAsync(1000);
        expect(MockEventSource.instances).toHaveLength(i + 2);
      }

      unsubA();
      unsubB();
      manager.disposeAll();
    });

    it('does not let a delayed mutation response restore a topic closed by topic_error', async () => {
      const manager = new SSEManager();
      const statesA: SSEConnectionState[] = [];
      const statesB: SSEConnectionState[] = [];
      let resolveMutation:
        | ((value: Response | PromiseLike<Response>) => void)
        | undefined;

      vi.mocked(fetch).mockImplementationOnce(
        () =>
          new Promise<Response>((resolve) => {
            resolveMutation = resolve;
          })
      );

      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: (s) => statesA.push(snapshotState(s)),
      });

      const source = lastEventSource()!;
      source.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml'],
      });

      // Adding dag:b.yaml starts an in-flight POST whose server-side subscribed
      // snapshot still included dag:a.yaml and dag:b.yaml before topic_error.
      const unsubB = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: (s) => statesB.push(snapshotState(s)),
      });
      await vi.advanceTimersByTimeAsync(200);
      expect(fetch).toHaveBeenCalledTimes(1);

      source.emit('topic_error', {
        topic: 'dag:b.yaml',
        code: 'forbidden',
        message: 'access revoked during bootstrap',
      });
      expect(lastState(statesB)).toMatchObject({
        isConnected: false,
        isConnecting: false,
      });
      expect(lastState(statesB)?.error?.message).toBe(
        'access revoked during bootstrap'
      );

      resolveMutation?.({
        ok: true,
        status: 200,
        json: async () => ({
          subscribed: ['dag:a.yaml', 'dag:b.yaml'],
          errors: [],
        }),
      } as Response);
      await Promise.resolve();
      await Promise.resolve();

      // dag:b.yaml must remain closed with its error so fallback polling stays on.
      expect(lastState(statesB)).toMatchObject({
        isConnected: false,
        isConnecting: false,
      });
      expect(lastState(statesB)?.error?.message).toBe(
        'access revoked during bootstrap'
      );
      expect(lastState(statesA)).toMatchObject({
        isConnected: true,
        isConnecting: false,
        error: null,
      });

      unsubA();
      unsubB();
      manager.disposeAll();
    });

    it('keeps a topic queued when resubscribed after topic_error during an in-flight add POST', async () => {
      const manager = new SSEManager();
      const statesB2: SSEConnectionState[] = [];
      let resolveFirstMutation:
        | ((value: Response | PromiseLike<Response>) => void)
        | undefined;

      vi.mocked(fetch)
        .mockImplementationOnce(
          () =>
            new Promise<Response>((resolve) => {
              resolveFirstMutation = resolve;
            })
        )
        .mockResolvedValueOnce({
          ok: true,
          status: 200,
          json: async () => ({
            subscribed: ['dag:a.yaml', 'dag:b.yaml'],
            errors: [],
          }),
        } as Response);

      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });
      const source = lastEventSource()!;
      source.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml'],
      });

      const unsubB1 = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });
      await vi.advanceTimersByTimeAsync(200);
      expect(fetch).toHaveBeenCalledTimes(1);

      // Server closes dag:b.yaml while the add POST is still in flight, then
      // the caller unsubscribes and resubscribes before the POST returns.
      source.emit('topic_error', {
        topic: 'dag:b.yaml',
        code: 'invalid_namespace',
        message: 'scope reset',
      });
      unsubB1();
      const unsubB2 = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: (s) => statesB2.push(snapshotState(s)),
      });

      resolveFirstMutation?.({
        ok: true,
        status: 200,
        json: async () => ({
          subscribed: ['dag:a.yaml', 'dag:b.yaml'],
          errors: [],
        }),
      } as Response);
      await Promise.resolve();
      await Promise.resolve();

      // The resubscription must remain queued and flush on a follow-up POST.
      await vi.advanceTimersByTimeAsync(0);
      expect(fetch).toHaveBeenCalledTimes(2);
      expect(lastState(statesB2)).toMatchObject({
        isConnected: true,
        isConnecting: false,
        error: null,
      });

      unsubA();
      unsubB2();
      manager.disposeAll();
    });

    it('cancels a stalled in-flight mutation across a reconnect so new topics still subscribe', async () => {
      const manager = new SSEManager();
      const statesC: SSEConnectionState[] = [];
      let abortedSignal: AbortSignal | undefined;
      let resolveStalled:
        | ((value: Response | PromiseLike<Response>) => void)
        | undefined;

      vi.mocked(fetch)
        .mockImplementationOnce(
          (_input, init) =>
            new Promise<Response>((resolve) => {
              abortedSignal = init?.signal ?? undefined;
              resolveStalled = resolve;
            })
        )
        .mockResolvedValueOnce({
          ok: true,
          status: 200,
          json: async () => ({
            subscribed: ['dag:a.yaml', 'dag:b.yaml', 'dag:c.yaml'],
            errors: [],
          }),
        } as Response);

      const unsubA = manager.subscribeTopic('dag:a.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });
      lastEventSource()!.emit('control', {
        sessionID: 'session-1',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml'],
      });

      // Start a POST mutation that hangs on a dead socket.
      const unsubB = manager.subscribeTopic('dag:b.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: () => undefined,
      });
      await vi.advanceTimersByTimeAsync(200);
      expect(fetch).toHaveBeenCalledTimes(1);

      // A reconnect on online / resume aborts and clears the stalled POST.
      window.dispatchEvent(new Event('online'));
      expect(abortedSignal?.aborted).toBe(true);

      const second = lastEventSource()!;
      second.emit('control', {
        sessionID: 'session-2',
        epoch: 'boot-a',
        heartbeatIntervalMs: 10000,
        subscribed: ['dag:a.yaml', 'dag:b.yaml'],
      });

      // Adding a third topic on the healthy replacement stream must proceed.
      const unsubC = manager.subscribeTopic('dag:c.yaml', 'local', '/api/v1', {
        onData: () => undefined,
        onStateChange: (s) => statesC.push(snapshotState(s)),
      });
      await vi.advanceTimersByTimeAsync(200);
      expect(fetch).toHaveBeenCalledTimes(2);
      expect(lastState(statesC)).toMatchObject({
        isConnected: true,
        isConnecting: false,
      });

      // Late resolution of the aborted first POST must not disturb session-2.
      resolveStalled?.({
        ok: true,
        status: 200,
        json: async () => ({ subscribed: ['dag:a.yaml'], errors: [] }),
      } as Response);
      await Promise.resolve();
      await Promise.resolve();
      expect(lastState(statesC)).toMatchObject({
        isConnected: true,
        isConnecting: false,
      });

      unsubA();
      unsubB();
      unsubC();
      manager.disposeAll();
    });
  });
});
