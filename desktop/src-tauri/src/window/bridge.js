// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// The bridge of a desktop session (Spec 110, Web UI in a Desktop Session),
// which runs before the page's own scripts. Server-sent events and
// WebSockets go through the app's stream adapter, and request bodies reach
// the custom protocol as bytes. It holds no token.
(() => {
  'use strict';

  const ORIGIN = __ORIGIN__;
  // The URL's own parts, since an origin of a custom scheme may read as
  // null.
  const originOf = (url) => `${url.protocol}//${url.host}`;
  if (originOf(window.location) !== ORIGIN) {
    return;
  }

  const internals = () => window.__TAURI_INTERNALS__;
  const invoke = (command, args) => internals().invoke(command, args);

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
      openEventSource: (url, headers) => new DesktopEventSource(url, headers),
      openWebSocket: (url, headers) => new DesktopWebSocket(url, headers),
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
