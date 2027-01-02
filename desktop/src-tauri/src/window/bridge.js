// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// The bridge of a desktop session (Spec 110, Web UI in a Desktop Session),
// which runs before the page's own scripts. Server-sent events, WebSockets,
// and responses that the page reads as a stream go through the app's stream
// adapter, downloads through the app's save dialog, and request bodies
// reach the custom protocol as bytes. It holds no token.
(() => {
  'use strict';

  const ORIGIN = __ORIGIN__;
  // The URL's own parts, since an origin of a custom scheme may read as
  // null.
  const originOf = (url) => `${url.protocol}//${url.host}`;
  if (originOf(window.location) !== ORIGIN) {
    return;
  }

  /* desktop keys */
  const zoomKeys = { '+': 'in', '=': 'in', '-': 'out', 0: 'reset' };
  let bindings = {};
  let paletteShortcut;
  // The WebView has no browser toolbar. Leave editing and terminal chords
  // to their owners, and use history so the UI's leave guards still run.
  if (window === window.top) {
    window.addEventListener('dagu:shortcuts', event => {
      bindings = event.detail;
      const keys = bindings.palette;
      paletteShortcut = keys && Object.freeze({
        keys,
        label: desktopKeys.display(keys),
        matches: event => desktopKeys.chord(event) === keys,
      });
    });
    const keyOwners = 'input, textarea, select, [role="textbox"], [role="dialog"], ' +
      '[role="alertdialog"], .monaco-editor, .cm-editor, .xterm';
    window.addEventListener('keydown', (event) => {
      if (event.defaultPrevented) return;
      // The View menu of macOS has these too. A keyboard whose plus needs
      // another key than the menu's reaches the page. A shortcut that the
      // user chose comes first.
      const key = desktopKeys.chord(event);
      const action = key && desktopKeys.actionFor(key, bindings);
      const zooms = desktopKeys.mac ? event.metaKey : event.ctrlKey;
      if (zooms && !action && !event.altKey && zoomKeys[event.key] &&
          !event.target.closest?.('.xterm')) {
        event.preventDefault();
        invoke('zoom_page', { change: zoomKeys[event.key] }).catch(() => {});
        return;
      }
      const target = event.target;
      if (target instanceof Element && (target.isContentEditable || target.closest(keyOwners))) {
        return;
      }
      if (!['back', 'forward', 'reload'].includes(action)) return;
      event.preventDefault();
      if (event.repeat) return;
      if (action === 'reload') {
        if (window.dispatchEvent(new Event('dagu:reload', { cancelable: true }))) {
          location.reload();
        }
      } else {
        history.go(action === 'back' ? -1 : 1);
      }
    });
  }

  const internals = () => window.__TAURI_INTERNALS__;
  const invoke = (command, args, options) => internals().invoke(command, args, options);

  // Returns the argument that passes a Tauri channel to a command. The app
  // numbers its messages, and the last one carries end.
  function channel(receive) {
    const pending = new Map();
    let next = 0;
    let end = -1;
    const id = internals().transformCallback((raw) => {
      if ('end' in raw) {
        end = raw.index;
      } else {
        pending.set(raw.index, raw.message);
      }
      while (pending.has(next)) {
        const message = pending.get(next);
        pending.delete(next);
        next += 1;
        receive(message);
      }
      if (next === end) {
        internals().unregisterCallback(id);
      }
    });
    return `__CHANNEL__:${id}`;
  }

  // Calls the handler of an event's type, such as onerror, after the
  // listeners.
  function emit(target, event) {
    target.dispatchEvent(event);
    const handler = target[`on${event.type}`];
    if (typeof handler === 'function') {
      handler.call(target, event);
    }
  }

  // Behaves as EventSource for the members the UI uses. It does not
  // reconnect: the page does after an error.
  class DesktopEventSource extends EventTarget {
    constructor(url, headers) {
      super();
      this.url = url;
      this.readyState = 0;
      this.onopen = null;
      this.onmessage = null;
      this.onerror = null;
      this.id = invoke('open_event_source', {
        url,
        headers,
        events: channel((message) => this.receive(message)),
      });
      this.id.catch(() => this.receive({ kind: 'error' }));
    }

    receive(message) {
      if (this.readyState === 2) {
        return;
      }
      if (message.kind === 'open') {
        this.readyState = 1;
        emit(this, new Event('open'));
      } else if (message.kind === 'event') {
        const init = { data: message.data, lastEventId: message.lastEventId, origin: ORIGIN };
        emit(this, new MessageEvent(message.name, init));
      } else {
        this.readyState = 2;
        emit(this, new Event('error'));
      }
    }

    close() {
      if (this.readyState === 2) {
        return;
      }
      this.readyState = 2;
      this.id.then((id) => invoke('close_stream', { id })).catch(() => {});
    }
  }

  // Behaves as WebSocket for the members the UI uses, with text messages.
  class DesktopWebSocket extends EventTarget {
    constructor(url, headers) {
      super();
      this.url = url;
      this.readyState = 0;
      this.onopen = null;
      this.onmessage = null;
      this.onerror = null;
      this.onclose = null;
      this.id = invoke('open_web_socket', {
        url,
        headers,
        events: channel((message) => this.receive(message)),
      });
      // Sends wait for the ones before them, so that the server gets them
      // in order.
      this.sent = this.id;
      this.id.catch(() => {
        this.receive({ kind: 'error' });
        this.receive({ kind: 'close', code: 1006, reason: '' });
      });
    }

    receive(message) {
      if (this.readyState === 3) {
        return;
      }
      if (message.kind === 'open' && this.readyState === 0) {
        this.readyState = 1;
        emit(this, new Event('open'));
      } else if (message.kind === 'message' && this.readyState === 1) {
        emit(this, new MessageEvent('message', { data: message.data, origin: ORIGIN }));
      } else if (message.kind === 'error') {
        emit(this, new Event('error'));
      } else if (message.kind === 'close') {
        this.readyState = 3;
        const init = { code: message.code, reason: message.reason, wasClean: message.code !== 1006 };
        emit(this, new CloseEvent('close', init));
      }
    }

    send(data) {
      if (this.readyState === 0) {
        throw new DOMException('The WebSocket is still connecting', 'InvalidStateError');
      }
      if (this.readyState !== 1) {
        return;
      }
      const text = String(data);
      this.sent = this.sent.then((id) =>
        invoke('send_web_socket', { id, data: text }).then(
          () => id,
          () => id
        )
      );
    }

    close(code, reason) {
      if (this.readyState >= 2) {
        return;
      }
      this.readyState = 2;
      this.sent
        .then((id) => invoke('close_stream', { id, code, reason }))
        .catch(() => {});
    }
  }

  // Sends a POST of body, JSON, to url and resolves with a Response once its
  // head arrives, as fetch does; the custom protocol would answer only when
  // the response ends. The app reads a chunk of the body from the server
  // each time the stream pulls one, so it holds none that the page has not
  // asked for.
  function postStream(url, headers, body, signal) {
    if (signal?.aborted) {
      return Promise.reject(signal.reason);
    }
    let settle;
    const response = new Promise((resolve, reject) => {
      settle = { resolve, reject };
    });
    // The controller of the body once the response resolved.
    let controller = null;
    let pulled = null;
    let done = false;
    const resume = () => {
      pulled?.();
      pulled = null;
    };
    const finish = () => {
      done = true;
      signal?.removeEventListener('abort', abort);
      resume();
    };
    const id = invoke('post_stream', {
      url: new URL(url, document.baseURI).toString(),
      headers,
      body,
      events: channel(receive),
    });
    const close = () => {
      finish();
      id.then((id) => invoke('close_stream', { id })).catch(() => {});
    };
    const fail = (error) => {
      if (done) {
        return;
      }
      if (controller) {
        controller.error(error);
      } else {
        settle.reject(error);
      }
      close();
    };
    function abort() {
      fail(signal.reason);
    }
    signal?.addEventListener('abort', abort);
    id.catch((error) => fail(new TypeError(String(error))));

    function receive(message) {
      if (done) {
        return;
      }
      // A chunk is bytes; Tauri's postMessage fallback sends large ones as
      // an array of them.
      if (message instanceof ArrayBuffer || Array.isArray(message)) {
        controller.enqueue(new Uint8Array(message));
        resume();
      } else if (message.kind === 'head') {
        let start;
        const stream = new ReadableStream({
          start: (started) => {
            start = started;
          },
          pull: () =>
            new Promise((resolve) => {
              pulled = resolve;
              id.then((id) => invoke('pull_stream', { id })).catch(() => {});
            }),
          cancel: close,
        });
        try {
          settle.resolve(new Response(stream, { status: message.status, headers: message.headers }));
          controller = start;
        } catch (error) {
          fail(error);
        }
      } else if (message.kind === 'end') {
        controller.close();
        finish();
      } else {
        fail(new TypeError(message.message));
      }
    }
    return response;
  }

  // Rejects with an Error, as fetch does, where a command rejects with its
  // message.
  const failWithError = (error) => {
    throw new Error(String(error));
  };

  // Saves the answer to a GET of url in a file that the user picks. It
  // resolves with saved or cancelled, and rejects with the server's message.
  function saveDownload(url, headers, filename) {
    const target = new URL(url, document.baseURI).toString();
    return invoke('save_download', { url: target, headers, filename }).catch(failWithError);
  }

  // Saves data, a Blob of the page, in a file that the user picks. It
  // resolves with saved or cancelled.
  async function saveFile(data, filename) {
    const bytes = await data.arrayBuffer();
    const headers = { 'Dagu-File-Name': encodeURIComponent(filename) };
    return invoke('save_file', bytes, { headers }).catch(failWithError);
  }

  // The language of the app's own text, which the web UI starts with
  // until the user chooses one there.
  let locale = __LOCALE__;

  // MCP setup, which the app does natively, so the key never reaches the
  // page (RFC 033 §Port, discovery and readiness).
  const mcp = {
    mcpClients: () => invoke('read_mcp_clients').catch(failWithError),
    setUpMCPClient: (client, role) =>
      invoke('set_up_mcp_client', { client, role }).catch(failWithError),
  };

  // The app tells the page when the user picks a language in its panels.
  window.addEventListener('dagu:locale', (event) => {
    if (typeof event.detail === 'string') locale = event.detail;
  });

  // Tells the app the language that the user chose in the web UI, so that
  // its menus and notices follow.
  function setLocale(next) {
    locale = next;
    return invoke('set_locale', { locale: next }).catch(failWithError);
  }

  // The status of the app's update, which the app sends once the page
  // follows it, and those that the page calls after each change.
  let update;
  const updateListeners = new Set();
  // The app learns in order of a page that leaves and follows again.
  let updateCalls = Promise.resolve();
  function callUpdate(command, args) {
    updateCalls = updateCalls.then(() => invoke(command, args)).catch(() => {});
  }
  function followUpdate(listener) {
    if (updateListeners.size === 0) {
      const events = channel((status) => {
        update = Object.freeze(status);
        for (const listener of updateListeners) listener();
      });
      callUpdate('follow_update', { events });
    }
    updateListeners.add(listener);
    return () => {
      // The app tells of the update itself once no page shows it, as on the
      // sign-in page.
      if (updateListeners.delete(listener) && updateListeners.size === 0) {
        update = undefined;
        callUpdate('leave_update');
      }
    };
  }

  const states = [
    [DesktopEventSource, ['CONNECTING', 'OPEN', 'CLOSED']],
    [DesktopWebSocket, ['CONNECTING', 'OPEN', 'CLOSING', 'CLOSED']],
  ];
  for (const [Kind, names] of states) {
    for (const [index, name] of names.entries()) {
      Object.defineProperty(Kind, name, { value: index });
    }
  }

  Object.defineProperty(window, 'daguDesktop', {
    value: Object.freeze({
      get paletteShortcut() {
        return paletteShortcut;
      },
      get locale() {
        return locale;
      },
      setLocale,
      // Gives the bars of the window the look of the page.
      setAppearance: (theme, sidebar) =>
        invoke('set_appearance', { appearance: { theme, sidebar } }).catch(failWithError),
      // Lets the page reach under the title bar, which only macOS can do.
      ...(desktopKeys.mac && {
        coverTitleBar: () => invoke('cover_title_bar').catch(failWithError),
      }),
      // Restarts the app with the update that is ready, or checks for one.
      // The status tells how it goes.
      updateApp: () => invoke('update_app').catch(failWithError),
      // Shows the update that is ready, or checks for one.
      showUpdate: () => invoke('show_update').catch(failWithError),
      get update() {
        return update;
      },
      followUpdate,
      dismissUpdate: () => invoke('dismiss_update').catch(failWithError),
      ...mcp,
      openEventSource: (url, headers) => new DesktopEventSource(url, headers),
      openWebSocket: (url, headers) => new DesktopWebSocket(url, headers),
      postStream,
      saveDownload,
      saveFile,
    }),
  });

  // The custom protocol drops Blob, File, and FormData request bodies on
  // macOS and crashes on a Blob body on Linux (RFC 033 §Desktop window), so
  // requests to the window's origin send their bodies as bytes.
  const nativeFetch = window.fetch;
  window.fetch = async function fetch(input, init) {
    const url = new URL(input instanceof Request ? input.url : String(input), document.baseURI);
    const method = String(init?.method ?? (input instanceof Request ? input.method : 'GET'));
    if (originOf(url) !== ORIGIN || ['GET', 'HEAD'].includes(method.toUpperCase())) {
      return nativeFetch.call(window, input, init);
    }
    const request = new Request(input, init);
    return nativeFetch.call(window, request.url, {
      method: request.method,
      headers: request.headers,
      body: await request.arrayBuffer(),
      signal: request.signal,
      credentials: request.credentials,
      keepalive: request.keepalive,
    });
  };
})();
