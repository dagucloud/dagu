// D4 probe: runs in the main frame of every page the window loads.
(function () {
  if (window.top !== window || window.__d4) return;
  window.__d4 = true;
  const phase = sessionStorage.getItem('d4phase') || 'ui';
  const nowUs = () => (performance.timeOrigin + performance.now()) * 1000;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const within = (p, ms, what) =>
    Promise.race([p, sleep(ms).then(() => { throw new Error(what + ' timed out'); })]);
  const round = (x) => (x == null ? null : Math.round(x * 100) / 100);
  const summarize = (xs) => {
    const s = [...xs].sort((a, b) => a - b);
    const at = (p) => (s.length ? round(s[Math.min(s.length - 1, Math.floor(p * s.length))]) : null);
    return { n: s.length, p50: at(0.5), p95: at(0.95), max: s.length ? round(s[s.length - 1]) : null };
  };
  const fnv = (bytes) => {
    let h = 0x811c9dc5;
    for (let i = 0; i < bytes.length; i++) {
      h ^= bytes[i];
      h = Math.imul(h, 0x01000193) >>> 0;
    }
    return h >>> 0;
  };
  const pattern = (n) => {
    const b = new Uint8Array(n);
    for (let i = 0; i < n; i++) b[i] = (i * 31 + 7) & 255;
    return b;
  };
  const stats = async () => (await fetch('/__probe/stats')).json();
  const skip = new Set(window.__d4skip || []);
  let note = () => {};

  // Offset in microseconds from this page's clock to the server's, from the
  // fastest of several round trips.
  async function clockOffsetUs() {
    let best = null;
    for (let i = 0; i < 20; i++) {
      const t0 = nowUs();
      const j = await (await fetch('/__probe/echo?clock=' + i)).json();
      const t1 = nowUs();
      if (!best || t1 - t0 < best.rtt) best = { rtt: t1 - t0, offset: j.now - (t0 + t1) / 2 };
    }
    return best.offset;
  }

  async function tauriCore() {
    for (let i = 0; i < 200 && !window.__TAURI__; i++) await sleep(50);
    if (!window.__TAURI__) throw new Error('window.__TAURI__ missing');
    return window.__TAURI__.core;
  }

  function openSse(core, path, onEvent) {
    let buf = '';
    let opened, ended;
    const openP = new Promise((r) => (opened = r));
    const endP = new Promise((r) => (ended = r));
    const ch = new core.Channel();
    ch.onmessage = (m) => {
      if (m.type === 'open') opened(m.status);
      else if (m.type === 'end') ended(m.error || null);
      else if (m.type === 'data') {
        buf += m.data;
        let i;
        while ((i = buf.indexOf('\n\n')) >= 0) {
          const frame = buf.slice(0, i);
          buf = buf.slice(i + 2);
          let name = 'message';
          const data = [];
          for (const line of frame.split('\n')) {
            if (line.startsWith('event:')) name = line.slice(6).trim();
            else if (line.startsWith('data:')) data.push(line.slice(5).trimStart());
          }
          onEvent(name, data.join('\n'));
        }
      }
    };
    const id = core.invoke('sse_open', { path, onEvent: ch });
    return { id, opened: openP, ended: endP };
  }

  function openWs(core, path, onText) {
    let opened, ended;
    const openP = new Promise((r) => (opened = r));
    const endP = new Promise((r) => (ended = r));
    const ch = new core.Channel();
    ch.onmessage = (m) => {
      if (m.type === 'open') opened();
      else if (m.type === 'end') ended();
      else if (m.type === 'text') onText(m.data);
    };
    const id = core.invoke('ws_open', { path, onMessage: ch });
    return {
      id,
      opened: openP,
      ended: endP,
      send: async (data) => core.invoke('ws_send', { id: await id, data }),
    };
  }

  async function uiLoad() {
    const t0 = performance.now();
    let rendered = false;
    for (let i = 0; i < 300; i++) {
      const root = document.getElementById('root');
      if (root && root.childElementCount > 0 && document.body.innerText.trim().length > 20) {
        rendered = true;
        break;
      }
      await sleep(100);
    }
    const nav = performance.getEntriesByType('navigation')[0];
    const res = performance.getEntriesByType('resource');
    const api = await fetch('/api/v1/dags?perPage=1');
    let apiJson = false;
    try {
      await api.json();
      apiJson = true;
    } catch (e) {}
    let ls = false;
    try {
      localStorage.setItem('d4', 'x');
      ls = localStorage.getItem('d4') === 'x';
      localStorage.removeItem('d4');
    } catch (e) {}
    return {
      rendered,
      renderedAtMs: Math.round(performance.now()),
      waitedMs: Math.round(performance.now() - t0),
      title: document.title,
      href: location.href,
      origin: location.origin,
      secureContext: window.isSecureContext,
      domContentLoadedMs: nav ? Math.round(nav.domContentLoadedEventEnd) : null,
      loadMs: nav ? Math.round(nav.loadEventEnd) : null,
      resources: res.length,
      apiResources: res.filter((r) => r.name.includes('/api/v1/')).length,
      apiStatus: api.status,
      apiJson,
      localStorage: ls,
      text: document.body.innerText.trim().slice(0, 100),
      userAgent: navigator.userAgent,
    };
  }

  async function bodies() {
    const cases = [
      ['GET', 'none', null],
      ['POST', 'json-small', JSON.stringify({ hello: 'world' })],
      ['POST', 'text-64KiB', 'x'.repeat(65536)],
      ['POST', 'arraybuffer-8MiB', pattern(8 << 20).buffer],
      ['POST', 'blob-1MiB', new Blob([pattern(1 << 20)])],
      ['POST', 'urlencoded', new URLSearchParams({ a: '1', b: 'two words' })],
      ['PUT', 'bytes-1KiB', pattern(1024)],
      ['PATCH', 'bytes-1KiB', pattern(1024)],
      ['DELETE', 'bytes-1KiB', pattern(1024)],
      ['PUT', 'file-256KiB', new File([pattern(256 << 10)], 'a.bin', { type: 'application/octet-stream' })],
    ];
    const out = {};
    for (const [method, name, body] of cases) {
      const key = method + ' ' + name;
      if (skip.has(key)) {
        out[key] = { skipped: true };
        continue;
      }
      await note('body case ' + key);
      try {
        const bytes = body == null ? new Uint8Array(0) : new Uint8Array(await new Response(body).arrayBuffer());
        const r = await fetch('/__probe/echo', { method, body });
        const j = await r.json();
        out[key] = {
          ok: r.status === 200 && j.len === bytes.length && j.fnv === fnv(bytes),
          sent: bytes.length,
          got: j.len,
          method: j.method,
        };
      } catch (e) {
        out[key] = { ok: false, error: String(e) };
      }
    }
    if (skip.has('POST formdata-256KiB')) out['POST formdata-256KiB'] = { skipped: true };
    else try {
      await note('body case POST formdata-256KiB');
      const file = pattern(256 << 10);
      const fd = new FormData();
      fd.append('field', 'value');
      fd.append('file', new Blob([file]), 'f.bin');
      const r = await fetch('/__probe/echo', { method: 'POST', body: fd });
      const j = await r.json();
      const part = (j.parts || []).find((p) => p.name === 'file');
      out['POST formdata-256KiB'] = {
        ok: !!part && part.len === file.length && part.fnv === fnv(file),
        parts: j.parts || j.error,
      };
    } catch (e) {
      out['POST formdata-256KiB'] = { ok: false, error: String(e) };
    }
    if (skip.has('POST readablestream')) out['POST readablestream'] = { skipped: true };
    else try {
      await note('body case POST readablestream');
      const rs = new ReadableStream({
        start(c) {
          c.enqueue(pattern(1024));
          c.close();
        },
      });
      const r = await fetch('/__probe/echo', { method: 'POST', body: rs, duplex: 'half' });
      const j = await r.json();
      out['POST readablestream'] = { ok: j.len === 1024, got: j.len };
    } catch (e) {
      out['POST readablestream'] = { ok: false, error: String(e) };
    }
    return out;
  }

  async function responses() {
    const out = {};
    try {
      const t0 = performance.now();
      const r = await fetch('/__probe/slow?chunks=5&interval=400');
      const reader = r.body.getReader();
      const first = await reader.read();
      const tFirst = performance.now() - t0;
      let total = first.value ? first.value.length : 0;
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        total += value.length;
      }
      out.streamedResponse = {
        firstChunkMs: Math.round(tFirst),
        totalMs: Math.round(performance.now() - t0),
        bytes: total,
        progressive: tFirst < 800,
      };
    } catch (e) {
      out.streamedResponse = { error: String(e) };
    }
    try {
      const n = 32 << 20;
      const t0 = performance.now();
      const r = await fetch('/__probe/blob?size=' + n);
      const b = new Uint8Array(await r.arrayBuffer());
      const ms = performance.now() - t0;
      out.largeResponse = {
        ok: b.length === n && fnv(b) === fnv(pattern(n)),
        bytes: b.length,
        ms: Math.round(ms),
        mibPerSec: round(n / 1048576 / (ms / 1000)),
      };
    } catch (e) {
      out.largeResponse = { ok: false, error: String(e) };
    }
    try {
      const r = await fetch('/__probe/redirect');
      const j = await r.json().catch(() => null);
      out.redirect = { ok: !!j && j.query === 'redirected=1', status: r.status, redirected: r.redirected, url: r.url };
    } catch (e) {
      out.redirect = { ok: false, error: String(e) };
    }
    try {
      const r = await fetch('/__probe/echo?status=401');
      const j = await r.json();
      out.statusAndHeaders = {
        ok: r.status === 401 && r.headers.get('X-Probe') === '1' && j.method === 'GET',
        status: r.status,
        xProbe: r.headers.get('X-Probe'),
      };
    } catch (e) {
      out.statusAndHeaders = { ok: false, error: String(e) };
    }
    const xs = [];
    for (let i = 0; i < 100; i++) {
      const t0 = performance.now();
      const r = await fetch('/__probe/echo?i=' + i);
      await r.arrayBuffer();
      xs.push(performance.now() - t0);
    }
    out.smallRequestMs = summarize(xs);
    return out;
  }

  async function sse(core) {
    const out = {};
    {
      const offset = await clockOffsetUs();
      out.clockOffsetUs = Math.round(offset);
      const lat = [];
      const s = openSse(core, '/__probe/sse?count=200&interval=20', (name, data) => {
        if (name === 'message') lat.push((nowUs() + offset - JSON.parse(data).t) / 1000);
      });
      out.openStatus = await within(s.opened, 5000, 'sse open');
      out.endError = await within(s.ended, 30000, 'sse end');
      out.latencyMs = summarize(lat);
      out.latencyFirst10Ms = lat.slice(0, 10).map(round);
    }
    {
      let got = 0;
      const s = openSse(core, '/__probe/sse?count=0&interval=100', () => got++);
      await within(s.opened, 5000, 'sse open');
      for (let i = 0; i < 100 && got === 0; i++) await sleep(20);
      await core.invoke('stream_close', { id: await s.id });
      await within(s.ended, 5000, 'sse close');
      await sleep(200);
      const st = await stats();
      out.explicitClose = { ok: got > 0 && st.sseOpen === 0, sseOpen: st.sseOpen };
    }
    {
      let control = null;
      const s = openSse(
        core,
        '/api/v1/events/stream?topic=' + encodeURIComponent('dagslist:') + '&remoteNode=local',
        (name, data) => {
          if (name === 'control' && !control) control = data;
        }
      );
      const status = await within(s.opened, 5000, 'dagu sse open');
      for (let i = 0; i < 100 && !control; i++) await sleep(50);
      await core.invoke('stream_close', { id: await s.id });
      out.daguStream = { ok: status === 200 && !!control, status, control: control && control.slice(0, 200) };
    }
    return out;
  }

  async function ws(core) {
    const out = {};
    {
      let pending = null;
      const w = openWs(core, '/__probe/ws', (data) => {
        if (pending) {
          const p = pending;
          pending = null;
          p(data);
        }
      });
      await within(w.opened, 5000, 'ws open');
      const rtt = [];
      for (let i = 0; i < 200; i++) {
        const t0 = performance.now();
        const echoed = new Promise((r) => (pending = r));
        await w.send(JSON.stringify({ type: 'input', data: btoa('k' + i) }));
        await within(echoed, 5000, 'ws echo');
        rtt.push(performance.now() - t0);
      }
      out.echoRttMs = summarize(rtt);
      await core.invoke('stream_close', { id: await w.id });
      await within(w.ended, 5000, 'ws close');
    }
    {
      let bytes = 0;
      let msgs = 0;
      let firstMs = null;
      const t0 = performance.now();
      const w = openWs(core, '/__probe/ws-burst?n=2000&size=4096', (d) => {
        if (firstMs === null) firstMs = Math.round(performance.now() - t0);
        bytes += d.length;
        msgs++;
      });
      await within(w.ended, 60000, 'ws burst');
      const ms = performance.now() - t0;
      out.burst = {
        ok: msgs === 2000,
        msgs,
        bytes,
        firstMs,
        ms: Math.round(ms),
        mibPerSec: round(bytes / 1048576 / (ms / 1000)),
      };
    }
    await sleep(200);
    const st = await stats();
    out.explicitClose = { ok: st.wsOpen === 0, wsOpen: st.wsOpen };
    return out;
  }

  // Leaves one SSE stream and one WebSocket open for the core's close checks.
  async function openLongLived(core) {
    let got = false;
    const s = openSse(core, '/__probe/sse?count=0&interval=100', () => (got = true));
    const w = openWs(core, '/__probe/ws', () => {});
    await within(s.opened, 5000, 'sse open');
    await within(w.opened, 5000, 'ws open');
    for (let i = 0; i < 100 && !got; i++) await sleep(20);
    return { sseEvent: got };
  }

  async function main() {
    let core;
    try {
      core = await tauriCore();
    } catch (e) {
      console.error(e);
      return;
    }
    const report = (name, data) => core.invoke('phase', { name, data });
    note = (msg) => core.invoke('note', { msg });
    try {
      if (phase === 'ui') {
        const result = { ui: await uiLoad() };
        result.bodies = await bodies();
        result.responses = await responses();
        result.sse = await sse(core);
        result.ws = await ws(core);
        result.longLived = await openLongLived(core);
        sessionStorage.setItem('d4phase', 'reloaded');
        await report('page1-ready', result);
      } else {
        const longLived = await openLongLived(core);
        await report('page2-ready', { href: location.href, longLived });
      }
    } catch (e) {
      await report('fail', { phase, error: String((e && e.stack) || e) });
    }
  }

  if (document.readyState === 'complete') main();
  else window.addEventListener('load', main);
})();
