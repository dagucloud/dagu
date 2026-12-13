// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// The scenario of the window probe of a test build (src/probe), which runs
// in each page after the bridge. The app keeps the step that the next page
// runs and the data of the steps, so that a step can send the window to the
// page of the next one, or wait for its own page to reload. Only pages of
// the UI run steps; the page that sends the window to the base path and the
// one that says Dagu is not available do not.
(() => {
  'use strict';

  if (!window.daguDesktop) {
    return;
  }
  const call = (action) => window.__TAURI_INTERNALS__.invoke('probe', { action });

  // What the streams of the bridge and the workers of the page did, the
  // requests of the page and the notices it showed, and the errors that it
  // did not catch.
  const streamEvents = [];
  const workers = [];
  const requests = [];
  const notices = [];
  const pageErrors = [];
  const MAX_RECORDS = 5000;
  const record = (list, entry) => {
    list.push(entry);
    if (list.length > MAX_RECORDS) {
      list.splice(0, list.length - MAX_RECORDS);
    }
    return entry;
  };

  const nativeDispatch = EventTarget.prototype.dispatchEvent;
  EventTarget.prototype.dispatchEvent = function dispatchEvent(event) {
    const kind = this?.constructor?.name;
    if (kind === 'DesktopEventSource' || kind === 'DesktopWebSocket') {
      const data = typeof event.data === 'string' ? event.data : '';
      record(streamEvents, { kind, type: event.type, data, at: Date.now() });
    }
    return nativeDispatch.call(this, event);
  };

  // Wraps the fetch of the bridge, which the page calls.
  const bridgeFetch = window.fetch;
  window.fetch = async function fetch(input, init) {
    const method = String(init?.method ?? (input instanceof Request ? input.method : 'GET'));
    const url = input instanceof Request ? input.url : String(input);
    const entry = record(requests, { method, url, status: 'pending' });
    try {
      const response = await bridgeFetch.call(window, input, init);
      entry.status = response.status;
      return response;
    } catch (error) {
      entry.status = String(error);
      throw error;
    }
  };

  const NativeWorker = window.Worker;
  window.Worker = class Worker extends NativeWorker {
    constructor(url, options) {
      super(url, options);
      const record = { url: String(url), messages: 0, errors: 0 };
      workers.push(record);
      this.addEventListener('message', () => {
        record.messages += 1;
      });
      this.addEventListener('error', () => {
        record.errors += 1;
      });
    }
  };

  window.addEventListener('error', (event) => record(pageErrors, String(event.message)));
  window.addEventListener('unhandledrejection', (event) => record(pageErrors, String(event.reason)));
  // Toasts and other notices of the page.
  new MutationObserver((mutations) => {
    for (const mutation of mutations) {
      for (const node of mutation.addedNodes) {
        if (node instanceof Element) {
          for (const notice of [node, ...node.querySelectorAll('[role="alert"], [role="status"]')]) {
            if (notice.matches('[role="alert"], [role="status"]') && notice.textContent.trim()) {
              record(notices, notice.textContent.trim());
            }
          }
        }
      }
    }
  }).observe(document, { childList: true, subtree: true });

  const WIKI_PAGE = 'probe';
  const TEXT = 'text/plain';
  const ZIP_SIGNATURE = [0x50, 0x4b, 0x03, 0x04];

  /** The fixture of the app: base path, workflow, nodes, and the like. */
  let fixture = null;

  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

  // Resolves with what check returns once it is truthy; rejects once
  // timeout passes.
  async function until(what, check, timeout = 30_000) {
    const deadline = Date.now() + timeout;
    for (;;) {
      const value = await check();
      if (value) {
        return value;
      }
      if (Date.now() > deadline) {
        throw new Error(`timed out waiting for ${what}`);
      }
      await sleep(100);
    }
  }

  const find = (selector) => document.querySelector(selector);
  const textOf = (selector) => find(selector)?.textContent ?? '';
  // The text that the page editor shows, with no-break spaces for spaces.
  const editorText = () => textOf('.monaco-editor .view-lines');
  const withText = (selector, text) =>
    [...document.querySelectorAll(selector)].find((element) => element.textContent.trim() === text);
  const enabled = (element) => (element && !element.disabled ? element : null);
  const streamed = (kind, type, since = 0) =>
    streamEvents.filter((event) => event.kind === kind && event.type === type && event.at >= since);
  const sameBytes = (a, b) => a.length === b.length && a.every((byte, i) => byte === b[i]);
  const bytesOfFile = async (file) => new Uint8Array(await file.arrayBuffer());

  const apiPath = (path) => `${fixture.basePath}/api/v1${path}`;

  // Sends a request to the API through the page's fetch, which the bridge
  // gives its body as bytes, and returns the JSON of the answer.
  async function api(method, path, body) {
    const init = { method };
    if (body !== undefined) {
      init.headers = { 'Content-Type': 'application/json' };
      init.body = JSON.stringify(body);
    }
    const response = await fetch(apiPath(path), init);
    const reply = await response.text();
    if (!response.ok) {
      throw new Error(`${method} ${path} answered ${response.status}: ${reply}`);
    }
    return reply ? JSON.parse(reply) : null;
  }

  async function bytesOf(path) {
    const response = await fetch(apiPath(path));
    if (!response.ok) {
      throw new Error(`GET ${path} answered ${response.status}`);
    }
    return new Uint8Array(await response.arrayBuffer());
  }

  // Clicks element and returns the file of the save that the click starts.
  async function saveBy(element) {
    const before = (await call({ kind: 'saves' })).length;
    element.click();
    const saves = await until('the save', async () => {
      const saves = await call({ kind: 'saves' });
      return saves.length > before && saves;
    });
    const saved = saves[saves.length - 1];
    return { name: saved.name, bytes: new Uint8Array(saved.bytes) };
  }

  function checkSaved(saved, expected, what) {
    if (!sameBytes(saved.bytes, expected)) {
      throw new Error(`${saved.name} holds ${saved.bytes.length} bytes that differ from the ${expected.length} of ${what}`);
    }
  }

  // Offers file to target in an event of type whose member holds it, as the
  // page reads it, and fails unless the page takes the event. Such an event
  // does not come from the OS: a native drag handler of the window would
  // take an OS drop before the page.
  function offer(target, type, member, file) {
    const transfer = new DataTransfer();
    transfer.items.add(file);
    const event = new Event(type, { bubbles: true, cancelable: true });
    Object.defineProperty(event, member, { value: transfer });
    if (target.dispatchEvent(event)) {
      throw new Error(`the page editor did not take the ${type}`);
    }
  }

  async function attached(file) {
    const expected = await bytesOfFile(file);
    const path = `/wiki/page/attachment?path=${WIKI_PAGE}&name=${encodeURIComponent(file.name)}`;
    await until(`${file.name} to be attached`, async () => {
      const response = await fetch(apiPath(path));
      return response.ok && sameBytes(new Uint8Array(await response.arrayBuffer()), expected);
    });
  }

  // The page loads through the custom protocol under the base path, as the
  // desktop user. It also makes the fixture of later steps.
  async function load() {
    if (!location.pathname.startsWith(fixture.basePath)) {
      throw new Error(`the UI loaded outside ${fixture.basePath}`);
    }
    await until('the UI to render its links', () => find(`a[href^="${fixture.basePath}/"]`));
    const me = await api('GET', '/auth/me');
    if (me.user.username !== fixture.username) {
      throw new Error(`the page acts as ${me.user.username}, not as ${fixture.username}`);
    }
    await api('POST', '/inventory-imports', [
      {
        name: 'probe',
        defaults: { user: 'probe', key: fixture.key },
        nodes: [
          { name: 'probe-fast', host: '127.0.0.1', port: fixture.nodes.fast },
          { name: 'probe-slow', host: '127.0.0.1', port: fixture.nodes.slow },
        ],
      },
    ]);
    await api('POST', '/wiki', { id: WIKI_PAGE, content: '# Probe\n' });
    return { detail: `the UI renders under ${fixture.basePath} as ${me.user.username}` };
  }

  // The editor loads its worker from the custom protocol, under the CSP.
  async function editor() {
    await until('the editor', () => find('.monaco-editor'));
    try {
      const worker = await until('an editor worker to answer', () => workers.find((worker) => worker.messages > 0));
      return { detail: `the editor worker ${worker.url} answers` };
    } catch (error) {
      throw new Error(`${error.message}; workers: ${JSON.stringify(workers)}`);
    }
  }

  // An event of a new run arrives on the event stream itself, not by the
  // polling that follows a failed stream.
  async function serverEvents() {
    await until('the event stream to open', () => streamed('DesktopEventSource', 'open').length > 0);
    const started = Date.now();
    const { dagRunId } = await api('POST', `/dags/${fixture.dag}/start`, {});
    const event = await until('an event of the run on the stream', () =>
      streamed('DesktopEventSource', 'message', started).find((event) => event.data.includes(dagRunId))
    );
    let status = '';
    await until(
      'the run to succeed',
      async () => {
        const run = await api('GET', `/dag-runs/${fixture.dag}/${dagRunId}`);
        status = run.dagRunDetails.statusLabel;
        return status === 'succeeded';
      },
      60_000
    ).catch((error) => {
      throw new Error(`${error.message}; the run is ${status}`);
    });
    return {
      detail: `the stream carried the run ${event.at - started} ms after its start`,
      data: { runId: dagRunId },
    };
  }

  // The log of a step saves through save_download.
  async function stepLog(data) {
    const button = await until('the log download', () => enabled(find('button[title="Download full log"]')));
    const saved = await saveBy(button);
    checkSaved(saved, await bytesOf(`/dag-runs/${fixture.dag}/${data.runId}/steps/output/log/download`), 'the log');
    if (!new TextDecoder().decode(saved.bytes).includes('probe-output')) {
      throw new Error(`${saved.name} lacks the output of the step`);
    }
    return { detail: `save_download saved ${saved.name}, ${saved.bytes.length} bytes` };
  }

  // The logs of all steps save as a ZIP through save_download.
  async function stepLogs(data) {
    const button = await until('the ZIP download', () => enabled(find('button[title="Download step logs (ZIP)"]')));
    const saved = await saveBy(button);
    if (!ZIP_SIGNATURE.every((byte, i) => saved.bytes[i] === byte)) {
      throw new Error(`${saved.name} is not a ZIP`);
    }
    checkSaved(saved, await bytesOf(`/dag-runs/${fixture.dag}/${data.runId}/steps/log/download`), 'the ZIP');
    return { detail: `save_download saved ${saved.name}, ${saved.bytes.length} bytes` };
  }

  // A run that fails shows a notice through the desktop's notification
  // server, which the probe stands in for on Linux, and a click on the
  // notice opens the run in the window.
  async function notice(data) {
    if (fixture.os !== 'linux') {
      return { detail: 'only the probe on Linux stands in for the notification server' };
    }
    if (data.clickedRuns) {
      const opened = data.clickedRuns.find((runId) => location.href.includes(runId));
      if (!opened) {
        throw new Error(`the click opened ${location.href}, not one of the runs ${data.clickedRuns.join(', ')}`);
      }
      return { detail: `the click on the notice opened the run ${opened}` };
    }
    // The app tells of the changes after the first ones that it reads, so a
    // run that fails before it reads them goes untold: start runs until the
    // app tells of one.
    const summary = `${fixture.failingDag} failed`;
    const runs = [];
    let shown = null;
    for (let attempt = 0; !shown && attempt < 3; attempt++) {
      const started = await api('POST', `/dags/${fixture.failingDag}/start`, {});
      runs.push(started.dagRunId);
      shown = await call({ kind: 'notified', summary, seconds: 30 });
    }
    if (!shown) {
      throw new Error(`the app showed no notice "${summary}" for the runs ${runs.join(', ')}`);
    }
    const problems = [];
    if (shown.appName !== 'Dagu Desktop') problems.push(`the app name ${shown.appName}`);
    if (shown.desktopEntry !== 'dagu-desktop') problems.push(`the desktop entry ${shown.desktopEntry}`);
    if (shown.appIcon !== 'dagu-desktop' && !shown.appIconFile) problems.push(`the icon ${shown.appIcon}, which is no file`);
    if (!shown.body.startsWith('load')) problems.push(`the body "${shown.body}", which does not name the step`);
    if (!shown.actions.includes('default')) problems.push(`the actions ${shown.actions.join(', ')}`);
    if (problems.length > 0) {
      throw new Error(`the notice has ${problems.join('; ')}`);
    }
    await call({ kind: 'keep', data: { clickedRuns: runs } });
    await call({ kind: 'click', id: shown.id });
    await sleep(30_000);
    throw new Error(`a click on the notice did not open the run within 30 seconds: ${JSON.stringify(shown)}`);
  }

  // A node test shows the result of the node that answers at once while
  // the other still runs: the stream delivers before it ends. A stream
  // held to its end would show it only once the slow node's hold ran out.
  async function nodeTests() {
    const row = (name) =>
      [...document.querySelectorAll('tr')].find((tr) =>
        [...tr.querySelectorAll('span')].some((span) => span.textContent === name)
      );
    const badge = (name) =>
      ['Testing...', 'Passed', 'Failed'].find((label) =>
        [...(row(name)?.querySelectorAll('*') ?? [])].some(
          (element) => element.childElementCount === 0 && element.textContent === label
        )
      );
    const done = (name) => ['Passed', 'Failed'].includes(badge(name));
    await until('the nodes', () => row('probe-fast') && row('probe-slow'));
    const button = await until('the test button', () => enabled(withText('button', 'Test matched nodes')));
    const started = Date.now();
    button.click();
    let ahead = null;
    await until(
      'both tests to finish',
      () => {
        if (ahead === null && done('probe-fast') && badge('probe-slow') === 'Testing...') {
          ahead = Date.now() - started;
        }
        return done('probe-fast') && done('probe-slow');
      },
      60_000
    );
    if (ahead === null || ahead > (fixture.nodes.slowHoldSeconds * 1000) / 2) {
      throw new Error(`probe-fast showed its result ${ahead ?? 'only'} ms after the start, not while probe-slow ran`);
    }
    return { detail: `probe-fast showed its result ${ahead} ms after the start, while probe-slow still ran` };
  }

  // A file dropped on and pasted into the page editor uploads through the
  // bridge's fetch, and the attachment saves back through save_file.
  async function attachments() {
    const editor = await until('the page editor', () => find('.monaco-editor'));
    await until('the page content', () => editorText().includes('Probe'));
    const dropped = new File(['dropped into the window probe\n'], 'probe-drop.txt', { type: TEXT });
    const pasted = new File(['pasted into the window probe\n'], 'probe-paste.txt', { type: TEXT });
    offer(editor, 'drop', 'dataTransfer', dropped);
    await attached(dropped);
    // A paste goes to the input of the editor, which has the focus.
    const input = find('.monaco-editor textarea');
    input.focus();
    offer(input, 'paste', 'clipboardData', pasted);
    await attached(pasted);
    const linked = (file) => editorText().includes(`(attachment:${file.name})`);
    await until('the links of both files', () => linked(dropped) && linked(pasted)).catch((error) => {
      throw new Error(`${error.message}; the editor shows ${JSON.stringify(editorText())}`);
    });
    const preview = await until('the preview button', () => withText('button[aria-pressed]', 'Preview'));
    preview.click();
    const link = await until('the attachment link', () => find(`a[href="attachment:${dropped.name}"]`));
    const saved = await saveBy(link);
    checkSaved(saved, await bytesOfFile(dropped), dropped.name);
    return { detail: `drop and paste attached their files, and save_file saved ${saved.name}` };
  }

  // The terminal's WebSocket carries input to the shell and its output
  // back. Dagu has no terminal on Windows: the server answers with an error
  // and closes, which checks only its own direction.
  async function terminal() {
    await until('the terminal socket to open', () => streamed('DesktopWebSocket', 'open').length > 0);
    if (fixture.os === 'windows') {
      const message = await until('a message', () => streamed('DesktopWebSocket', 'message')[0]);
      await until('the socket to close', () => streamed('DesktopWebSocket', 'close').length > 0);
      return { detail: `the socket opened, carried ${message.data}, and closed` };
    }
    const input = await until('the terminal input', () => find('.xterm-helper-textarea'));
    await until('the shell to start', () => streamed('DesktopWebSocket', 'message').length > 0);
    const line = 'echo probe-$((40+2))\r';
    input.dispatchEvent(new InputEvent('input', { data: line, inputType: 'insertText', bubbles: true }));
    await until('the shell to answer', () => textOf('.xterm-rows').includes('probe-42'));
    return { detail: 'the shell ran input sent over the socket, and its output came back' };
  }

  // A page without unsaved edits reloads by itself once Dagu restarts, as
  // a new generation.
  async function restart(data) {
    if (data.restarted) {
      return { detail: 'the page reloaded once Dagu restarted' };
    }
    await until('the event stream to open', () => streamed('DesktopEventSource', 'open').length > 0);
    await call({ kind: 'keep', data: { restarted: true } });
    await call({ kind: 'restart' });
    await sleep(60_000);
    throw new Error('the page did not reload within a minute of the restart');
  }

  // A page with an unsaved edit keeps it once Dagu restarts, and says so.
  // The Wiki page learns of the restart from its event stream; a page
  // without one learns of it at its next request.
  async function unsavedEdit(data) {
    if (data.editRestarted) {
      throw new Error('the page reloaded although it held an unsaved edit');
    }
    // The page keeps the preview that the attachments step left it in.
    const editMode = await until('the edit button', () => withText('button[aria-pressed]', 'Edit'));
    editMode.click();
    const input = await until('the editor', () => find('.monaco-editor textarea'));
    await until('the page content', () => editorText().includes('Probe'));
    await until('the event stream to open', () => streamed('DesktopEventSource', 'open').length > 0);
    // The editor reports changes to the page only once React has run the
    // effects after it mounts; a person types later than that.
    await sleep(500);
    const edit = '#probeunsaved';
    input.focus();
    document.execCommand('insertText', false, edit);
    await until('the edit to show', () => editorText().includes(edit)).catch((error) => {
      throw new Error(`${error.message}; the editor shows ${JSON.stringify(editorText())}`);
    });
    await call({ kind: 'keep', data: { editRestarted: true } });
    await call({ kind: 'restart' });
    const notice = await until('the restart notice', () => withText('[role="alert"] span', 'Dagu restarted. Reload to continue.'), 60_000);
    // A reload would have ended this page by now.
    await sleep(3_000);
    if (!editorText().includes(edit)) {
      throw new Error('the page lost its edit');
    }
    return { detail: `the page kept its edit and says "${notice.textContent.trim()}"` };
  }

  // The steps by name: the page that the window goes to for each, the step
  // after it, and what it checks.
  const steps = {
    load: { next: 'editor', run: load },
    editor: { page: () => '/base-config', next: 'events', run: editor },
    events: { page: () => `/dags/${fixture.dag}`, next: 'stepLog', run: serverEvents },
    stepLog: {
      page: (data) => `/dags/${fixture.dag}/log?dagRunId=${data.runId}&step=output`,
      next: 'stepLogs',
      run: stepLog,
    },
    stepLogs: {
      page: (data) => `/dags/${fixture.dag}/dagRun-log?dagRunId=${data.runId}`,
      next: 'notice',
      run: stepLogs,
    },
    notice: { page: () => '/dags', next: 'nodeTests', run: notice },
    nodeTests: { page: () => '/nodes', next: 'attachments', run: nodeTests },
    attachments: { page: () => `/wiki/${WIKI_PAGE}`, next: 'terminal', run: attachments },
    terminal: { page: () => '/terminal', next: 'restart', run: terminal },
    restart: { page: () => '/dags', next: 'unsavedEdit', run: restart },
    unsavedEdit: { page: () => `/wiki/${WIKI_PAGE}`, next: null, run: unsavedEdit },
  };

  // Describes error with what the page did that may explain it: its
  // uncaught errors, notices, requests that changed something or failed,
  // and the events of its streams.
  function describe(error) {
    const parts = [error instanceof Error ? error.message : String(error), `at ${location.href}`];
    if (pageErrors.length > 0) {
      parts.push(`page errors: ${pageErrors.slice(-3).join(' | ')}`);
    }
    if (notices.length > 0) {
      parts.push(`notices: ${notices.slice(-3).join(' | ')}`);
    }
    const notable = requests.filter(
      (request) => request.method.toUpperCase() !== 'GET' || typeof request.status !== 'number' || request.status >= 400
    );
    if (notable.length > 0) {
      const lines = notable.slice(-5).map((request) => `${request.method} ${request.url} ${request.status}`);
      parts.push(`requests: ${lines.join(' | ')}`);
    }
    const counts = {};
    for (const event of streamEvents) {
      const key = `${event.kind}.${event.type}`;
      counts[key] = (counts[key] ?? 0) + 1;
    }
    parts.push(`stream events: ${JSON.stringify(counts)}`);
    return parts.join('; ');
  }

  async function main() {
    if (document.readyState === 'loading') {
      await new Promise((resolve) => document.addEventListener('DOMContentLoaded', resolve, { once: true }));
    }
    if (!document.getElementById('root')) {
      return;
    }
    let context;
    try {
      context = await call({ kind: 'context' });
    } catch {
      // Not the probe: the window grants its command only to the probe.
      return;
    }
    fixture = context.fixture;
    const name = context.step;
    const step = steps[name];
    if (!step) {
      return;
    }
    await call({ kind: 'log', message: `${name} runs at ${location.pathname}${location.search}` });
    // A step that fails records why, and the scenario goes on.
    let outcome;
    try {
      outcome = await step.run(context.data);
    } catch (error) {
      outcome = { error: describe(error) };
    }
    await call({ kind: 'done', step: name, next: step.next, data: {}, ...outcome });
    if (step.next) {
      location.assign(fixture.basePath + steps[step.next].page({ ...context.data, ...outcome.data }));
    }
  }

  main();
})();
