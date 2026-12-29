// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { readFileSync } from 'node:fs';
import path from 'node:path';
import { JSDOM } from 'jsdom';
import { describe, expect, it, vi } from 'vitest';

// The run inspector is the MCP app that the server's MCP tools attach. It
// runs in the AI host's frame and talks to the host over postMessage.
const inspectorHTML = readFileSync(
  path.resolve(
    __dirname,
    '../../../internal/service/mcp/app/run-inspector.html'
  ),
  'utf8'
);

type Message = {
  jsonrpc: '2.0';
  id?: number;
  method?: string;
  params?: Record<string, unknown>;
  result?: unknown;
};

type Capabilities = { serverTools?: object; serverResources?: object };

/**
 * Opens the inspector in a host with the given capabilities. The host answers
 * each request of the inspector with answer, and records what it was sent.
 */
function openInspector(
  hostCapabilities: Capabilities,
  answer: (method: string, params: Message['params']) => unknown = () => ({})
) {
  const requests: Message[] = [];
  const notifications: Message[] = [];
  // The content's height, which resize changes, and the observers it wakes.
  let contentHeight = CONTENT_HEIGHT;
  const observers: (() => void)[] = [];
  const host = {
    postMessage(message: Message) {
      if (message.id === undefined && message.method) {
        notifications.push(message);
        return;
      }
      if (message.id === undefined || !message.method) return;
      requests.push(message);
      const result =
        message.method === 'ui/initialize'
          ? { hostCapabilities }
          : answer(message.method, message.params);
      setTimeout(() => deliver({ jsonrpc: '2.0', id: message.id, result }));
    },
  };
  const dom = new JSDOM(inspectorHTML, {
    runScripts: 'dangerously',
    pretendToBeVisual: true,
    beforeParse(window) {
      Object.defineProperty(window, 'parent', { value: host });
      Object.defineProperty(window, 'ResizeObserver', {
        value: class {
          constructor(callback: () => void) {
            observers.push(callback);
          }
          observe() {}
          disconnect() {}
        },
      });
      // The host's frame is taller than the content, which fills it unless
      // measured at max-content.
      Object.defineProperty(
        window.HTMLHtmlElement.prototype,
        'getBoundingClientRect',
        {
          value(this: HTMLElement) {
            const height =
              this.style.height === 'max-content'
                ? contentHeight
                : FRAME_HEIGHT;
            return { height, width: 600, top: 0, left: 0, bottom: height };
          },
        }
      );
      Object.defineProperty(window.HTMLHtmlElement.prototype, 'scrollHeight', {
        get: () => FRAME_HEIGHT,
      });
    },
  });
  const { document } = dom.window;

  function deliver(data: Message) {
    const event = new dom.window.MessageEvent('message', { data });
    Object.defineProperty(event, 'source', { value: host });
    dom.window.dispatchEvent(event);
  }

  return {
    requests,
    /** Changes the content's height, as the browser reports a resize. */
    resize: (height: number) => {
      contentHeight = height;
      for (const observe of observers) observe();
    },
    /** The heights the inspector asked the host to give its frame. */
    heights: () =>
      notifications
        .filter((n) => n.method === 'ui/notifications/size-changed')
        .map((n) => n.params?.height),
    /** The tool calls and resource reads that the inspector made. */
    calls: () => requests.filter((r) => r.method !== 'ui/initialize'),
    notify: (method: string, params: Record<string, unknown>) =>
      deliver({ jsonrpc: '2.0', method, params }),
    steps: () =>
      Array.from(document.querySelectorAll('#steps .step-name')).map(
        (step) => step.textContent
      ),
    /** The step counts by status in the run's header. */
    tallies: () =>
      Array.from(document.querySelectorAll('#step-tallies .tally')).map(
        (tally) => tally.textContent
      ),
    /** The control that shows every step, or null when it is hidden. */
    toggle: () => {
      const toggle = document.getElementById('steps-toggle');
      return toggle?.classList.contains('hidden') ? null : toggle?.textContent;
    },
    status: () => document.getElementById('run-status')?.textContent,
    log: () => document.getElementById('log-output')?.textContent,
    message: () => document.getElementById('message')?.textContent,
    eyebrow: () => document.querySelector('.eyebrow')?.textContent,
    title: () => document.getElementById('run-name')?.textContent,
    clickStepLog: (name: string) =>
      Array.from(document.querySelectorAll('#steps .step'))
        .find((row) => row.querySelector('.step-name')?.textContent === name)
        ?.querySelector<HTMLButtonElement>('.step-log')
        ?.click(),
    click: (id: string) =>
      (document.getElementById(id) as HTMLButtonElement).click(),
    button: (id: string) => document.getElementById(id) as HTMLButtonElement,
  };
}

// The heights of the inspector's content and of the frame the host gives it.
const CONTENT_HEIGHT = 120;
const FRAME_HEIGHT = 900;

const runURI = 'dagu://runs/etl/r1';

function normalizedRun(statusLabel: string) {
  return {
    name: 'etl',
    dagRunId: 'r1',
    uri: runURI,
    logsUri: `${runURI}/logs`,
    statusLabel,
    steps: [
      { name: 'extract', statusLabel: 'succeeded' },
      { name: 'load', statusLabel },
    ],
  };
}

// A run of 13 steps, which is long enough to show as a summary. Each status
// pair overrides the status of the step it names; the rest succeeded.
function longRun(statusLabel: string, statuses: Record<string, string> = {}) {
  const names = [
    'checkout',
    'install',
    'lint',
    'test',
    'build',
    'package',
    'scan',
    'sign',
    'push',
    'migrate',
    'deploy',
    'verify',
    'notify',
  ];
  return {
    name: 'release',
    dagRunId: 'r2',
    uri: longRunURI,
    logsUri: `${longRunURI}/logs`,
    statusLabel,
    steps: names.map((name) => ({
      name,
      statusLabel: statuses[name] ?? 'succeeded',
    })),
  };
}

const longRunURI = 'dagu://runs/release/r2';

// What Dagu Cloud's tools answer: the server's own result inside.
function fromCloud(result: object) {
  return {
    server: { name: 'prod', workspace: 'acme', serverRef: 't1/42' },
    untrusted: true,
    result,
    links: [],
  };
}

// Waits until the host has answered ui/initialize.
async function waitForInit(inspector: ReturnType<typeof openInspector>) {
  await vi.waitFor(() => expect(inspector.requests).toHaveLength(1));
  await new Promise((resolve) => setTimeout(resolve));
}

describe('run inspector', () => {
  it('works on a run through Dagu Cloud, naming the server', async () => {
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method, params) => {
        const args = params?.arguments as Record<string, unknown>;
        if (method === 'tools/call' && params?.name === 'dagu_execute') {
          return {
            structuredContent: fromCloud({ dagName: 'etl', dagRunId: 'r1' }),
          };
        }
        if (method === 'tools/call' && args?.uri === runURI) {
          return {
            structuredContent: fromCloud({
              target: 'run',
              uri: runURI,
              data: normalizedRun('running'),
            }),
          };
        }
        throw new Error(`unexpected ${method}`);
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-input', {
      arguments: { target: 'run', server: 'prod', name: 'etl', dagRunId: 'r1' },
    });
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: fromCloud({
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      }),
    });
    await vi.waitFor(() =>
      expect(inspector.steps()).toEqual(['extract', 'load'])
    );
    expect(inspector.status()).toBe('failed');
    // The result already holds the run: nothing is read again.
    expect(inspector.calls()).toEqual([]);

    inspector.click('retry');
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));
    expect(inspector.calls().map((call) => call.params)).toEqual([
      {
        name: 'dagu_execute',
        arguments: {
          action: 'retry',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          server: 't1/42',
        },
      },
      { name: 'dagu_read', arguments: { uri: runURI, server: 't1/42' } },
    ]);
  });

  it('sends the server with step logs, Logs, and Stop', async () => {
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method, params) => {
        const args = params?.arguments as Record<string, unknown>;
        if (params?.name === 'dagu_execute') {
          return {
            structuredContent: fromCloud({ dagName: 'etl', dagRunId: 'r1' }),
          };
        }
        if (args?.target === 'step_log') {
          return {
            structuredContent: fromCloud({
              target: 'step_log',
              stepName: 'load',
              data: { stdoutContent: 'loaded 3 rows' },
            }),
          };
        }
        if (args?.uri === `${runURI}/logs`) {
          return {
            structuredContent: fromCloud({
              target: 'run_logs',
              data: { schedulerLog: { content: 'scheduler says hi' } },
            }),
          };
        }
        if (args?.uri === runURI) {
          return {
            structuredContent: fromCloud({
              target: 'run',
              data: normalizedRun('aborted'),
            }),
          };
        }
        throw new Error(`unexpected ${method}`);
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: fromCloud({
        target: 'run',
        uri: runURI,
        data: normalizedRun('running'),
      }),
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));

    inspector.clickStepLog('load');
    await vi.waitFor(() => expect(inspector.log()).toBe('loaded 3 rows'));
    inspector.click('logs');
    await vi.waitFor(() => expect(inspector.log()).toBe('scheduler says hi'));
    inspector.click('stop');
    await vi.waitFor(() => expect(inspector.status()).toBe('aborted'));

    const server = 't1/42';
    expect(inspector.calls().map((call) => call.params)).toEqual([
      {
        name: 'dagu_read',
        arguments: {
          target: 'step_log',
          name: 'etl',
          dagRunId: 'r1',
          stepName: 'load',
          server,
        },
      },
      { name: 'dagu_read', arguments: { uri: `${runURI}/logs`, server } },
      {
        name: 'dagu_execute',
        arguments: {
          action: 'stop',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          server,
        },
      },
      { name: 'dagu_read', arguments: { uri: runURI, server } },
    ]);
  });

  // A run of another namespace names its namespace in every read and action,
  // so they never reach a default-namespace run of the same name and ID.
  it('keeps the namespace of a run in reads, logs, and Stop', async () => {
    const scoped = `${runURI}?namespace=infra`;
    const scopedLogs = `${runURI}/logs?namespace=infra`;
    const run = {
      ...normalizedRun('running'),
      uri: scoped,
      logsUri: scopedLogs,
    };
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method, params) => {
        const args = params?.arguments as Record<string, unknown>;
        if (params?.name === 'dagu_execute') {
          return { structuredContent: { dagName: 'etl', dagRunId: 'r1' } };
        }
        if (args?.target === 'step_log') {
          return { structuredContent: { data: { stdoutContent: 'rows' } } };
        }
        if (method === 'resources/read' && params?.uri === scopedLogs) {
          return {
            contents: [
              {
                uri: scopedLogs,
                text: JSON.stringify({
                  schedulerLog: { content: 'infra log' },
                }),
              },
            ],
          };
        }
        if (method === 'resources/read' && params?.uri === scoped) {
          return {
            contents: [
              {
                uri: scoped,
                text: JSON.stringify({
                  dagRunDetails: {
                    name: 'etl',
                    dagRunId: 'r1',
                    statusLabel: 'aborted',
                    nodes: [],
                  },
                }),
              },
            ],
          };
        }
        throw new Error(`unexpected ${method} ${JSON.stringify(params)}`);
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: { target: 'run', uri: scoped, data: run },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));

    inspector.clickStepLog('load');
    await vi.waitFor(() => expect(inspector.log()).toBe('rows'));
    inspector.click('logs');
    await vi.waitFor(() => expect(inspector.log()).toBe('infra log'));
    inspector.click('stop');
    await vi.waitFor(() => expect(inspector.status()).toBe('aborted'));

    expect(inspector.calls().map((call) => call.params)).toEqual([
      {
        name: 'dagu_read',
        arguments: {
          target: 'step_log',
          name: 'etl',
          dagRunId: 'r1',
          stepName: 'load',
          namespace: 'infra',
        },
      },
      { uri: scopedLogs },
      {
        name: 'dagu_execute',
        arguments: {
          action: 'stop',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          namespace: 'infra',
        },
      },
      { uri: scoped },
    ]);
  });

  // A child run keeps its whole address: Refresh and Logs read the child,
  // its step logs name the child, and Stop acts on the root run that
  // started it, as the button says.
  it('works on a child run through its root address', async () => {
    const child = `${runURI}/sub/c1?namespace=infra`;
    const childLogs = `${runURI}/sub/c1/logs?namespace=infra`;
    const childRun = (statusLabel: string) => ({
      ...normalizedRun(statusLabel),
      name: 'child',
      dagRunId: 'c1',
      uri: child,
      logsUri: undefined,
    });
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method, params) => {
        if (params?.name === 'dagu_execute') {
          return { structuredContent: { dagName: 'etl', dagRunId: 'r1' } };
        }
        if (method === 'tools/call') {
          return {
            structuredContent: { data: { stdoutContent: 'child rows' } },
          };
        }
        if (params?.uri === childLogs) {
          return {
            contents: [
              {
                uri: childLogs,
                text: JSON.stringify({
                  schedulerLog: { content: 'child log' },
                }),
              },
            ],
          };
        }
        if (params?.uri === child) {
          return {
            contents: [
              {
                uri: child,
                text: JSON.stringify({ dagRunDetails: childRun('aborted') }),
              },
            ],
          };
        }
        throw new Error(`unexpected ${method} ${JSON.stringify(params)}`);
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: child,
        data: childRun('running'),
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));
    expect(inspector.button('stop').textContent).toBe('Stop root run');

    inspector.clickStepLog('load');
    await vi.waitFor(() => expect(inspector.log()).toBe('child rows'));
    inspector.click('logs');
    await vi.waitFor(() => expect(inspector.log()).toBe('child log'));
    inspector.click('stop');
    await vi.waitFor(() => expect(inspector.status()).toBe('aborted'));

    expect(inspector.calls().map((call) => call.params)).toEqual([
      {
        name: 'dagu_read',
        arguments: {
          target: 'step_log',
          name: 'etl',
          dagRunId: 'r1',
          subRunId: 'c1',
          stepName: 'load',
          namespace: 'infra',
        },
      },
      { uri: childLogs },
      {
        name: 'dagu_execute',
        arguments: {
          action: 'stop',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          namespace: 'infra',
        },
      },
      { uri: child },
    ]);
  });

  // A call that names another run, on another server, while one is on
  // screen never retargets Refresh, Logs, or Stop before its own result
  // shows.
  it('keeps every control on the run on screen while a call is pending', async () => {
    const scoped = `${runURI}?namespace=infra`;
    const scopedLogs = `${runURI}/logs?namespace=infra`;
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method, params) => {
        if (method === 'tools/call') {
          return { structuredContent: { dagName: 'etl', dagRunId: 'r1' } };
        }
        if (params?.uri === scopedLogs) {
          return {
            contents: [
              {
                uri: scopedLogs,
                text: JSON.stringify({
                  schedulerLog: { content: 'infra log' },
                }),
              },
            ],
          };
        }
        return {
          contents: [
            {
              uri: scoped,
              text: JSON.stringify({ dagRunDetails: normalizedRun('running') }),
            },
          ],
        };
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: scoped,
        data: { ...normalizedRun('running'), uri: scoped, logsUri: undefined },
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));
    inspector.notify('ui/notifications/tool-input', {
      arguments: {
        target: 'run',
        name: 'other',
        dagRunId: 'r9',
        namespace: 'payments',
        server: 'prod',
      },
    });

    inspector.click('refresh');
    await vi.waitFor(() => expect(inspector.calls()).toHaveLength(1));
    await vi.waitFor(() =>
      expect(inspector.button('logs').disabled).toBe(false)
    );
    inspector.click('logs');
    await vi.waitFor(() => expect(inspector.log()).toBe('infra log'));
    inspector.click('stop');
    await vi.waitFor(() =>
      expect(inspector.calls().length).toBeGreaterThanOrEqual(3)
    );

    expect(
      inspector
        .calls()
        .slice(0, 3)
        .map((call) => call.params)
    ).toEqual([
      { uri: scoped },
      { uri: scopedLogs },
      {
        name: 'dagu_execute',
        arguments: {
          action: 'stop',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          namespace: 'infra',
        },
      },
    ]);
  });

  // Logs that arrive after another run shows are not shown beside it.
  it('drops logs read for a run no longer on screen', async () => {
    const infra = `${runURI}?namespace=infra`;
    const payments = `${runURI}?namespace=payments`;
    const shown = (uri: string, statusLabel: string) => ({
      structuredContent: {
        target: 'run',
        uri,
        data: { ...normalizedRun(statusLabel), uri, logsUri: undefined },
      },
    });
    const later: { inspector?: ReturnType<typeof openInspector> } = {};
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (_method, params) => {
        // Another run shows while the log read is in flight.
        later.inspector?.notify(
          'ui/notifications/tool-result',
          shown(payments, 'failed')
        );
        return {
          contents: [
            {
              uri: String(params?.uri),
              text: JSON.stringify({ schedulerLog: { content: 'infra log' } }),
            },
          ],
        };
      }
    );
    later.inspector = inspector;
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', shown(infra, 'running'));
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));

    inspector.click('logs');
    await vi.waitFor(() => expect(inspector.status()).toBe('failed'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(inspector.log()).not.toBe('infra log');
  });

  // A run list replaces the run on screen, so no late read brings back
  // Stop for that run.
  it('offers no Stop for a run that a list replaced', async () => {
    const infra = `${runURI}?namespace=infra`;
    const later: { inspector?: ReturnType<typeof openInspector> } = {};
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (_method, params) => {
        later.inspector?.notify('ui/notifications/tool-result', {
          structuredContent: {
            target: 'runs',
            data: { items: [{ name: 'etl', statusLabel: 'running' }] },
          },
        });
        return {
          contents: [
            {
              uri: String(params?.uri),
              text: JSON.stringify({ schedulerLog: { content: 'infra log' } }),
            },
          ],
        };
      }
    );
    later.inspector = inspector;
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: infra,
        data: { ...normalizedRun('running'), uri: infra, logsUri: undefined },
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));

    inspector.click('logs');
    await vi.waitFor(() => expect(inspector.title()).toBe('Recent runs'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(inspector.log()).not.toBe('infra log');
    inspector.click('stop');
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(
      inspector.calls().filter((call) => call.params?.name === 'dagu_execute')
    ).toHaveLength(0);
  });

  // A refresh that ends after a newer result shows does not replace it.
  it('keeps a newer result over a late refresh', async () => {
    const infra = `${runURI}?namespace=infra`;
    const payments = `${runURI}?namespace=payments`;
    const later: { inspector?: ReturnType<typeof openInspector> } = {};
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method) => {
        if (method === 'tools/call') {
          return { structuredContent: { dagName: 'etl', dagRunId: 'r1' } };
        }
        later.inspector?.notify('ui/notifications/tool-result', {
          structuredContent: {
            target: 'run',
            uri: payments,
            data: {
              ...normalizedRun('failed'),
              uri: payments,
              logsUri: undefined,
            },
          },
        });
        return {
          contents: [
            {
              uri: infra,
              text: JSON.stringify({ dagRunDetails: normalizedRun('running') }),
            },
          ],
        };
      }
    );
    later.inspector = inspector;
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: infra,
        data: { ...normalizedRun('running'), uri: infra, logsUri: undefined },
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));

    inspector.click('refresh');
    await vi.waitFor(() => expect(inspector.status()).toBe('failed'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(inspector.status()).toBe('failed');
    later.inspector = undefined;
    inspector.click('retry');
    await vi.waitFor(() =>
      expect(
        inspector.calls().find((call) => call.params?.name === 'dagu_execute')
          ?.params
      ).toEqual({
        name: 'dagu_execute',
        arguments: {
          action: 'retry',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          namespace: 'payments',
        },
      })
    );
  });

  // A foreach body step's log names its run, so Refresh and Stop stay in
  // the run's namespace.
  it('keeps the namespace of a run shown by a foreach step log', async () => {
    const scoped = `${runURI}?namespace=infra`;
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method) => {
        if (method === 'tools/call') {
          return { structuredContent: { dagName: 'etl', dagRunId: 'r1' } };
        }
        return {
          contents: [
            {
              uri: scoped,
              text: JSON.stringify({ dagRunDetails: normalizedRun('running') }),
            },
          ],
        };
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'step_log',
        name: 'etl',
        dagRunId: 'r1',
        stepName: 'each',
        uri: `${runURI}/steps/each/foreach/0/steps/body/logs?namespace=infra`,
        data: { stdoutContent: 'item 0' },
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('running'));
    inspector.click('stop');
    await vi.waitFor(() =>
      expect(
        inspector.calls().find((call) => call.params?.name === 'dagu_execute')
          ?.params
      ).toEqual({
        name: 'dagu_execute',
        arguments: {
          action: 'stop',
          targetType: 'run',
          name: 'etl',
          dagRunId: 'r1',
          namespace: 'infra',
        },
      })
    );
    expect(inspector.calls()[0]?.params).toEqual({ uri: scoped });
  });

  it('keeps no server from a call that named one', async () => {
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      () => ({
        contents: [
          {
            uri: runURI,
            text: JSON.stringify({ dagRunDetails: normalizedRun('failed') }),
          },
        ],
      })
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-input', {
      arguments: { target: 'run', server: 'prod', name: 'etl', dagRunId: 'r1' },
    });
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: fromCloud({
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      }),
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('failed'));

    // A later call on the server's own MCP names no server.
    inspector.notify('ui/notifications/tool-input', {
      arguments: { target: 'run', name: 'etl', dagRunId: 'r1' },
    });
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      },
    });
    inspector.click('refresh');
    await vi.waitFor(() => expect(inspector.calls()).toHaveLength(1));
    expect(inspector.calls()[0]).toMatchObject({
      method: 'resources/read',
      params: { uri: runURI },
    });
  });

  // Clients made for releases with projects name the namespace project.
  it('keeps the namespace that a call names project', async () => {
    const scoped = `${runURI}?namespace=infra`;
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      () => ({
        contents: [
          {
            uri: scoped,
            text: JSON.stringify({ dagRunDetails: normalizedRun('failed') }),
          },
        ],
      })
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-input', {
      arguments: {
        target: 'run',
        name: 'etl',
        dagRunId: 'r1',
        project: 'infra',
      },
    });
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        data: {
          ...normalizedRun('failed'),
          uri: undefined,
          logsUri: undefined,
        },
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('failed'));

    inspector.click('refresh');
    await vi.waitFor(() => expect(inspector.calls()).toHaveLength(1));
    expect(inspector.calls()[0]?.params).toEqual({ uri: scoped });
  });

  it('reads the server resources of its own MCP', async () => {
    const inspector = openInspector(
      { serverTools: {}, serverResources: {} },
      (method) => {
        if (method !== 'resources/read')
          throw new Error(`unexpected ${method}`);
        return {
          contents: [
            {
              uri: runURI,
              text: JSON.stringify({
                dagRunDetails: {
                  name: 'etl',
                  dagRunId: 'r1',
                  statusLabel: 'succeeded',
                  nodes: [{ step: { name: 'only' }, statusLabel: 'succeeded' }],
                },
              }),
            },
          ],
        };
      }
    );
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      },
    });
    await vi.waitFor(() =>
      expect(inspector.steps()).toEqual(['extract', 'load'])
    );

    inspector.click('refresh');
    await vi.waitFor(() => expect(inspector.steps()).toEqual(['only']));
    expect(inspector.calls().map((call) => call.method)).toEqual([
      'resources/read',
    ]);
  });

  it('reads through dagu_read in a host that reads no resources', async () => {
    const inspector = openInspector({ serverTools: {} }, () => ({
      structuredContent: {
        target: 'run',
        uri: runURI,
        data: normalizedRun('succeeded'),
      },
    }));
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('failed'));
    expect(inspector.button('refresh').disabled).toBe(false);

    inspector.click('refresh');
    await vi.waitFor(() => expect(inspector.status()).toBe('succeeded'));
    expect(inspector.calls().map((call) => call.params)).toEqual([
      { name: 'dagu_read', arguments: { uri: runURI } },
    ]);
  });

  // A read that is not about a run, such as the DAG list, shows as a short
  // result, and the frame shrinks to it rather than keeping its height.
  it('fits a read that is not about a run', async () => {
    const inspector = openInspector({ serverTools: {} });
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      content: [{ type: 'text', text: 'Dagu read completed.' }],
      structuredContent: { target: 'reference' },
    });

    await vi.waitFor(() => expect(inspector.title()).toBe('Dagu result'));
    expect(inspector.eyebrow()).toBe('Dagu');
    expect(inspector.message()).toBe('Dagu read completed.');
    await vi.waitFor(() =>
      expect(inspector.heights()).toContain(CONTENT_HEIGHT)
    );
    expect(inspector.heights()).not.toContain(FRAME_HEIGHT);
  });

  // Content that grows and then shrinks, as when a run's logs open and a
  // shorter result replaces them, takes the frame down with it.
  it('shrinks the frame when the content does', async () => {
    const inspector = openInspector({ serverTools: {} });
    await waitForInit(inspector);
    const lastHeight = () => inspector.heights().slice(-1)[0];

    inspector.resize(640);
    await vi.waitFor(() => expect(lastHeight()).toBe(640));
    inspector.resize(CONTENT_HEIGHT);
    await vi.waitFor(() => expect(lastHeight()).toBe(CONTENT_HEIGHT));
  });

  it('says so when a read returns no data', async () => {
    const inspector = openInspector({ serverTools: {} }, () => ({
      content: [{ type: 'text', text: 'Dagu read completed.' }],
    }));
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      },
    });
    await vi.waitFor(() => expect(inspector.status()).toBe('failed'));

    inspector.click('refresh');
    await vi.waitFor(() =>
      expect(inspector.message()).toBe('The read did not return data.')
    );
    expect(inspector.steps()).toEqual(['extract', 'load']);
  });

  it('lists a short run with its step counts', async () => {
    const inspector = openInspector({ serverTools: {} });
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: runURI,
        data: normalizedRun('failed'),
      },
    });

    await vi.waitFor(() =>
      expect(inspector.steps()).toEqual(['extract', 'load'])
    );
    expect(inspector.tallies()).toEqual(['1 succeeded', '1 failed']);
    expect(inspector.toggle()).toBeNull();
  });

  it('shows a long run that succeeded as its step counts', async () => {
    const inspector = openInspector({ serverTools: {} });
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: longRunURI,
        data: longRun('succeeded'),
      },
    });

    await vi.waitFor(() =>
      expect(inspector.tallies()).toEqual(['13 succeeded'])
    );
    expect(inspector.steps()).toEqual([]);
    expect(inspector.toggle()).toBe('Show all 13 steps');

    inspector.click('steps-toggle');
    expect(inspector.steps()).toHaveLength(13);
    expect(inspector.toggle()).toBe('Show fewer steps');
    inspector.click('steps-toggle');
    expect(inspector.steps()).toEqual([]);
  });

  // A long run lists the steps that need a person, in run order, and keeps
  // their logs a click away.
  it('lists the steps of a long run that need attention', async () => {
    const inspector = openInspector({ serverTools: {} }, (_method, params) => {
      const args = params?.arguments as Record<string, unknown>;
      if (args?.target !== 'step_log') throw new Error('unexpected call');
      return {
        structuredContent: {
          target: 'step_log',
          stepName: 'test',
          data: { stderrContent: '3 tests failed' },
        },
      };
    });
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: longRunURI,
        data: longRun('running', {
          test: 'failed',
          scan: 'skipped',
          migrate: 'waiting',
          deploy: 'running',
        }),
      },
    });

    await vi.waitFor(() =>
      expect(inspector.steps()).toEqual(['test', 'migrate', 'deploy'])
    );
    expect(inspector.tallies()).toEqual([
      '9 succeeded',
      '1 failed',
      '1 running',
      '1 waiting',
      '1 skipped',
    ]);
    expect(inspector.toggle()).toBe('Show all 13 steps');

    inspector.clickStepLog('test');
    await vi.waitFor(() => expect(inspector.log()).toBe('3 tests failed'));
    expect(inspector.calls().map((call) => call.params)).toEqual([
      {
        name: 'dagu_read',
        arguments: {
          target: 'step_log',
          name: 'release',
          dagRunId: 'r2',
          stepName: 'test',
        },
      },
    ]);
  });

  // A refresh shows the run's new state and keeps the list as the user left
  // it; another run starts as a summary.
  it('keeps the list expanded on refresh', async () => {
    let deploy = 'running';
    const inspector = openInspector({ serverTools: {} }, () => ({
      structuredContent: {
        target: 'run',
        uri: longRunURI,
        data: longRun(deploy === 'running' ? 'running' : 'succeeded', {
          deploy,
        }),
      },
    }));
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: longRunURI,
        data: longRun('running', { deploy }),
      },
    });
    await vi.waitFor(() => expect(inspector.steps()).toEqual(['deploy']));

    inspector.click('steps-toggle');
    expect(inspector.steps()).toHaveLength(13);
    deploy = 'succeeded';
    inspector.click('refresh');
    await vi.waitFor(() =>
      expect(inspector.tallies()).toEqual(['13 succeeded'])
    );
    expect(inspector.steps()).toHaveLength(13);
    expect(inspector.toggle()).toBe('Show fewer steps');

    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: 'dagu://runs/release/r3',
        data: { ...longRun('succeeded'), dagRunId: 'r3' },
      },
    });
    await vi.waitFor(() => expect(inspector.steps()).toEqual([]));
    expect(inspector.toggle()).toBe('Show all 13 steps');

    // Coming back to the first run starts it as a summary again.
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: longRunURI,
        data: longRun('succeeded'),
      },
    });
    await vi.waitFor(() => expect(inspector.title()).toBe('release'));
    expect(inspector.steps()).toEqual([]);
    expect(inspector.toggle()).toBe('Show all 13 steps');
  });

  // Runs on two servers can share a DAG name and run ID.
  it("starts another server's run of the same ID as a summary", async () => {
    const inspector = openInspector({ serverTools: {}, serverResources: {} });
    await waitForInit(inspector);
    inspector.notify('ui/notifications/tool-input', {
      arguments: {
        target: 'run',
        server: 'prod',
        name: 'release',
        dagRunId: 'r2',
      },
    });
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: fromCloud({
        target: 'run',
        uri: longRunURI,
        data: longRun('succeeded'),
      }),
    });
    await vi.waitFor(() =>
      expect(inspector.toggle()).toBe('Show all 13 steps')
    );
    inspector.click('steps-toggle');
    expect(inspector.steps()).toHaveLength(13);

    inspector.notify('ui/notifications/tool-input', {
      arguments: { target: 'run', name: 'release', dagRunId: 'r2' },
    });
    inspector.notify('ui/notifications/tool-result', {
      structuredContent: {
        target: 'run',
        uri: longRunURI,
        data: longRun('succeeded'),
      },
    });
    await vi.waitFor(() => expect(inspector.steps()).toEqual([]));
    expect(inspector.toggle()).toBe('Show all 13 steps');
  });
});
